package main

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

type visServer struct {
	*httptest.Server
	// mu orders the repository handlers. A handler that drops its reply closes
	// the connection before the server records that anywhere the race detector
	// sees, so the next request is not otherwise ordered after its writes.
	mu          sync.Mutex
	visibility  string
	patchStatus int  // 0: 200
	stuck       bool // accept the PATCH and change nothing
	branches    int
	branchCode  int
	branchBody  string
	getFailsAt  int // the repository GET with this number answers 500
	gets        int
	writes      []string
	lose        string // apply the PATCH, then lose the reply this way
	afterBody   string // what the repository answers after a PATCH, when set
}

func newVisServer(t *testing.T, visibility string) *visServer {
	t.Helper()
	s := &visServer{visibility: visibility, branches: 2}
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/o/r", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock() // runs on the ErrAbortHandler panic too
		if r.Method != http.MethodGet {
			b, _ := io.ReadAll(r.Body)
			s.writes = append(s.writes, r.Method+" "+string(b))
			if s.patchStatus != 0 {
				w.WriteHeader(s.patchStatus)
				_, _ = io.WriteString(w, `{"message":"Refused by server"}`)
				return
			}
			if !s.stuck {
				s.visibility = "public"
				if strings.Contains(string(b), `"private"`) {
					s.visibility = "private"
				}
			}
			switch s.lose {
			case "drop":
				panic(http.ErrAbortHandler)
			case "truncate":
				w.Header().Set("Content-Length", "1000")
				_, _ = io.WriteString(w, "{")
				return
			case "502":
				w.WriteHeader(http.StatusBadGateway)
				return
			}
		} else if s.gets++; s.gets == s.getFailsAt {
			w.WriteHeader(http.StatusInternalServerError)
			return
		} else if len(s.writes) != 0 && s.afterBody != "" {
			_, _ = io.WriteString(w, s.afterBody)
			return
		}
		fmt.Fprintf(w, `{"full_name":"o/r","html_url":"https://github.com/o/r","visibility":%q}`, s.visibility)
	})
	mux.HandleFunc("/repos/o/r/branches", func(w http.ResponseWriter, r *http.Request) {
		if s.branchCode != 0 {
			w.WriteHeader(s.branchCode)
			return
		}
		if s.branchBody != "" {
			_, _ = io.WriteString(w, s.branchBody)
			return
		}
		var page int
		_, _ = fmt.Sscan(r.URL.Query().Get("page"), &page)
		var items []string
		for i := (page - 1) * 100; i < s.branches && i < page*100; i++ {
			items = append(items, fmt.Sprintf(`{"name":"b%d"}`, i))
		}
		_, _ = io.WriteString(w, "["+strings.Join(items, ",")+"]")
	})
	s.Server = httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return s
}

func (s *visServer) run(t *testing.T, args ...string) (string, error) {
	t.Helper()
	return exec(t, "", append([]string{"--base", s.URL, "--token-file", tokenFile(t, "SEKRIT"), "o/r", "visibility"}, args...)...)
}

func TestVisibilityStatus(t *testing.T) {
	s := newVisServer(t, "internal")
	out, err := s.run(t, "status")
	if err != nil || !strings.Contains(out, "visibility: internal\n") || len(s.writes) != 0 {
		t.Fatalf("%v %q\n%s", err, s.writes, out)
	}
}

func TestVisibilityRefusedLocally(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"public"}, "needs --confirm o/r"},
		{[]string{"private"}, "needs --confirm o/r"},
		{[]string{"public", "--confirm", "o/R"}, "needs --confirm o/r"},
		{[]string{"private", "--confirm", "r", "--dry-run"}, "needs --confirm o/r"},
		{[]string{"status", "--confirm", "o/r"}, "--confirm applies to"},
		{[]string{"internal", "--confirm", "o/r"}, "want public, private or status"},
		{nil, "want public, private or status"},
	} {
		s := newVisServer(t, "private")
		out, err := s.run(t, tc.args...)
		if err == nil || !strings.Contains(err.Error(), tc.want) || s.gets != 0 || len(s.writes) != 0 {
			t.Errorf("%q: err=%v gets=%d writes=%q\n%s", tc.args, err, s.gets, s.writes, out)
		}
	}
}

func TestVisibilityNoop(t *testing.T) {
	for _, v := range []string{"public", "private"} {
		s := newVisServer(t, v)
		out, err := s.run(t, v, "--confirm", "o/r")
		if err != nil || !strings.Contains(out, "already so") || len(s.writes) != 0 {
			t.Errorf("%s: %v %q\n%s", v, err, s.writes, out)
		}
	}
}

func TestVisibilityChanges(t *testing.T) {
	for _, tc := range []struct {
		from, to    string
		want, never []string
	}{
		{"private", "public", []string{"going public", "Actions history", "published as activity", "whole git history", "every tag", "issues and pull requests"}, []string{"going from public"}},
		{"public", "private", []string{"going from public to private", "stars and watchers are erased", "detached", "domain takeover"}, []string{"going public"}},
		{"internal", "private", []string{"going from internal to private", "stars and watchers are erased", "forks remain public"}, []string{"going public", "going from public"}},
	} {
		s := newVisServer(t, tc.from)
		out, err := s.run(t, tc.to, "--confirm", "o/r")
		if err != nil {
			t.Fatalf("%s->%s: %v\n%s", tc.from, tc.to, err, out)
		}
		if len(s.writes) != 1 || s.writes[0] != `PATCH {"visibility":"`+tc.to+`"}` {
			t.Errorf("writes %q", s.writes)
		}
		for _, w := range append(tc.want, "visibility: "+tc.from+"\n", "branches (2):\n  b0\n  b1\n", "visibility: "+tc.to+" on o/r") {
			if !strings.Contains(out, w) {
				t.Errorf("%s->%s: missing %q in\n%s", tc.from, tc.to, w, out)
			}
		}
		for _, n := range tc.never {
			if strings.Contains(out, n) {
				t.Errorf("%s->%s: unwanted %q", tc.from, tc.to, n)
			}
		}
	}
}

func TestVisibilityDryRun(t *testing.T) {
	s := newVisServer(t, "private")
	out, err := s.run(t, "public", "--confirm", "o/r", "--dry-run")
	if err != nil || len(s.writes) != 0 || !strings.Contains(out, "would make it public") || !strings.Contains(out, "b1") {
		t.Fatalf("%v %q\n%s", err, s.writes, out)
	}
}

func TestVisibilityBranchPages(t *testing.T) {
	s := newVisServer(t, "private")
	s.branches = 201
	out, err := s.run(t, "public", "--confirm", "o/r", "--dry-run")
	if err != nil || !strings.Contains(out, "branches (201):") || !strings.Contains(out, "  b200\n") {
		t.Fatalf("%v\n%s", err, out)
	}
	s.branches = branchesPerPage * maxBranchPages
	out, err = s.run(t, "public", "--confirm", "o/r")
	if err == nil || !strings.Contains(err.Error(), "not listed in full") || len(s.writes) != 0 {
		t.Fatalf("%v %q\n%.200s", err, s.writes, out)
	}
}

func TestVisibilityUnreadSendsNothing(t *testing.T) {
	for name, set := range map[string]func(*visServer){
		"branches status": func(s *visServer) { s.branchCode = http.StatusForbidden },
		"branches body":   func(s *visServer) { s.branchBody = "{" },
		"branches null":   func(s *visServer) { s.branchBody = "null" },
		"no visibility":   func(s *visServer) { s.visibility = "" },
		"repository":      func(s *visServer) { s.getFailsAt = 1 },
	} {
		s := newVisServer(t, "private")
		set(s)
		out, err := s.run(t, "public", "--confirm", "o/r")
		if err == nil || len(s.writes) != 0 {
			t.Errorf("%s: %v %q\n%s", name, err, s.writes, out)
		}
	}
}

// A refused branch listing is reported as the server's answer, not as whatever
// its empty body fails to decode into.
func TestVisibilityBranchRefusalNamesTheStatus(t *testing.T) {
	s := newVisServer(t, "private")
	s.branchCode = http.StatusForbidden
	out, err := s.run(t, "public", "--confirm", "o/r")
	if err == nil || !strings.Contains(err.Error(), "403 Forbidden") {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestVisibilityReadBack(t *testing.T) {
	s := newVisServer(t, "private")
	s.stuck = true
	out, err := s.run(t, "public", "--confirm", "o/r")
	if err == nil || !strings.Contains(out, "GitHub accepted the change") || !strings.Contains(err.Error(), `reads back "private"`) || strings.Contains(out, "public on o/r") {
		t.Fatalf("%v\n%s", err, out)
	}
	s = newVisServer(t, "private")
	s.getFailsAt = 2
	out, err = s.run(t, "public", "--confirm", "o/r")
	if err == nil || !strings.Contains(err.Error(), "could not be read back") {
		t.Fatalf("%v\n%s", err, out)
	}
}

// An empty list is a list: a repository without a branch can still change.
func TestVisibilityNoBranches(t *testing.T) {
	s := newVisServer(t, "private")
	s.branches = 0
	out, err := s.run(t, "public", "--confirm", "o/r")
	if err != nil || !strings.Contains(out, "branches (0):") || len(s.writes) != 1 {
		t.Fatalf("%v %q\n%s", err, s.writes, out)
	}
}

// The server applies the PATCH and the reply is lost: the state is read, the
// outcome is one of three, and the PATCH is sent once.
func TestVisibilityReplyLost(t *testing.T) {
	for _, lose := range []string{"drop", "truncate", "502"} {
		for _, tc := range []struct {
			name string
			set  func(*visServer)
			want []string // in the output on success, else in the error
			ok   bool
		}{
			{"applied", func(*visServer) {}, []string{"reply to the PATCH was lost", "shows it was applied", "visibility: public on o/r"}, true},
			{"old value", func(s *visServer) { s.stuck = true }, []string{"not seen as applied", `reads back "private"`, "may be stale"}, false},
			{"get fails", func(s *visServer) { s.getFailsAt = 2 }, []string{"UNKNOWN", "run visibility status"}, false},
			{"bad body", func(s *visServer) { s.afterBody = "{" }, []string{"UNKNOWN", "run visibility status"}, false},
			{"no value", func(s *visServer) { s.afterBody = "{}" }, []string{"UNKNOWN", "run visibility status"}, false},
		} {
			s := newVisServer(t, "private")
			s.lose = lose
			tc.set(s)
			out, err := s.run(t, "public", "--confirm", "o/r")
			got := out
			if !tc.ok && err != nil {
				got = err.Error()
			}
			gets := 2
			if tc.ok {
				gets = 3 // the usual read-back follows
			}
			if (err == nil) != tc.ok || len(s.writes) != 1 || s.gets != gets || strings.Contains(out, "GitHub accepted") {
				t.Errorf("%s/%s: err=%v gets=%d writes=%q\n%s", lose, tc.name, err, s.gets, s.writes, out)
			}
			for _, w := range tc.want {
				if !strings.Contains(got, w) {
					t.Errorf("%s/%s: missing %q in\n%s", lose, tc.name, w, got)
				}
			}
		}
	}
}

// An accepted PATCH whose read-back cannot be decoded is not reported as a
// different value.
func TestVisibilityReadBackBody(t *testing.T) {
	for _, body := range []string{"{", "{}"} {
		s := newVisServer(t, "private")
		s.afterBody = body
		out, err := s.run(t, "public", "--confirm", "o/r")
		if err == nil || !strings.Contains(err.Error(), "the change to public was accepted, but the read-back body is unreadable") {
			t.Errorf("%q: %v\n%s", body, err, out)
		}
	}
}

// A request body that cannot be encoded is reported and nothing is written.
func TestVisibilityEncodeFailureSendsNothing(t *testing.T) {
	old := encodeVisibility
	t.Cleanup(func() { encodeVisibility = old })
	encodeVisibility = func(any) ([]byte, error) { return nil, errors.New("boom") }
	s := newVisServer(t, "private")
	out, err := s.run(t, "public", "--confirm", "o/r")
	if err == nil || !strings.Contains(err.Error(), "boom") || len(s.writes) != 0 {
		t.Fatalf("%v %q\n%s", err, s.writes, out)
	}
}

func TestVisibilityWriteErrors(t *testing.T) {
	for st, want := range map[int]string{
		http.StatusForbidden:           "may not administer",
		http.StatusNotFound:            "no such repository",
		http.StatusUnprocessableEntity: "organization policy",
		http.StatusInternalServerError: "not seen as applied",
	} {
		s := newVisServer(t, "private")
		s.patchStatus = st
		out, err := s.run(t, "public", "--confirm", "o/r")
		if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "Refused by server") {
			t.Errorf("%d: %v\n%s", st, err, out)
		}
	}
}
