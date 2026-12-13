// Copyright (c) the go-fleettools authors.
// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	cli "github.com/go-fleettools/fleettools/internal/hcli"
	rl "github.com/go-fleettools/fleettools/internal/reviewledger"
	"github.com/go-hamadryad/hamadryad/cobra"
)

func TestHookModeSpellings(t *testing.T) {
	for in, want := range map[string]bool{
		"-hook": true, "--hook": true, "--hook=true": true, "--hook=false": false,
		"--hook=yes": true, "--hooks": false, "--capture": false, "x": false,
	} {
		if got := hookMode([]string{"a", in}); got != want {
			t.Errorf("%s: got %v", in, got)
		}
	}
	if hookMode(nil) {
		t.Error("no args")
	}
}

func TestEntry(t *testing.T) {
	old := drive
	t.Cleanup(func() { drive = old })
	var gotArgs []string
	drive = func(_ *cobra.Command, args []string, _, _ io.Writer) int {
		gotArgs = args
		return 3
	}
	var out, errw bytes.Buffer
	plain := 0
	entry([]string{"--hook"}, &out, &errw, func() { plain++ })
	if plain != 0 || len(gotArgs) != 1 || !strings.Contains(errw.String(), "NOT judged") || !strings.Contains(errw.String(), "status 3") {
		t.Fatalf("hook path: plain=%d args=%v err=%q", plain, gotArgs, errw.String())
	}
	if !strings.Contains(out.String(), `"permissionDecision":"deny"`) || !strings.Contains(out.String(), "status 3") {
		t.Fatalf("a failed run must deny, got %q", out.String())
	}
	errw.Reset()
	out.Reset()
	drive = func(*cobra.Command, []string, io.Writer, io.Writer) int { return 0 }
	entry([]string{"--hook"}, &out, &errw, func() { plain++ })
	if errw.Len() != 0 || plain != 0 {
		t.Fatalf("clean hook run: %q", errw.String())
	}
	entry([]string{"--inspect"}, &out, &errw, func() { plain++ })
	if plain != 1 {
		t.Fatal("plain path not taken")
	}
	// The real driver, end to end.
	drive = cli.Drive
	setup(t, fakeFetch{})
	stdin = strings.NewReader("not json")
	errw.Reset()
	entry([]string{"--hook"}, &out, &errw, func() {})
	if !strings.Contains(errw.String(), "NOT judged: payload unreadable") || !strings.Contains(out.String(), `"permissionDecision":"deny"`) {
		t.Fatal(errw.String(), out.String())
	}
}

func TestCaptureOnlyDoesNotJudge(t *testing.T) {
	setup(t, fakeFetch{})
	_, e := run(t, "not json", "--capture")
	if strings.Contains(e, "NOT judged") || !strings.Contains(e, "captured") {
		t.Fatal(e)
	}
}

func TestCaptureFailure(t *testing.T) {
	setup(t, fakeFetch{})
	t.Setenv("HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	if _, e := run(t, "{}", "--capture"); !strings.Contains(e, "capture FAILED") {
		t.Fatalf("no config dir: %q", e)
	}
	file := writeBody(t, "x")
	t.Setenv("HOME", file)
	if _, e := run(t, "{}", "--capture"); !strings.Contains(e, "capture FAILED") {
		t.Fatalf("config dir is a file: %q", e)
	}
}

func TestInspectErrors(t *testing.T) {
	setup(t, fakeFetch{})
	if _, e := run(t, "", "--inspect", filepath.Join(t.TempDir(), "absent")); !strings.Contains(e, "no such file") {
		t.Fatal(e)
	}
	if _, e := run(t, "", "--inspect", writeBody(t, "not json")); e == "" {
		t.Fatal("non-JSON accepted")
	}
}

func hookJSON(t *testing.T, tool, command, stdout string) string {
	return payload(t, map[string]any{
		"hook_event_name": "PostToolUse", "tool_name": tool, "session_id": "s1",
		"agent_id": "r", "agent_type": "reviewer",
		"tool_input":    map[string]string{"command": command},
		"tool_response": map[string]string{"stdout": stdout},
	})
}

func ledgerExists(t *testing.T) bool {
	t.Helper()
	lp, err := rl.LedgerPath()
	if err != nil {
		t.Fatal(err)
	}
	_, err = os.Stat(lp)
	return err == nil
}

func TestPostRefusals(t *testing.T) {
	good := "Verdict: approve\nhead " + head + "\n"
	bf := writeBody(t, good)
	cmdFor := func(p string) string { return "ghissue o/r 7 comment --body-file " + p }

	atBound := "Verdict: approve " + head + "\n" + strings.Repeat("x", maxBody-len("Verdict: approve "+head+"\n"))
	over := atBound + "x"
	if len(atBound) != maxBody {
		t.Fatalf("fixture %d", len(atBound))
	}

	cases := []struct {
		name, tool, command, stdout, want string
		wantLedger                        bool
		prep                              func(t *testing.T)
	}{
		{"not Bash", "Read", cmdFor(bf), url, "", false, nil},
		{"no ghissue", "Bash", "ls " + bf, url, "", false, nil},
		{"body missing", "Bash", cmdFor(filepath.Join(t.TempDir(), "gone")), url, "NOT recorded", false, nil},
		{"body over bound", "Bash", cmdFor(writeBody(t, over)), url, "over", false, nil},
		{"body at bound", "Bash", cmdFor(writeBody(t, atBound)), url, "recorded", true, nil},
		{"PR number 0", "Bash", cmdFor(bf), "https://github.com/o/r/pull/0#issuecomment-1", "is not a comment URL", false, nil},
		{"key error", "Bash", cmdFor(bf), url, "NOT recorded: no key", false, func(*testing.T) {
			newKeys = func() rl.KeyStore { return fakeKeys{} }
		}},
		{"no config dir", "Bash", cmdFor(bf), url, "NOT recorded", false, func(t *testing.T) {
			t.Setenv("HOME", "")
			t.Setenv("XDG_CONFIG_HOME", "")
		}},
		{"ledger dir is a file", "Bash", cmdFor(bf), url, "NOT recorded", false, func(t *testing.T) {
			f := writeBody(t, "x")
			t.Setenv("HOME", f)
			t.Setenv("XDG_CONFIG_HOME", f)
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			setup(t, fakeFetch{})
			// The stored comment is the body file, as ghissue posted it.
			if _, p, ok := strings.Cut(c.command, "--body-file "); ok {
				stored, _ := os.ReadFile(p)
				newFetcher = func() (Fetcher, error) { return fakeFetch{body: stored}, nil }
			}
			if c.prep != nil {
				c.prep(t)
			}
			_, e := run(t, hookJSON(t, c.tool, c.command, c.stdout), "--hook")
			if c.want == "" && strings.Contains(e, "recorded") || c.want != "" && !strings.Contains(e, c.want) {
				t.Fatalf("stderr %q", e)
			}
			if c.wantLedger && !ledgerExists(t) {
				t.Fatal("ledger not written")
			}
			if !c.wantLedger && c.prep == nil && ledgerExists(t) {
				t.Fatal("ledger written")
			}
		})
	}
}

func TestPostNeedsExactlyOneURL(t *testing.T) {
	bf := writeBody(t, "Verdict: approve\nhead "+head+"\n")
	cmd := "ghissue o/r 7 comment --body-file " + bf
	two := url + " " + strings.Replace(url, "99", "98", 1)
	for stdout, want := range map[string]string{"done": "printed 0", two: "printed 2"} {
		setup(t, fakeFetch{})
		_, e := run(t, hookJSON(t, "Bash", cmd, stdout), "--hook")
		if !strings.Contains(e, want) || ledgerExists(t) {
			t.Errorf("%q: %q", stdout, e)
		}
	}
}

func TestEventsOtherThanToolUseAreIgnored(t *testing.T) {
	setup(t, fakeFetch{})
	out, e := run(t, `{"hook_event_name":"Stop"}`, "--hook")
	if out != "" || e != "" {
		t.Fatalf("%q %q", out, e)
	}
}

func preJSON(t *testing.T, tool, command, agent string) string {
	return payload(t, map[string]any{
		"hook_event_name": "PreToolUse", "tool_name": tool, "agent_id": agent,
		"tool_input": map[string]string{"command": command},
	})
}

// TestEvidenceOutsideAGatedCallIsRefused: the hook denies a command that
// carries --review or a review URL anywhere but in a plain ghmerge call, and a
// merge that names two pull request numbers.
func TestEvidenceOutsideAGatedCallIsRefused(t *testing.T) {
	for name, command := range map[string]string{
		"ls":          "frob --review " + url,
		"copy":        "./gm o/r 7 --review " + url,
		"git alias":   "git -c alias.x='!ghmerge o/r 7 --review " + url + "' x",
		"two numbers": "ghmerge o/r 7 8 --review " + url,
	} {
		setup(t, fakeFetch{})
		out, _ := run(t, preJSON(t, "Bash", command, ""), "--hook")
		if !strings.Contains(out, `"deny"`) {
			t.Errorf("%s: not denied: %q", name, out)
		}
	}
}

func TestGateSkips(t *testing.T) {
	bad := fakeFetch{err: errors.New("net")}
	for name, c := range map[string]struct{ tool, command string }{
		// A non-Bash tool that carries a command is no longer skipped: it is
		// refused (#588), see TestPayloadWithoutToolOrCommandFailsClosed.
		"no flag, ls":      {"Bash", "ls --color"}, // review evidence outside a gated call is refused: TestEvidenceOutsideAGatedCallIsRefused
		"no review flag":   {"Bash", "ghmerge o/r 7"},
		"review not given": {"Bash", "ghrelease o/r --review"},
	} {
		setup(t, bad)
		if out, _ := run(t, preJSON(t, c.tool, c.command, ""), "--hook"); out != "" {
			t.Errorf("%s: denied %s", name, out)
		}
	}
}

func TestGateEveryReviewIsJudged(t *testing.T) {
	recordReview(t, fakeFetch{head: head, body: []byte(reviewText)})
	two := func(a, b string) string { return "ghmerge o/r 7 --review " + a + " --review " + b }
	for name, cmd := range map[string]string{
		"first bad":  two("https://example.com/x", url),
		"second bad": two(url, "https://example.com/x"),
	} {
		out, _ := run(t, preJSON(t, "Bash", cmd, ""), "--hook")
		if !strings.Contains(out, "not a GitHub comment URL") {
			t.Errorf("%s: %q", name, out)
		}
	}
	if out, _ := run(t, preJSON(t, "Bash", two(url, url), ""), "--hook"); out != "" {
		t.Fatalf("two good: %s", out)
	}
}

func TestJudgeFailsClosed(t *testing.T) {
	agent := fakeFetch{viewer: "bot", author: "bot", head: head, body: []byte("Verdict: approve " + head)}
	cases := []struct {
		name string
		ff   fakeFetch
		prep func(t *testing.T)
		want string
	}{
		{"comment unreadable", fakeFetch{commentErr: errors.New("c")}, nil, "comment unreadable"},
		{"no config dir", agent, func(t *testing.T) {
			t.Setenv("HOME", "")
			t.Setenv("XDG_CONFIG_HOME", "")
		}, "NOT judged"},
		{"ledger unreadable", agent, func(t *testing.T) {
			lp, _ := rl.LedgerPath()
			if err := os.MkdirAll(lp, 0o700); err != nil {
				t.Fatal(err)
			}
		}, "ledger unreadable"},
		{"key error", agent, func(*testing.T) { newKeys = func() rl.KeyStore { return fakeKeys{} } }, "no key"},
		{"head unreadable", fakeFetch{viewer: "bot", author: "bot", headErr: errors.New("h")}, nil, "PR head unreadable"},
		{"no record", agent, nil, "no signed record"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			setup(t, c.ff)
			if c.prep != nil {
				c.prep(t)
			}
			out, _ := run(t, preJSON(t, "Bash", "ghmerge o/r 7 --review "+url, "impl"), "--hook")
			if !strings.Contains(out, `"permissionDecision":"deny"`) || !strings.Contains(out, c.want) {
				t.Fatalf("want deny %q, got %q", c.want, out)
			}
		})
	}
}

func TestJudgeFetcherUnavailable(t *testing.T) {
	setup(t, fakeFetch{})
	// A usable fetcher beside the error: the error alone must refuse.
	ok := fakeFetch{author: "bot", head: head, body: []byte(reviewText)}
	newFetcher = func() (Fetcher, error) { return ok, errors.New("no token") }
	out, _ := run(t, preJSON(t, "Bash", "ghmerge o/r 7 --review "+url, ""), "--hook")
	if !strings.Contains(out, "NOT judged: no token") {
		t.Fatal(out)
	}
}

// ghFetcher against a local server: the token file, the status check and the
// JSON decoding each get a refusal.
func TestGhFetcher(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/rate_limit", func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `{"resources":{"core":{"remaining":5000},"graphql":{"remaining":5000}}}`)
	})
	mux.HandleFunc("/user", func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, `{"login":"bot"}`) })
	mux.HandleFunc("/repos/o/r/issues/comments/99", func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `{"body":"hi","user":{"login":"bot"}}`)
	})
	mux.HandleFunc("/repos/o/r/pulls/7", func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `{"head":{"sha":"`+head+`"}}`)
	})
	mux.HandleFunc("/repos/o/r/pulls/9", func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, `not json`) })
	srv := httptest.NewServer(mux)
	defer srv.Close()

	tok := filepath.Join(t.TempDir(), "tok")
	if err := os.WriteFile(tok, []byte("ghp_x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	g := ghFetcher{tokenFile: tok, base: srv.URL}
	if a, b, err := g.Comment("o/r", "99"); err != nil || a != "bot" || string(b) != "hi" {
		t.Fatal(a, string(b), err)
	}
	if h, err := g.PRHead("o/r", 7); err != nil || h != head {
		t.Fatal(h, err)
	}
	if _, err := g.PRHead("o/r", 8); err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("a missing PR: %v", err)
	}
	if _, err := g.PRHead("o/r", 9); err == nil {
		t.Fatal("bad JSON accepted")
	}
	if _, _, err := (ghFetcher{tokenFile: filepath.Join(t.TempDir(), "none"), base: srv.URL}).Comment("o/r", "99"); err == nil {
		t.Fatal("missing token file accepted")
	}
	if _, _, err := (ghFetcher{tokenFile: tok, base: "http://127.0.0.1:1"}).Comment("o/r", "99"); err == nil {
		t.Fatal("unreachable server accepted")
	}
}

// The production seams, captured before any test replaces them.
var (
	realFetcher = newFetcher
	realKeys    = newKeys
)

func TestDefaultSeams(t *testing.T) {
	if f, err := realFetcher(); err != nil || f == nil {
		t.Fatal(f, err)
	}
	if realKeys() == nil {
		t.Fatal("no key store")
	}
}
