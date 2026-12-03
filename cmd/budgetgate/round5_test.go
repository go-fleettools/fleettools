package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Round 5: the hook denies ONLY WHEN IT IS CERTAIN. The commands below are the
// round-4 reproductions (review491d-repro/p): each used to be misread (a wrong
// tree, a deny for a push that never happened) or evaded the reader.

func hookRun(t *testing.T, cwd, cmd string) (code int, out, errOut string) {
	t.Helper()
	var o, e strings.Builder
	code = callHook(&o, &e, strings.NewReader(hookJSON(t, cwd, cmd)))
	return code, o.String(), e.String()
}

func TestTheHookDeniesOnlyWhenItIsCertain(t *testing.T) {
	repo := repoWith(t, map[string]string{"a/a.go": readTestdata(t, "loop/loop.go")})
	if _, err := gitIn(repo, "branch", "review-td"); err != nil {
		t.Fatal(err)
	}
	other := t.TempDir()
	deny := []string{
		"gitpush origin review-td",
		"git push origin review-td",
		"git push origin review-td:refs/heads/x",
		"git push origin HEAD",
		"git push",
		"git --no-pager push origin review-td",
		"~/.local/bin/gitpush origin review-td",
		"gitpush origin review-td </dev/null",
		"gitpush origin review-td 2>&1",
	}
	for _, c := range deny {
		code, out, errOut := hookRun(t, repo, c)
		if code != 0 || !strings.Contains(out, `"deny"`) {
			t.Errorf("%q: certain, but not denied: exit %d stdout %q stderr %q", c, code, out, errOut)
		}
	}
	// not judged: a notice on stderr, exit 0, an empty stdout
	notJudged := []string{
		"git -C " + repo + " push origin review-td",
		"git -C - push",
		"git --git-dir " + repo + "/.git push origin review-td",
		"git --work-tree " + repo + " push",
		"git -c alias.p=push p origin review-td",
		"GIT_DIR=" + repo + "/.git git push origin review-td",
		"GIT_WORK_TREE=" + repo + " git push origin review-td",
		"FOO=bar git push origin review-td",
		"env git push origin review-td",
		"env -S 'git push origin review-td'",
		"cd " + repo + " && git push origin review-td",
		"(cd " + repo + " && git status); git push origin review-td",
		"pushd " + repo + " && git push origin review-td",
		"bash -c 'git push origin review-td'",
		"bash -o pipefail -c 'git push origin review-td'",
		"sh -xc 'git push origin review-td'",
		"bash -lc \"cd " + repo + " && gitpush origin review-td\"",
		"bash <<< 'git push origin review-td'",
		"eval 'git push origin review-td'",
		"\"git\" push origin review-td",
		"git 'push' origin review-td",
		"git \\\npush origin review-td",
		"git\tpush\torigin\treview-td",
		"git $'push' origin review-td",
		"git `echo push` origin review-td",
		"git ${IFS}push origin review-td",
		"git${IFS}push origin review-td",
		"$(which git) push origin review-td",
		"$g push origin review-td",
		"echo review-td | xargs git push origin",
		"git push origin review-td; git push origin review-td",
		"git push origin review-td && true",
		"true || git push origin review-td",
		"git push origin review-td | cat",
		"{ git push origin review-td; }",
		"git push origin {a,b}",
		"git push origin $b",
		"git push --tags",
		"git push --all",
		"ssh host git push",
		"timeout 5 git push",
		"echo 'git push'",
		"git push origin review-td > out.txt",
		"git push <<EOF\nx\nEOF",
		"/usr/bin/git push origin review-td",
		"sudo git push origin review-td",
	}
	for _, c := range notJudged {
		code, out, errOut := hookRun(t, repo, c)
		if code != 0 || out != "" || !strings.Contains(errOut, "NOT JUDGED") {
			t.Errorf("%q: want a notice and nothing else: exit %d stdout %q stderr %q", c, code, out, errOut)
		}
	}
	// silent: not a push, or a push that sends nothing here
	silent := []string{"ls", "git status", "git log --oneline", "git commit -m 'x'", "echo hello", "go test ./...", "",
		"git push origin :review-td", "git push origin --delete review-td"}
	for _, c := range silent {
		code, out, errOut := hookRun(t, repo, c)
		if code != 0 || out != "" || errOut != "" {
			t.Errorf("%q: want silence: exit %d stdout %q stderr %q", c, code, out, errOut)
		}
	}
	// the cwd is the payload's: another directory is another (unjudged) tree
	if code, out, errOut := hookRun(t, other, "git push origin review-td"); code != 0 || out != "" || !strings.Contains(errOut, "NOT JUDGED") {
		t.Errorf("elsewhere: exit %d stdout %q stderr %q", code, out, errOut)
	}
	if code, out, errOut := hookRun(t, "", "git push origin review-td"); code != 0 || out != "" || !strings.Contains(errOut, "NOT JUDGED") {
		t.Errorf("no cwd: exit %d stdout %q stderr %q", code, out, errOut)
	}
	// the waiver is the one env prefix there is
	if code, out, errOut := hookRun(t, repo, "BUDGETGATE_SKIP=ship-it gitpush origin review-td"); code != 0 || out != "" || !strings.Contains(errOut, "WAIVED") {
		t.Errorf("waiver: exit %d stdout %q stderr %q", code, out, errOut)
	}
	// a reason under three characters waives nothing: the push is judged and refused
	for _, r := range []string{"0", "x", "ok", "1"} {
		if code, out, _ := hookRun(t, repo, "BUDGETGATE_SKIP="+r+" gitpush origin review-td"); code != 0 || !strings.Contains(out, "deny") {
			t.Errorf("a waiver of %q is not one: exit %d stdout %q", r, code, out)
		}
	}
}

// Pathological lines are not slow: nothing is parsed beyond a word scan.
func TestTheHookIsLinearOnHugeLines(t *testing.T) {
	repo := repoWith(t, map[string]string{"a/a.go": "package a\n"})
	for _, c := range []string{
		strings.Repeat("git push; ", 20000),
		strings.Repeat("cd /tmp; ", 20000) + "git push",
		"git push origin " + strings.Repeat("a", 1<<20),
	} {
		if code, out, _ := hookRun(t, repo, c); code != 0 || out != "" {
			t.Errorf("exit %d stdout %.60q", code, out)
		}
	}
}

// Each (repo, ref) is judged once per command.
func TestEachRefIsJudgedOnce(t *testing.T) {
	repo := repoWith(t, map[string]string{"a/a.go": "package a\n"})
	old := judgeFn
	defer func() { judgeFn = old }()
	var got []string
	judgeFn = func(dir, ref string, skip string) (string, string) { got = append(got, dir+"|"+ref); return "", "" }
	hookRun(t, repo, "git push origin a a b a HEAD:x b:y")
	if strings.Join(got, ",") != repo+"|a,"+repo+"|b,"+repo+"|HEAD" {
		t.Fatalf("judged %v", got)
	}
}

// HIGH: the hook read testdata/ (and vendor, _x, .x) that the command line skips.
func TestTheHookAndTheCommandLineShareOneDirectoryFilter(t *testing.T) {
	bad := readTestdata(t, "loop/loop.go")
	files := map[string]string{}
	for _, d := range []string{"testdata/x", "vendor/v", "_skip", ".hidden", "a/testdata/deep", "internal/vendor/v"} {
		files[d+"/f.go"] = bad
	}
	repo := repoWith(t, files)
	if r, n := judge(repo, ""); r != "" || n != "" {
		t.Fatalf("directories the go tool does not build were scanned: %q %q", r, n)
	}
	if code, out, errOut := hookRun(t, repo, "git push"); code != 0 || out != "" || errOut != "" {
		t.Fatalf("exit %d stdout %q stderr %q", code, out, errOut)
	}
	// the same filter, both ways
	for _, tc := range []struct {
		dir  string
		skip bool
	}{{".", false}, {"a", false}, {"a/b", false}, {"testdata", true}, {"a/testdata/x", true}, {"vendor", true},
		{"x/_y", true}, {".git", true}, {"a/.b/c", true}, {"mytestdata", false}} {
		if skippedPath(tc.dir) != tc.skip {
			t.Errorf("skippedPath(%q) = %v", tc.dir, !tc.skip)
		}
	}
	// and a real package beside them is still refused
	files["real/f.go"] = bad
	if r, _ := judge(repoWith(t, files), ""); !strings.Contains(r, "one budget per item") {
		t.Fatalf("a real package was not refused: %q", r)
	}
}

// Pushing THIS branch (the one that holds testdata with deliberate findings)
// is not denied.
//
// The fixture is built here, with its own base ref: the test must not depend on
// the remote layout of the clone it runs in (CI checks out depth 1, no origin/main).
func TestPushingThisBranchIsNotDenied(t *testing.T) {
	repo := repoWith(t, map[string]string{
		"cmd/tool/main.go":           "package main\n\nfunc main() {}\n",
		"cmd/tool/testdata/bad/b.go": "package bad\n\n" + r11budget,
	})
	if r, n := judge(repo, ""); r != "" {
		t.Fatalf("a normal branch is refused: %s %s", r, n)
	}
}

// No base ref is a refusal (fail closed), and the message names the remedy, in
// both the PreToolUse hook and the git pre-push hook.
func TestNoBaseIsRefusedWithTheRemedy(t *testing.T) {
	repo := repoWith(t, map[string]string{"a/a.go": "package a\n"})
	if _, err := gitIn(repo, "update-ref", "-d", "refs/remotes/origin/main"); err != nil {
		t.Fatal(err)
	}
	const remedy = "git fetch origin main"
	r, _ := judgeRef(repo, "HEAD", "")
	if !strings.Contains(r, "NOT JUDGED, so refused") || !strings.Contains(r, remedy) {
		t.Errorf("hook: %q", r)
	}
	head := ppRev(t, repo, "HEAD")
	code, out := ppRun(repo, ppLine("refs/heads/x", head, "refs/heads/x", ppZero), false, "")
	if code != 1 || !strings.Contains(out, remedy) {
		t.Errorf("pre-push: %d %q", code, out)
	}
}

// Round 4 #2: the identifier words of a bound.
func TestBoundNameMatchesWholeWords(t *testing.T) {
	for name, want := range map[string]bool{
		"max": true, "maxDepth": true, "MaxBytes": true, "max_bytes": true, "limit": true, "HTTPLimit": true,
		"left": true, "remaining": true, "fuel": true, "budget": true,
		"bufCap": false, "cap": true, "capacity": false, "decap": false, "leftover": false, "allowlist": false,
		"overlap": false, "recap": false, "scapegoat": false, "x": false, "": false,
	} {
		got := boundName.MatchString(name)
		if got != want {
			t.Errorf("%q: %v, want %v", name, got, want)
		}
	}
}

// Round 4 #3 and #4: a Reader with bufCap is not a budget; a method that
// delegates to a field's method of the same name is not recursion.
func TestRound4FalsePositivesOfTheScanner(t *testing.T) {
	for _, d := range []string{"evid", "dlg"} {
		if fs := scan(t, d, RulePerItem, RuleChargeAfter); len(fs) != 0 {
			t.Errorf("%s: %v", d, fs)
		}
	}
	// a real self call on the receiver is still recursion, so it is still refused
	refused := 0
	for _, f := range scan(t, "recself", RulePerItem) {
		if !f.Warn {
			refused++
		}
	}
	if refused == 0 {
		t.Error("a method that calls itself on its receiver and makes a budget was not refused")
	}
}

// Round 5 mutsweep survivors: each guard of the reader is held on both sides.
func TestTheReaderGuardsAreEachHeld(t *testing.T) {
	// a variable in a refspec, read by pushRefs itself
	if refs, why := pushRefs([]string{"origin", "$b"}); refs != nil || why == "" {
		t.Errorf("a variable in a refspec: %v %q", refs, why)
	}
	// the absolute ~/.local/bin path of this user
	h, err := os.UserHomeDir()
	if err != nil || h == "" {
		t.Skip("no home directory")
	}
	if _, ok, _ := readPush(filepath.Join(h, ".local", "bin", "gitpush")+" origin b", "/w"); !ok {
		t.Error("the ~/.local/bin gitpush by its absolute path is not read")
	}
	if _, ok, _ := readPush(filepath.Join(h, ".local", "bin", "evil")+" push", "/w"); ok {
		t.Error("another program in ~/.local/bin was read as git")
	}
	if _, ok, _ := readPush("git push", ""); ok {
		t.Error("a push with no cwd is certain")
	}
	for _, c := range []string{"", " ", "BUDGETGATE_SKIP=1", "git", "git\npush", "git push\n", "gitpush\r"} {
		if _, ok, _ := readPush(c, "/w"); ok {
			t.Errorf("%q is certain", c)
		}
	}
	// a long command is cut in its notice
	long := "git push origin " + strings.Repeat("a", 500) + "$x"
	_, _, errOut := hookRun(t, "/w", long)
	if !strings.Contains(errOut, "...") || len(errOut) > 400 {
		t.Errorf("the notice echoes the whole command: %d bytes", len(errOut))
	}
	if short("abc") != "abc" || short(strings.Repeat("é", 121)) != strings.Repeat("é", 120)+"..." || short(strings.Repeat("é", 120)) != strings.Repeat("é", 120) {
		t.Error("short cuts at the wrong place")
	}
}

// The guards that a crash would otherwise "hold" are asserted by value.
func TestTheGuardsAnswerWithoutCrashing(t *testing.T) {
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Errorf("a waiver with no command panics: %v", r)
			}
		}()
		if _, ok, _ := readPush("BUDGETGATE_SKIP=1", "/w"); ok {
			t.Error("a waiver alone is a push")
		}
		if _, ok, _ := readPush("BUDGETGATE_SKIP=1 BUDGETGATE_SKIP=1", "/w"); ok {
			t.Error("two waivers alone are a push")
		}
	}()
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Errorf("a missing root panics: %v", r)
			}
		}()
		if _, err := packageDirs(filepath.Join(t.TempDir(), "absent")); err == nil {
			t.Error("a missing root is not an error")
		}
	}()
	// a program word with shell syntax is never the program
	for _, c := range []string{"g;it push", "git;push", "$(git) push", "`git` push", "gi't' push"} {
		if _, ok, _ := readPush(c, "/w"); ok {
			t.Errorf("%q is certain", c)
		}
	}
}
