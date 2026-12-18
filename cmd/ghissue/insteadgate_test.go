package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestInsteadOfPRRefusesTextWithoutTheFlag(t *testing.T) {
	s := newServer(t)
	rs := repoServer(t, true)
	cases := []struct {
		name string
		args []string
	}{
		{"comment", []string{"o/r", "7", "--base", s.URL, "--token-file", tokenFile(t, "k"), "--body-file", bodyFile(t, "hi")}},
		{"new", []string{"o/r", "--new", "--title", "t", "--base", rs.URL, "--token-file", tokenFile(t, "k"), "--body-file", bodyFile(t, "hi")}},
		{"comment with close", []string{"o/r", "7", "--close", "--base", s.URL, "--token-file", tokenFile(t, "k"), "--body-file", bodyFile(t, "hi")}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := execBare(t, c.args...)
			if err == nil {
				t.Fatal("text was accepted without --instead-of-pr")
			}
			for _, want := range []string{"PULL REQUEST", "regression test", "--instead-of-pr \"<kind>: <detail>\"", "review", "close-note"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("refusal lacks %q:\n%v", want, err)
				}
			}
		})
	}
	if len(s.methods) != 0 || len(rs.methods) != 0 {
		t.Errorf("the refusal reached the network: %v %v", s.methods, rs.methods)
	}
}

func TestInsteadOfPRRefusesAnEmptyOrBlankReason(t *testing.T) {
	s := newServer(t)
	for _, reason := range []string{"", "   ", "\t \n"} {
		for _, args := range [][]string{
			{"o/r", "7", "--base", s.URL, "--token-file", tokenFile(t, "k"), "--body-file", bodyFile(t, "hi"), "--instead-of-pr", reason},
			{"o/r", "--new", "--title", "t", "--base", s.URL, "--token-file", tokenFile(t, "k"), "--body-file", bodyFile(t, "hi"), "--instead-of-pr", reason},
		} {
			if _, err := execBare(t, args...); err == nil || !strings.Contains(err.Error(), "--instead-of-pr") ||
				!strings.Contains(err.Error(), "say which kind it is") {
				t.Errorf("reason %q: err = %v", reason, err)
			}
		}
	}
	if len(s.methods) != 0 {
		t.Errorf("a refusal reached the network: %v", s.methods)
	}
}

func TestInsteadOfPRRefusesAMultiLineReason(t *testing.T) {
	if _, err := gateInsteadOfPR("decision: a\nb"); err == nil {
		t.Error("a two-line reason was accepted")
	}
	if _, err := gateInsteadOfPR("decision: " + strings.Repeat("x", maxInsteadText+1)); err == nil {
		t.Error("an over-long reason was accepted")
	}
	r, err := gateInsteadOfPR("  Upstream :  has no CI to run a test  ")
	if err != nil || r.Kind != "upstream" || r.Detail != "has no CI to run a test" || r.String() != "upstream: has no CI to run a test" {
		t.Errorf("got %+v, %v", r, err)
	}
	if r, err := gateInsteadOfPR("decision"); err != nil || r.String() != "decision" {
		t.Errorf("a bare kind: got %q, %v", r, err)
	}
}

// refServer stands in for the API: the comment endpoint of newServer, and the
// references the kinds read.
func refServer(t *testing.T) *httptest.Server {
	t.Helper()
	pr := func(state string, merged bool) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer k" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = io.WriteString(w, `{"number":1,"state":"`+state+`","merged":`+map[bool]string{true: "true", false: "false"}[merged]+`}`)
		}
	}
	status := func(code int) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) { http.Error(w, "nope\nsecond line", code) }
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/o/r/issues/7/comments", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"html_url":"https://github.com/o/r/issues/7#issuecomment-1"}`)
	})
	mux.HandleFunc("/repos/o/r/issues/7", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"number":7,"state":"open","title":"a title","html_url":"https://github.com/o/r/issues/7"}`)
	})
	mux.HandleFunc("/repos/o/r/pulls/1", pr("open", false))
	mux.HandleFunc("/repos/o/r/pulls/2", pr("closed", false))
	mux.HandleFunc("/repos/o/r/pulls/3", pr("closed", true))
	mux.HandleFunc("/repos/o/r/issues/4", pr("open", false))
	mux.HandleFunc("/repos/o/r/issues/5", pr("closed", false))
	mux.HandleFunc("/repos/o/r/pulls/6", status(http.StatusInternalServerError))
	mux.HandleFunc("/repos/o/r/pulls/9", status(http.StatusForbidden))
	mux.HandleFunc("/repos/o/r/pulls/10", status(http.StatusUnauthorized))
	mux.HandleFunc("/repos/o/r/pulls/11", func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "not json") })
	mux.HandleFunc("/repos/o/r/pulls/12", func(w http.ResponseWriter, r *http.Request) {
		// a connection cut mid-request stands for a timeout: both reach the
		// client as a transport error.
		hj := w.(http.Hijacker)
		c, _, _ := hj.Hijack()
		_ = c.Close()
	})
	s := httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return s
}

func postWith(t *testing.T, base, reason string) (string, error) {
	t.Helper()
	return execBare(t, "o/r", "7", "--base", base, "--token-file", tokenFile(t, "k"),
		"--body-file", bodyFile(t, "hello"), "--instead-of-pr", reason)
}

func TestInsteadOfPRAcceptsEveryKind(t *testing.T) {
	s := refServer(t)
	for _, reason := range []string{
		"review: o/r#1",
		"blocked: o/r#4",
		"decision",
		"decision: which release train?",
		"answer",
		"answer: the question above",
		"upstream",
		"upstream: yaml/go-yaml",
		"close-note: o/r#3",
		"  REVIEW : o/r#1 ",
	} {
		t.Run(reason, func(t *testing.T) {
			out, err := postWith(t, s.URL, reason)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out, "issuecomment-1") || !strings.Contains(out, "instead of a pull request because: ") {
				t.Errorf("output lacks the URL or the reason:\n%s", out)
			}
		})
	}
}

func TestInsteadOfPRRefusesTheIncidentAndUnknownKinds(t *testing.T) {
	s := refServer(t)
	for _, reason := range []string{
		"tracking-issue progress summary of four merged PRs, no code change",
		"progress: four PRs merged",
		"status: all green",
		"summary: of the day",
		"recap: of the week",
		"maintainers asked for a question first",
		"nonsense: o/r#1",
		"review o/r#1",
		"decision about the thing",
		":",
	} {
		t.Run(reason, func(t *testing.T) {
			_, err := postWith(t, s.URL, reason)
			if err == nil {
				t.Fatal("accepted")
			}
			for _, k := range insteadKinds {
				if !strings.Contains(err.Error(), k.name) {
					t.Errorf("refusal does not list kind %q:\n%v", k.name, err)
				}
			}
			recap := strings.Contains(reason, "progress") || strings.Contains(reason, "status") ||
				strings.Contains(reason, "summary") || strings.Contains(reason, "recap")
			if got := strings.Contains(err.Error(), recapRefusal); got != recap {
				t.Errorf("recap sentence present = %v, want %v:\n%v", got, recap, err)
			}
		})
	}
}

func TestInsteadOfPRRefusesABadOrWrongStateRef(t *testing.T) {
	s := refServer(t)
	cases := []struct{ reason, want string }{
		{"review: o/r#2", "is not open"},
		{"review: o/r#3", "is not open"},
		{"blocked: o/r#5", "is not open"},
		{"close-note: o/r#1", "not a merged pull request"},
		{"close-note: o/r#2", "not a merged pull request"},
		{"review: o/r#6", "500"},
		{"review: o/r#9", "403"},
		{"review: o/r#10", "401"},
		{"review: o/r#99", "404"},
		{"blocked: o/r#99", "404"},
		{"review: o/r#11", "not JSON"},
		{"review: o/r#12", "could not be read"},
		{"review", "is not owner/repo#N"},
		{"review: o/r", "is not owner/repo#N"},
		{"review: o/r#0", "positive"},
		{"review: o/r#x", "positive"},
		{"review: o/../r#1", "owner/repo"},
		{"close-note: ", "owner/repo#N"},
	}
	for _, c := range cases {
		t.Run(c.reason, func(t *testing.T) {
			out, err := postWith(t, s.URL, c.reason)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
			if strings.Contains(out, "issuecomment") {
				t.Error("the comment was posted")
			}
		})
	}
}

func TestInsteadOfPRRefRefusalNeverReachesThePost(t *testing.T) {
	s := newServer(t)
	// newServer knows no pulls: a 404 on the ref, and nothing may be posted.
	if _, err := postWith(t, s.URL, "review: o/r#1"); err == nil {
		t.Fatal("accepted")
	}
	for _, m := range s.methods {
		if m != http.MethodGet {
			t.Errorf("a %s reached the API after a refused reference", m)
		}
	}
}

func TestInsteadOfPRRefKindNeedsAUsableBaseAndToken(t *testing.T) {
	// the refusal is the base's own, reached before any request is built.
	_, err := execBare(t, "o/r", "7", "--base", "http://example.com", "--token-file", tokenFile(t, "k"),
		"--body-file", bodyFile(t, "hi"), "--instead-of-pr", "review: o/r#1")
	if err == nil || strings.Contains(err.Error(), "could not be read") {
		t.Errorf("a base the token may not be sent to: err = %v", err)
	}
	// an unreadable token file is refused before a request reaches the server.
	hits := 0
	s := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits++ }))
	t.Cleanup(s.Close)
	_, err = execBare(t, "o/r", "7", "--base", s.URL, "--token-file", "/nonexistent/tok",
		"--body-file", bodyFile(t, "hi"), "--instead-of-pr", "review: o/r#1")
	if err == nil || hits != 0 || strings.Contains(err.Error(), "could not be read") {
		t.Errorf("an unreadable token file: err = %v, %d request(s)", err, hits)
	}
	// a kind with no reference needs neither.
	if err := confirmInstead(insteadReason{Kind: "decision"}, "http://example.com", "/nonexistent/tok"); err != nil {
		t.Errorf("decision read the network or the token: %v", err)
	}
}

func TestInsteadOfPRAcceptsAReasonAndKeepsItOffGitHub(t *testing.T) {
	const why = "answer: maintainers asked for a question first"
	s := newServer(t)
	out, err := execBare(t, "o/r", "7", "--base", s.URL, "--token-file", tokenFile(t, "k"),
		"--body-file", bodyFile(t, "hello"), "--instead-of-pr", why)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "issuecomment-1") || !strings.Contains(out, why) {
		t.Errorf("output lacks the URL or the reason:\n%s", out)
	}
	if got := s.bodies[len(s.bodies)-1]; got != `{"body":"hello"}` || strings.Contains(got, "maintainers") {
		t.Errorf("sent %q: the reason must not reach GitHub", got)
	}

	rs := repoServer(t, true)
	out, err = execBare(t, "o/r", "--new", "--title", "t", "--base", rs.URL, "--token-file", tokenFile(t, "k"),
		"--body-file", bodyFile(t, "why"), "--instead-of-pr", why)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "created:") || !strings.Contains(out, why) {
		t.Errorf("--new output lacks the URL or the reason:\n%s", out)
	}
	for _, b := range rs.bodies {
		if strings.Contains(b, "maintainers") {
			t.Errorf("the reason reached GitHub: %s", b)
		}
	}
}

func TestInsteadOfPRDoesNotCoverStateChangesWithoutText(t *testing.T) {
	for _, flag := range []string{"--close", "--reopen"} {
		s := newServer(t)
		if _, err := execBare(t, "o/r", "7", flag, "--base", s.URL, "--token-file", tokenFile(t, "k")); err != nil {
			t.Errorf("%s without text was refused: %v", flag, err)
		}
	}
}

func TestInsteadOfPRDoesNotCoverEditingExistingText(t *testing.T) {
	s := editServer(t)
	if _, err := execBare(t, "o/r", "7", "--edit", "--base", s.URL, "--token-file", tokenFile(t, "k"),
		"--body-file", bodyFile(t, "fresh body")); err != nil {
		t.Errorf("--edit was refused: %v", err)
	}
}

// FuzzParseInsteadReason: the parser never panics, and what it accepts is a
// kind of the closed set whose reference, when the kind has one, is well formed.
func FuzzParseInsteadReason(f *testing.F) {
	for _, s := range []string{
		"", "review: o/r#1", "blocked: o/r#4", "decision", "answer: x", "upstream", "close-note: o/r#3",
		"tracking-issue progress summary of four merged PRs, no code change",
		"review: o/r#0", "review: ../..#1", "review: o/r#99999999999999999999", "a\nb", ":", "::", "REVIEW:o/r#1",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		r, err := parseInsteadReason(s)
		if err != nil {
			return
		}
		known := false
		for _, k := range insteadKinds {
			if k.name == r.Kind {
				known = true
				if (k.need != refNone) != (r.Num > 0) {
					t.Fatalf("%q: kind %s need %d but ref %+v", s, k.name, k.need, r)
				}
			}
		}
		if !known {
			t.Fatalf("%q accepted with unknown kind %q", s, r.Kind)
		}
		if r.Num > 0 && (!repoName(r.Owner) || !repoName(r.Repo)) {
			t.Fatalf("%q accepted with a bad repository %+v", s, r)
		}
		if strings.ContainsAny(r.String(), "\r\n") {
			t.Fatalf("%q accepted with a multi-line reason", s)
		}
	})
}
