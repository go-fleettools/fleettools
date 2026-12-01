package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"strings"
	"testing"
	"time"
)

// Round 6 (review 491e): repros ported from the reviewer, each asserted.

func r6repo(t *testing.T) string {
	t.Helper()
	repo := repoWith(t, map[string]string{"a/a.go": readTestdata(t, "loop/loop.go")})
	if _, err := gitIn(repo, "branch", "review-td"); err != nil {
		t.Fatal(err)
	}
	return repo
}

// A command that sends nothing, or only moves a local ref, is not denied.
func TestNoOpAndLocalPushesAreNotDenied(t *testing.T) {
	repo := r6repo(t)
	for _, c := range []string{
		"git push --dry-run origin review-td",
		"git push -n origin review-td",
		"gitpush --dry-run origin review-td",
		"git push --help",
		"git push -h",
		"gitpush --help",
		"gitpush -h",
		"git push . review-td:refs/heads/copy",
		"git push .",
	} {
		code, out, _ := hookRun(t, repo, c)
		if code != 0 || out != "" {
			t.Errorf("%q sends nothing but is judged: exit %d %q", c, code, out)
		}
	}
	// the control: the same push without the flag is still denied
	if _, out, _ := hookRun(t, repo, "git push origin review-td"); !strings.Contains(out, `"deny"`) {
		t.Errorf("a real push is not denied: %q", out)
	}
}

// A push the shell assembles from pieces, or an alias, is NOT JUDGED with a note.
func TestASplicedPushIsSaidNotSilent(t *testing.T) {
	repo := r6repo(t)
	for _, c := range []string{
		"git p''ush origin review-td",
		`git pu\sh origin review-td`,
		`git "pu"sh origin review-td`,
		`g\it push origin review-td`,
		`g'it' push origin review-td`,
		`g\it p origin review-td`,
		`"git" status`,
		"git p origin review-td", // alias.p=push in the user's config
		"git -C . p origin review-td",
		"command git push origin review-td",
		"cd x && git p origin review-td",
	} {
		code, out, errOut := hookRun(t, repo, c)
		if code != 0 || out != "" || !strings.Contains(errOut, "NOT JUDGED") {
			t.Errorf("%q: want a NOT JUDGED note: exit %d stdout %q stderr %q", c, code, out, errOut)
		}
	}
	// no noise on the ordinary commands
	for _, c := range []string{`git commit -m "fix a bug"`, "git status", "git log --oneline", "go test ./..."} {
		if _, ok := hookNote(t, repo, c); ok {
			t.Errorf("%q is noted", c)
		}
	}
}

func hookNote(t *testing.T, repo, c string) (string, bool) {
	t.Helper()
	_, _, errOut := hookRun(t, repo, c)
	return errOut, strings.Contains(errOut, "NOT JUDGED")
}

// One budget per HTTP response is the rule, not a breach of it.
func TestLimitReaderPerResponseIsNotRefused(t *testing.T) {
	src := `package a

import (
	"encoding/json"
	"io"
	"net/http"
)

func getter(c *http.Client) func(string, any) error {
	return func(url string, into any) error {
		resp, err := c.Get(url)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		return json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(into)
	}
}

func pages(c *http.Client, urls []string) error {
	for _, u := range urls {
		resp, err := c.Get(u)
		if err != nil {
			return err
		}
		var v any
		err = json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&v)
		resp.Body.Close()
		if err != nil {
			return err
		}
		r2 := http.MaxBytesReader(nil, resp.Body, 1<<20)
		_ = json.NewDecoder(r2).Decode(&v)
	}
	return nil
}
`
	fs, err := Scan(writePkg(t, src), Options{Rules: AllRules()})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range fs {
		t.Errorf("%s: %s", map[bool]string{true: "warned", false: "REFUSED"}[f.Warn], f)
	}
}

// ...but a shared limit value handed to a constructor in a loop is still seen.
func TestALimitValueInALoopIsStillSeen(t *testing.T) {
	if !mentionsLimit(parseArgs(t, "NewThing(DefaultLimits)")) {
		t.Error("DefaultLimits is not a limit mention")
	}
	if mentionsLimit(parseArgs(t, "NewDecoder(io.LimitReader(resp.Body, DefaultLimits.Max))")) {
		t.Error("a per-body LimitReader is a limit mention")
	}
	if !mentionsLimit(parseArgs(t, "NewDecoder(body, budget)")) {
		t.Error("budget is not a limit mention")
	}
}

// Only the findings this push brings are judged.
func TestAFindingAlreadyAtTheMergeBaseDoesNotDenyAnUnrelatedPush(t *testing.T) {
	repo := repoWith(t, map[string]string{"a/a.go": readTestdata(t, "loop/loop.go")})
	if _, err := gitIn(repo, "update-ref", "refs/remotes/origin/main", "HEAD"); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(repo, "a/doc.go", "// Package a.\npackage a\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := gitIn(repo, "add", "."); err != nil {
		t.Fatal(err)
	}
	if _, err := gitIn(repo, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "doc"); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := hookRun(t, repo, "git push origin HEAD")
	if code != 0 || out != "" {
		t.Errorf("a doc-only push is denied for old findings: %d %.300s", code, out)
	}
	if !strings.Contains(errOut, "already at the merge-base") {
		t.Errorf("the old finding is not said: %q", errOut)
	}
}

// A new finding is still denied when an old one sits beside it.
func TestANewFindingIsDeniedBesideAnOldOne(t *testing.T) {
	repo := repoWith(t, map[string]string{"a/a.go": readTestdata(t, "loop/loop.go")})
	if _, err := gitIn(repo, "update-ref", "refs/remotes/origin/main", "HEAD"); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(repo, "b/b.go", readTestdata(t, "loop/loop.go")); err != nil {
		t.Fatal(err)
	}
	if _, err := gitIn(repo, "add", "."); err != nil {
		t.Fatal(err)
	}
	if _, err := gitIn(repo, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "new"); err != nil {
		t.Fatal(err)
	}
	if _, out, _ := hookRun(t, repo, "git push origin HEAD"); !strings.Contains(out, `"deny"`) {
		t.Errorf("a new finding is not denied: %q", out)
	}
}

// The judgment has a time budget: an overrun is NOT JUDGED.
func TestAnOverrunIsNotJudged(t *testing.T) {
	files := map[string]string{}
	for i := 0; i < 40; i++ {
		files[fmt.Sprintf("p%d/f.go", i)] = fmt.Sprintf("package p%d\n", i)
	}
	repo := repoWith(t, files)
	old := hookBudget
	hookBudget = time.Nanosecond
	defer func() { hookBudget = old }()
	code, out, errOut := hookRun(t, repo, "git push origin HEAD")
	// flipped in round 18: an overrun is a refusal that says so
	if code != 0 || !strings.Contains(out, `"deny"`) || !strings.Contains(out, "time budget") {
		t.Errorf("an overrun is not said: exit %d %q %q", code, out, errOut)
	}
}

// The payload and the git answers are bounded.
func TestThePayloadAndTheGitAnswersAreBounded(t *testing.T) {
	var o, e strings.Builder
	big := `{"tool_name":"Bash","tool_input":{"command":"` + strings.Repeat("x", maxPayload+10) + `"}}`
	if code := callHook(&o, &e, strings.NewReader(big)); code != 0 || o.String() != "" || !strings.Contains(e.String(), "NOT JUDGED") {
		t.Errorf("a huge payload: %d %q %q", code, o.String(), e.String())
	}
	w := &capWriter{max: 4}
	if _, err := w.Write([]byte("abcd")); err != nil {
		t.Errorf("a write at the bound fails: %v", err)
	}
	if _, err := w.Write([]byte("e")); err == nil {
		t.Error("a write over the bound succeeds")
	}
}

// parseArgs returns the arguments of the call expression src.
func parseArgs(t *testing.T, src string) []ast.Expr {
	t.Helper()
	e, err := parser.ParseExpr(src)
	if err != nil {
		t.Fatal(err)
	}
	return e.(*ast.CallExpr).Args
}
