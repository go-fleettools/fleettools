package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const reviewed = "67746b977cfa25cf87a9cea0ed7533d8cdeb48ac"

type heldRun struct {
	*server
	head, event, conclusion string
	readCode, approveCode   int
	id                      string // the run id the read replies with
	rereadCode              int    // if set, the read's status after the POST
}

// newHeldRun serves run 8, held for approval until a POST releases it.
func newHeldRun(t *testing.T) *heldRun {
	t.Helper()
	s := &heldRun{server: &server{}, head: reviewed, event: "pull_request", conclusion: "action_required", readCode: 200, approveCode: 201, id: "8"}
	status := "completed"
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/o/r/actions/runs/8", func(w http.ResponseWriter, r *http.Request) {
		s.record(r)
		if s.readCode != 200 {
			w.WriteHeader(s.readCode)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
			return
		}
		_, _ = io.WriteString(w, `{"id":`+s.id+`,"name":"CI","head_branch":"patch-1","head_sha":"`+s.head+`","event":"`+s.event+`","status":"`+status+`","conclusion":"`+s.conclusion+`","head_repository":{"full_name":"fork/r"},"html_url":"https://github.com/o/r/actions/runs/8"}`)
	})
	mux.HandleFunc("/repos/o/r/actions/runs/8/approve", func(w http.ResponseWriter, r *http.Request) {
		s.record(r)
		if s.approveCode != 201 {
			w.WriteHeader(s.approveCode)
			_, _ = io.WriteString(w, `{"message":"This run is not from a fork pull request"}`)
			return
		}
		status, s.conclusion = "queued", ""
		if s.rereadCode != 0 {
			s.readCode = s.rereadCode
		}
		w.WriteHeader(201)
	})
	s.Server = httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return s
}

func approve(t *testing.T, s *heldRun, more ...string) (string, error) {
	t.Helper()
	return exec(t, s.server, append([]string{"o/r", "approve", "8"}, more...)...)
}

func TestApproveShowsTargetSendsThenRereads(t *testing.T) {
	for _, head := range []string{reviewed, strings.ToUpper(reviewed)} {
		s := newHeldRun(t)
		out, err := approve(t, s, "--head", head)
		if err != nil {
			t.Fatal(err, out)
		}
		for _, want := range []string{`"CI"`, "patch-1", "fork/r", reviewed, "pull_request", "completed/action_required", "/actions/runs/8", "now queued"} {
			if !strings.Contains(out, want) {
				t.Errorf("output lacks %q:\n%s", want, out)
			}
		}
		if got := strings.Join(s.methods, " "); got != "GET POST GET" {
			t.Errorf("requests %q", got)
		}
		if s.paths[1] != "/repos/o/r/actions/runs/8/approve" || s.auth[1] != "Bearer SEKRIT" || s.bodies[1] != "" {
			t.Errorf("POST %q auth %q body %q", s.paths[1], s.auth[1], s.bodies[1])
		}
	}
}

func TestApproveDryRunSendsOnlyTheRead(t *testing.T) {
	s := newHeldRun(t)
	out, err := approve(t, s, "--head", reviewed, "--dry-run")
	if err != nil || !strings.Contains(out, "would approve run 8") || strings.Join(s.methods, " ") != "GET" {
		t.Fatalf("err=%v methods=%v out=%s", err, s.methods, out)
	}
}

// Each refusal about the run reads it, says why, and sends no POST.
func TestApproveRefusalsSendNoPOST(t *testing.T) {
	for name, c := range map[string]struct {
		set  func(*heldRun)
		want string
	}{
		"pushed after review": {func(s *heldRun) { s.head = strings.Repeat("a", 40) }, "not the reviewed"},
		"no head sha":         {func(s *heldRun) { s.head = "" }, "not the reviewed"},
		"not held":            {func(s *heldRun) { s.conclusion = "failure" }, "action_required awaits"},
		"still running":       {func(s *heldRun) { s.conclusion = "" }, "action_required awaits"},
		"pull_request_target": {func(s *heldRun) { s.event = "pull_request_target" }, "only pull_request"},
		"push":                {func(s *heldRun) { s.event = "push" }, "only pull_request"},
		"no event":            {func(s *heldRun) { s.event = "" }, "only pull_request"},
	} {
		for _, dry := range []string{"--dry-run=false", "--dry-run"} {
			s := newHeldRun(t)
			c.set(s)
			out, err := approve(t, s, "--head", reviewed, dry)
			if err == nil || !strings.Contains(err.Error(), c.want) || s.writes() != 0 {
				t.Errorf("%s %s: err=%v writes=%d out=%s", name, dry, err, s.writes(), out)
			}
		}
	}
}

// A bad or missing --head, and flags of other verbs, are refused before any
// request at all.
func TestApproveLocalRefusalsSendNothing(t *testing.T) {
	s := newHeldRun(t)
	for name, c := range map[string]struct {
		args []string
		want string
	}{
		"no head":     {nil, "needs --head"},
		"short head":  {[]string{"--head", reviewed[:7]}, "needs --head"},
		"39":          {[]string{"--head", reviewed[:39]}, "needs --head"},
		"41":          {[]string{"--head", reviewed + "a"}, "needs --head"},
		"not hex":     {[]string{"--head", strings.Repeat("g", 40)}, "needs --head"},
		"newline":     {[]string{"--head", reviewed + "\n"}, "needs --head"},
		"failed":      {[]string{"--head", reviewed, "--failed"}, "--failed applies"},
		"ref":         {[]string{"--head", reviewed, "--ref", "main"}, "apply to dispatch"},
		"input":       {[]string{"--head", reviewed, "--input", "a=b"}, "apply to dispatch"},
		"inputs file": {[]string{"--head", reviewed, "--inputs-file", "x"}, "apply to dispatch"},
	} {
		out, err := approve(t, s, c.args...)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err=%v out=%s", name, err, out)
		}
	}
	for _, args := range [][]string{
		{"o/r", "rerun", "8", "--head", reviewed},
		{"o/r", "cancel", "8", "--head", reviewed},
		{"o/r", "dispatch", "ci.yml", "--ref", "main", "--head", reviewed},
	} {
		if out, err := exec(t, s.server, args...); err == nil || !strings.Contains(err.Error(), "--head applies") {
			t.Errorf("%v: err=%v out=%s", args, err, out)
		}
	}
	if len(s.methods) != 0 {
		t.Errorf("local refusals reached the server: %v", s.methods)
	}
}

// A reply about another run is not the run that was asked for.
func TestApproveOtherRunIDSendsNoPOST(t *testing.T) {
	s := newHeldRun(t)
	s.id = "9"
	out, err := approve(t, s, "--head", reviewed)
	if err == nil || !strings.Contains(err.Error(), "asked for 8, the reply is about run 9") || s.writes() != 0 {
		t.Fatalf("err=%v writes=%d out=%s", err, s.writes(), out)
	}
}

// A reply with no id is said to have none, not to be about run 0.
func TestApproveReplyWithoutID(t *testing.T) {
	s := newHeldRun(t)
	s.id = "0"
	out, err := approve(t, s, "--head", reviewed)
	if err == nil || !strings.Contains(err.Error(), "carried no id") || s.writes() != 0 {
		t.Fatalf("err=%v writes=%d out=%s", err, s.writes(), out)
	}
}

// 201 is the documented success; any other status, 2xx included, is a failure.
func TestApproveOnly201IsSuccess(t *testing.T) {
	for _, code := range []int{200, 202} {
		s := newHeldRun(t)
		s.approveCode = code
		out, err := approve(t, s, "--head", reviewed)
		if err == nil || !strings.Contains(err.Error(), http.StatusText(code)) || strings.Contains(out, "sent:") {
			t.Errorf("POST %d: err=%v out=%s", code, err, out)
		}
	}
}

func TestApproveFailedRereadIsNotSuccess(t *testing.T) {
	s := newHeldRun(t)
	s.rereadCode = 404
	out, err := approve(t, s, "--head", reviewed)
	if err == nil || !strings.Contains(err.Error(), "sent (approve run 8), but re-reading it failed") || strings.Contains(out, "sent:") {
		t.Fatalf("err=%v out=%s", err, out)
	}
	if got := strings.Join(s.methods, " "); got != "GET POST GET" {
		t.Errorf("requests %q", got)
	}
}

func TestApproveAPIErrors(t *testing.T) {
	for _, code := range []int{403, 404} {
		s := newHeldRun(t)
		s.approveCode = code
		out, err := approve(t, s, "--head", reviewed)
		if err == nil || !strings.Contains(err.Error(), http.StatusText(code)) || !strings.Contains(err.Error(), "not from a fork") || strings.Contains(out, "sent:") {
			t.Errorf("POST %d: err=%v out=%s", code, err, out)
		}
		s = newHeldRun(t)
		s.readCode = code
		if _, err := approve(t, s, "--head", reviewed); err == nil || !strings.Contains(err.Error(), http.StatusText(code)) || s.writes() != 0 {
			t.Errorf("GET %d: err=%v writes=%d", code, err, s.writes())
		}
	}
}
