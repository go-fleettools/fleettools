package main

import (
	"bytes"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/go-fleettools/fleettools/internal/cli"
)

const ppZero = "0000000000000000000000000000000000000000"

var ppBad = map[string]string{"a/a.go": "package a\n\n" + r11budget}

func ppRev(t *testing.T, repo, spec string) string {
	t.Helper()
	s, err := gitIn(repo, "rev-parse", spec)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(s)
}

func ppLine(local, localOID, remote, remoteOID string) string {
	return local + " " + localOID + " " + remote + " " + remoteOID + "\n"
}

func ppRun(repo, stdin string, skipSet bool, skip string) (int, string) {
	var e bytes.Buffer
	code := prePush(&e, strings.NewReader(stdin), repo, skipSet, skip)
	return code, e.String()
}

func TestPrePushOIDTables(t *testing.T) {
	h40 := strings.Repeat("a", 40)
	h64 := strings.Repeat("f", 64)
	for _, c := range []struct {
		s         string
		zero, oid bool
	}{
		{ppZero, true, true},
		{strings.Repeat("0", 64), true, true},
		{strings.Repeat("0", 39), false, false},
		{strings.Repeat("0", 41), false, false},
		{strings.Repeat("0", 63), false, false},
		{strings.Repeat("0", 65), false, false},
		{h40, false, true},
		{h64, false, true},
		{strings.Repeat("a", 41), false, false},
		{strings.Repeat("A", 40), false, false},
		{strings.Repeat("g", 40), false, false},
		{"", false, false},
		{strings.Repeat("0", 39) + "1", false, true},
	} {
		if got := isZeroOID(c.s); got != c.zero {
			t.Errorf("isZeroOID(%q)=%v", c.s, got)
		}
		if got := isOID(c.s); got != c.oid {
			t.Errorf("isOID(%q)=%v", c.s, got)
		}
	}
}

func TestPrePushParse(t *testing.T) {
	h := strings.Repeat("a", 40)
	us, err := parsePrePush(strings.NewReader(ppLine("refs/heads/x", h, "refs/heads/y", ppZero) + "\n"))
	if err != nil || len(us) != 1 || us[0] != (refUpdate{"refs/heads/x", h, "refs/heads/y", ppZero}) {
		t.Fatalf("%v %v", us, err)
	}
	if us, err = parsePrePush(strings.NewReader("")); err != nil || len(us) != 0 {
		t.Fatalf("empty: %v %v", us, err)
	}
	for _, bad := range []string{"refs/heads/x " + h + " refs/heads/y\n", "a b c d\n", "a " + h + " c " + h + " e\n", "a " + h + " c zz\n"} {
		if _, err := parsePrePush(strings.NewReader(bad)); err == nil || !strings.Contains(err.Error(), "unreadable pre-push line") {
			t.Errorf("%q: %v", bad, err)
		}
	}
	line := ppLine("r", h, "r", h)
	if _, err := parsePrePush(strings.NewReader(strings.Repeat(line, maxPrePushLines))); err != nil {
		t.Errorf("exactly the maximum: %v", err)
	}
	if _, err := parsePrePush(strings.NewReader(strings.Repeat(line, maxPrePushLines+1))); err == nil || !strings.Contains(err.Error(), "more than") {
		t.Errorf("over the maximum: %v", err)
	}
	if _, err := parsePrePush(strings.NewReader(strings.Repeat(" ", maxPayload+1))); err == nil || !strings.Contains(err.Error(), "bytes") {
		t.Errorf("over maxPayload: %v", err)
	}
	if _, err := parsePrePush(strings.NewReader(strings.Repeat(" ", maxPayload))); err != nil {
		t.Errorf("exactly maxPayload: %v", err)
	}
}

func TestPrePushRefusesAFinding(t *testing.T) {
	repo := repoWith(t, ppBad)
	head := ppRev(t, repo, "HEAD")
	code, out := ppRun(repo, ppLine("refs/heads/main", head, "refs/heads/main", ppZero), false, "")
	if code != 1 {
		t.Fatalf("exit %d: %s", code, out)
	}
	for _, w := range []string{"this push is refused", "push of refs/heads/main -> refs/heads/main:", "BUDGETGATE_SKIP="} {
		if !strings.Contains(out, w) {
			t.Errorf("missing %q in %s", w, out)
		}
	}
}

func TestPrePushAllowsCleanDeletionAndEmpty(t *testing.T) {
	clean := repoWith(t, map[string]string{"a/a.go": "package a\n\nfunc F() {}\n"})
	head := ppRev(t, clean, "HEAD")
	if code, out := ppRun(clean, ppLine("refs/heads/main", head, "refs/heads/main", ppZero), false, ""); code != 0 {
		t.Errorf("clean: %d %s", code, out)
	}
	bad := repoWith(t, ppBad)
	hb := ppRev(t, bad, "HEAD")
	if code, out := ppRun(bad, ppLine("(delete)", ppZero, "refs/heads/main", hb), false, ""); code != 0 || strings.Contains(out, "refused") {
		t.Errorf("deletion: %d %s", code, out)
	}
	if code, out := ppRun(bad, "", false, ""); code != 0 {
		t.Errorf("no refs: %d %s", code, out)
	}
}

func TestPrePushRemoteTipIsABase(t *testing.T) {
	repo := repoWith(t, ppBad)
	first := ppRev(t, repo, "HEAD")
	if err := writeFile(repo, "b/b.go", "package b\n\nfunc G() {}\n"); err != nil {
		t.Fatal(err)
	}
	r6commit(t, repo, "second")
	second := ppRev(t, repo, "HEAD")
	push := func(remote string) (int, string) {
		return ppRun(repo, ppLine("refs/heads/work", second, "refs/heads/work", remote), false, "")
	}
	if code, out := push(ppZero); code != 1 {
		t.Fatalf("new branch must be judged: %d %s", code, out)
	}
	if code, out := push(first); code != 0 {
		t.Errorf("the remote already holds the finding: %d %s", code, out)
	}
	if code, _ := push(strings.Repeat("1", 40)); code != 1 {
		t.Errorf("an unknown remote oid is ignored: %d", code)
	}
	base := ppRev(t, repo, "origin/main")
	if code, _ := push(base); code != 1 {
		t.Errorf("a remote tip equal to the base brings the finding: %d", code)
	}
}

func TestPrePushUpstreamBase(t *testing.T) {
	repo := repoWith(t, ppBad)
	r7git(t, repo, "update-ref", "refs/remotes/up/feat", "HEAD")
	r7git(t, repo, "branch", "feat")
	r7git(t, repo, "config", "remote.up.url", "https://example.invalid/up.git")
	r7git(t, repo, "config", "remote.up.fetch", "+refs/heads/*:refs/remotes/up/*")
	r7git(t, repo, "config", "branch.feat.remote", "up")
	r7git(t, repo, "config", "branch.feat.merge", "refs/heads/feat")
	if err := writeFile(repo, "b/b.go", "package b\n\nfunc G() {}\n"); err != nil {
		t.Fatal(err)
	}
	r6commit(t, repo, "second")
	r7git(t, repo, "branch", "-f", "feat", "HEAD")
	head := ppRev(t, repo, "HEAD")
	if code, out := ppRun(repo, ppLine("refs/heads/feat", head, "refs/heads/feat", ppZero), false, ""); code != 0 {
		t.Errorf("the upstream holds the finding: %d %s", code, out)
	}
	if code, _ := ppRun(repo, ppLine("refs/tags/v1", head, "refs/tags/v1", ppZero), false, ""); code != 1 {
		t.Errorf("a tag has no upstream base: %d", code)
	}
}

func TestPrePushDedupe(t *testing.T) {
	repo := repoWith(t, ppBad)
	head := ppRev(t, repo, "HEAD")
	l := ppLine("refs/tags/a", head, "refs/tags/a", ppZero) + ppLine("refs/tags/b", head, "refs/tags/b", ppZero)
	_, out := ppRun(repo, l, false, "")
	if n := strings.Count(out, "push of "); n != 1 {
		t.Errorf("same object, same bases: %d judgments\n%s", n, out)
	}
	l = ppLine("refs/heads/x", head, "refs/heads/x", ppZero) + ppLine("refs/tags/b", head, "refs/tags/b", ppZero)
	_, out = ppRun(repo, l, false, "")
	if n := strings.Count(out, "push of "); n != 2 {
		t.Errorf("a branch and a tag differ in upstream: %d judgments\n%s", n, out)
	}
}

func TestPrePushNotACommit(t *testing.T) {
	repo := repoWith(t, ppBad)
	tree := ppRev(t, repo, "HEAD^{tree}")
	code, out := ppRun(repo, ppLine("refs/tags/t", tree, "refs/tags/t", ppZero), false, "")
	if code != 0 || !strings.Contains(out, "is not a commit") {
		t.Errorf("%d %s", code, out)
	}
}

func TestPrePushSkip(t *testing.T) {
	repo := repoWith(t, ppBad)
	head := ppRev(t, repo, "HEAD")
	in := ppLine("refs/heads/main", head, "refs/heads/main", ppZero)
	code, out := ppRun(repo, in, true, "ship it, hotfix")
	if code != 0 || !strings.Contains(out, `WAIVED by BUDGETGATE_SKIP="ship it, hotfix"`) {
		t.Errorf("valid reason: %d %s", code, out)
	}
	for _, v := range []string{"1", "", "   "} {
		code, out := ppRun(repo, in, true, v)
		if code != 1 || !strings.Contains(out, "needs a reason") {
			t.Errorf("%q: %d %s", v, code, out)
		}
	}
	// a bad line: refused, waived and stamped with a reason
	code, out = ppRun(repo, "garbage\n", false, "")
	if code != 1 || !strings.Contains(out, "unreadable pre-push line") {
		t.Errorf("bad line: %d %s", code, out)
	}
	code, out = ppRun(repo, "garbage\n", true, "because")
	if code != 0 || !strings.Contains(out, "WAIVED") {
		t.Errorf("bad line waived: %d %s", code, out)
	}
}

func TestPrePushNotARepository(t *testing.T) {
	dir := t.TempDir()
	head := strings.Repeat("a", 40)
	code, out := ppRun(dir, ppLine("refs/heads/x", head, "refs/heads/x", ppZero), false, "")
	if code != 1 {
		t.Errorf("updates outside a repository: %d %s", code, out)
	}
	if code, out := ppRun(dir, "", false, ""); code != 0 {
		t.Errorf("no updates: %d %s", code, out)
	}
}

func TestPrePushJudgeFailureAndBudget(t *testing.T) {
	repo := repoWith(t, ppBad)
	head := ppRev(t, repo, "HEAD")
	in := ppLine("refs/heads/main", head, "refs/heads/main", ppZero)
	old := judgeRevFn
	judgeRevFn = func(string, string, string, string, ...string) (string, string) { panic("boom") }
	code, out := ppRun(repo, in, false, "")
	judgeRevFn = old
	if code != 1 || !strings.Contains(out, "the judge failed") {
		t.Errorf("panic: %d %s", code, out)
	}
	oldB := prePushBudget
	prePushBudget = time.Nanosecond
	code, out = ppRun(repo, in, false, "")
	prePushBudget = oldB
	if code != 1 || !strings.Contains(out, "time budget") {
		t.Errorf("budget: %d %s", code, out)
	}
	if !judgeUntil.IsZero() {
		t.Error("judgeUntil was not reset")
	}
}

func TestPrePushCobra(t *testing.T) {
	repo := repoWith(t, ppBad)
	head := ppRev(t, repo, "HEAD")
	wd, _ := os.Getwd()
	if err := os.Chdir(repo); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(wd)
	t.Setenv(skipEnv, "")
	os.Unsetenv(skipEnv)
	drive := func(stdin string, args ...string) (int, string) {
		var o, e bytes.Buffer
		c := RootCmd()
		c.SetIn(strings.NewReader(stdin))
		return cli.Drive(c, args, &o, &e), e.String()
	}
	if code, e := drive("", "pre-push", "origin"); code != 1 || !strings.Contains(e, "usage: budgetgate pre-push") {
		t.Errorf("one arg: %d %s", code, e)
	}
	if code, e := drive("", "pre-push", "--bogus", "o", "u"); code != 1 || !strings.Contains(e, "budgetgate pre-push") {
		t.Errorf("bad flag: %d %s", code, e)
	}
	if code, e := drive(ppLine("(d)", ppZero, "refs/heads/m", head), "pre-push", "o", "u"); code != 0 {
		t.Errorf("deletion: %d %s", code, e)
	}
	in := ppLine("refs/heads/main", head, "refs/heads/main", ppZero)
	if code, e := drive(in, "pre-push", "o", "u"); code != 1 {
		t.Errorf("refusal: %d %s", code, e)
	}
	t.Setenv(skipEnv, "a reason")
	if code, e := drive(in, "pre-push", "o", "u"); code != 0 || !strings.Contains(e, "WAIVED") {
		t.Errorf("waived: %d %s", code, e)
	}
}
