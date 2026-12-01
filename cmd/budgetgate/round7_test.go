package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Review round 6 repros. Each test FAILS when the defect it names is present.

const r6charge = `package a

type B struct{ used int }

func (b *B) Charge(n int) error { b.used += n; return nil }

func Read(b *B, n int) []byte {
	buf := make([]byte, n)
	_ = b.Charge(n)
	return buf
}
`

func r6commit(t *testing.T, repo, msg string) {
	t.Helper()
	if _, err := gitIn(repo, "add", "-A"); err != nil {
		t.Fatal(err)
	}
	if _, err := gitIn(repo, "-c", "user.name=t", "-c", "user.email=t@t", "-c", "maintenance.auto=false", "-c", "gc.auto=0", "commit", "-q", "-m", msg); err != nil {
		t.Fatal(err)
	}
}

// An OLD charge-after finding whose message embeds the charge's line number
// becomes "new" when an unrelated line is inserted above it.
func TestR6MovedOldFindingDenies(t *testing.T) {
	repo := repoWith(t, map[string]string{"a/a.go": r6charge})
	if fs, _ := ScanRev(repo, "HEAD", "a", Options{Rules: AllRules()}); len(fs) == 0 {
		t.Fatal("control: no finding at base")
	}
	if _, err := gitIn(repo, "update-ref", "refs/remotes/origin/main", "HEAD"); err != nil {
		t.Fatal(err)
	}
	moved := strings.Replace(r6charge, "type B", "// B counts.\ntype B", 1)
	if err := writeFile(repo, "a/a.go", moved); err != nil {
		t.Fatal(err)
	}
	r6commit(t, repo, "comment only")
	if _, out, errOut := hookRun(t, repo, "git push origin HEAD"); strings.Contains(out, `"deny"`) {
		t.Errorf("a comment-only push is denied for an old finding: %.400s / %.200s", out, errOut)
	}
}

// When the merge-base scan FAILS (not: the package is absent), every finding is
// treated as new: uncertainty denies.
func TestR6BaseScanErrorDenies(t *testing.T) {
	repo := repoWith(t, map[string]string{"a/a.go": readTestdata(t, "loop/loop.go"), "a/broken.go": "package a\nfunc {\n"})
	if _, err := gitIn(repo, "update-ref", "refs/remotes/origin/main", "HEAD"); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(repo, "a/broken.go", "package a\n"); err != nil {
		t.Fatal(err)
	}
	r6commit(t, repo, "fix the syntax error only")
	// flipped in round 18: an unreadable merge-base is a refusal (uncertainty denies)
	if _, out, _ := hookRun(t, repo, "git push origin HEAD"); !strings.Contains(out, `"deny"`) || !strings.Contains(out, "NOT JUDGED, so refused") {
		t.Errorf("unreadable merge-base not refused: %.300s", out)
	}
}

// A stale origin/HEAD (pointing at an old origin/master) wins over origin/main.
func TestR6StaleOriginHEADDenies(t *testing.T) {
	repo := repoWith(t, map[string]string{"a/a.go": readTestdata(t, "loop/loop.go")})
	// origin/master = the README-only base (HEAD~1); origin/main = HEAD (has the debt)
	if _, err := gitIn(repo, "update-ref", "refs/remotes/origin/master", "HEAD~1"); err != nil {
		t.Fatal(err)
	}
	if _, err := gitIn(repo, "update-ref", "refs/remotes/origin/main", "HEAD"); err != nil {
		t.Fatal(err)
	}
	if _, err := gitIn(repo, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/master"); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(repo, "a/doc.go", "// Package a.\npackage a\n"); err != nil {
		t.Fatal(err)
	}
	r6commit(t, repo, "doc")
	if _, out, _ := hookRun(t, repo, "git push origin HEAD"); strings.Contains(out, `"deny"`) {
		t.Errorf("stale origin/HEAD -> old debt on origin/main denied: %.300s", out)
	}
}

// A negated no-op flag pushes for real, yet the hook neither judges nor notes it.
func TestR6NegatedNoopIsSilent(t *testing.T) {
	repo := r6repo(t)
	for _, c := range []string{
		"git push -n --no-dry-run origin review-td",
		"git push --dry-run --no-dry-run origin review-td",
		"git push -d --no-delete origin review-td",
	} {
		_, out, errOut := hookRun(t, repo, c)
		if !strings.Contains(out, `"deny"`) && !strings.Contains(errOut, "NOT JUDGED") {
			t.Errorf("%q pushes for real but passes silently", c)
		}
	}
}

// Bundled short flags: -fn is a dry run, -nf too; and ./ is this repository.
func TestR6NoopShapesStillDenied(t *testing.T) {
	repo := r6repo(t)
	for _, c := range []string{
		"git push -fn origin review-td",
		"git push ./ review-td:refs/heads/copy",
	} {
		if _, out, _ := hookRun(t, repo, c); strings.Contains(out, `"deny"`) {
			t.Errorf("%q sends nothing remote but is denied", c)
		}
	}
}

// --branches (git >= 2.46, alias of --all for branches) pushes every branch,
// but only HEAD is judged, silently. Here HEAD is clean, review-td is not.
func TestR6BranchesFlagJudgesOnlyHEAD(t *testing.T) {
	repo := r6repo(t)
	if _, err := gitIn(repo, "checkout", "-q", "-b", "clean", "HEAD~1"); err != nil {
		t.Fatal(err)
	}
	_, out, errOut := hookRun(t, repo, "git push --branches origin")
	if !strings.Contains(out, `"deny"`) && !strings.Contains(errOut, "NOT JUDGED") {
		t.Errorf("--branches pushes review-td's debt silently: %q %q", out, errOut)
	}
	// control: --all is NOT JUDGED
	if _, _, e := hookRun(t, repo, "git push --all origin"); !strings.Contains(e, "NOT JUDGED") {
		t.Errorf("control --all: %q", e)
	}
}

// Round 7: the options the reader does not decode are NOT JUDGED.
func TestR7UnknownOptionsAreNotJudged(t *testing.T) {
	repo := r6repo(t)
	for _, c := range []string{
		"git push --no-verify origin review-td",
		"git push -fx origin review-td",
		"git push --recurse-submodules=on-demand origin review-td",
		"git push --signed origin review-td",
		"git push ../other review-td",
	} {
		code, out, errOut := hookRun(t, repo, c)
		if code != 0 || out != "" || !strings.Contains(errOut, "NOT JUDGED") {
			t.Errorf("%q: want NOT JUDGED: %d %q %q", c, code, out, errOut)
		}
	}
	// the understood ones are still judged
	for _, c := range []string{"git push -u origin review-td", "git push -fq origin review-td", "git push --force-with-lease=x origin review-td", "git push --set-upstream origin review-td"} {
		if _, out, _ := hookRun(t, repo, c); !strings.Contains(out, `"deny"`) {
			t.Errorf("%q is not judged: %q", c, out)
		}
	}
}

// A package that is new against the base has only new findings.
func TestR7ANewPackageIsJudgedNew(t *testing.T) {
	repo := repoWith(t, map[string]string{"x/x.go": "package x\n"})
	if _, err := gitIn(repo, "update-ref", "refs/remotes/origin/main", "HEAD"); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(repo, "b/b.go", readTestdata(t, "loop/loop.go")); err != nil {
		t.Fatal(err)
	}
	r6commit(t, repo, "new package")
	if _, out, _ := hookRun(t, repo, "git push origin HEAD"); !strings.Contains(out, `"deny"`) {
		t.Errorf("a new package with a finding is not denied: %q", out)
	}
}

// A git that outlives the budget is killed and the push is NOT JUDGED.
func TestR7ASlowGitIsKilledAndNotJudged(t *testing.T) {
	repo := r6repo(t)
	bin := t.TempDir()
	if err := writeFile(bin, "git", "#!/bin/sh\nexec sleep 30\n"); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(bin, "git"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	old := hookBudget
	hookBudget = 300 * time.Millisecond
	defer func() { hookBudget = old }()
	start := time.Now()
	code, out, errOut := hookRun(t, repo, "git push origin review-td")
	// flipped in round 18: a refusal, not a notice
	if code != 0 || !strings.Contains(out, `"deny"`) || !strings.Contains(out, "NOT JUDGED") || !strings.Contains(out, "time budget") {
		t.Errorf("a slow git is not said: %d %q %q", code, out, errOut)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("the child outlived the budget: %v", d)
	}
}
