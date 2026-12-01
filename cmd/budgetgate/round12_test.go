package main

import (
	"fmt"
	"io"
	"strings"
	"testing"
)

// Review 11 (491j) repros.

// The source keeps its untested budget under a NEW name (Budget -> Meter), an
// unrelated helper moves to c, and c gets a brand-new untested Budget. Nothing
// moved; a/'s finding stays "old" because findingKey ignores the names. Expected:
// deny. budgetMoved's first branch ("od no longer declares n") exempts it.
func TestZZ11_TypeRenamedInSourceLaundersNewSameName(t *testing.T) {
	pad := strings.Repeat("// shared helper notes, unchanged by the move\n", 30)
	body := readTestdata(t, "loop/loop.go")
	repo := repoWith(t, map[string]string{
		"a/a.go":    body,
		"a/util.go": "package loop\n\n" + pad,
	})
	r7git(t, repo, "update-ref", "refs/remotes/origin/main", "HEAD")
	if err := writeFile(repo, "a/a.go", strings.ReplaceAll(body, "Budget", "Meter")); err != nil {
		t.Fatal(err)
	}
	r7git(t, repo, "rm", "-q", "a/util.go")
	if err := writeFile(repo, "c/util.go", "package c\n\n"+pad); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(repo, "c/b.go", "package c\n\n"+r11budget); err != nil {
		t.Fatal(err)
	}
	r6commit(t, repo, "rename a type in a, move a helper, add Budget in c")
	if _, out, e := hookRun(t, repo, "gitpush origin HEAD"); !strings.Contains(out, `"deny"`) {
		t.Errorf("type renamed in source launders a new same-named budget: %q\n%s", out, e)
	}
}

// A git failure inside declaresType: where does it go?
func TestZZ11_GitShowFailureNote(t *testing.T) {
	repo := repoWith(t, map[string]string{
		"a/a.go":    readTestdata(t, "loop/loop.go"),
		"a/keep.go": "package loop\n\nfunc Keep() {}\n",
	})
	r7git(t, repo, "update-ref", "refs/remotes/origin/main", "HEAD")
	r7git(t, repo, "rm", "-q", "a/keep.go")
	if err := writeFile(repo, "c/keep.go", "package loop\n\nfunc Keep() {}\n"); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(repo, "c/b.go", "package loop\n\n"+r11budget); err != nil {
		t.Fatal(err)
	}
	r6commit(t, repo, "move keep, add budget")
	orig := gitIn
	defer func() { gitIn = orig }()
	gitIn = func(dir string, args ...string) (string, error) {
		if len(args) > 0 && args[0] == "show" {
			return "", fmt.Errorf("git show: SIMULATED missing object")
		}
		return orig(dir, args...)
	}
	ok, err := declaresType(repo, "HEAD", "c/b.go", "Budget")
	t.Logf("declaresType: ok=%v err=%v", ok, err)
	if err == nil || !strings.Contains(err.Error(), "SIMULATED") {
		t.Errorf("the git cause is lost: %v", err)
	}
}

// Exit status of a hook invocation error on this branch's internal/cli.
func TestZZ11_HookUsageErrorStatus(t *testing.T) {
	if c := run([]string{"--hook", "--no-such-flag"}, io.Discard, io.Discard); c == 2 {
		t.Errorf("--hook with a bad flag exits 2 (PreToolUse BLOCK)")
	}
}

// A rename target that git cannot show when the split is judged makes the split
// unreadable: NOT JUDGED with a note, never a denial and never a silent pass.
func TestZZ12_UnreadableRenameTargetNotJudgedWithANote(t *testing.T) {
	keep := "package loop\n\nfunc Keep() {}\n\nfunc Keep2() {}\n\nfunc Keep3() {}\n"
	repo := repoWith(t, map[string]string{
		"a/a.go":    readTestdata(t, "loop/loop.go"),
		"a/keep.go": keep,
	})
	r7git(t, repo, "update-ref", "refs/remotes/origin/main", "HEAD")
	r7git(t, repo, "rm", "-q", "a/keep.go")
	if err := writeFile(repo, "c/keep.go", keep+"\nfunc Keep4() {}\n"); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(repo, "c/b.go", "package loop\n\n"+r11budget); err != nil {
		t.Fatal(err)
	}
	r6commit(t, repo, "move keep, add budget")
	// the scan reads c/keep.go once; the later read, by the split judgment, fails
	reads := 0
	orig := gitIn
	defer func() { gitIn = orig }()
	gitIn = func(dir string, args ...string) (string, error) {
		if len(args) > 1 && args[0] == "show" && strings.HasSuffix(args[1], ":c/keep.go") {
			if reads++; reads >= 2 {
				return "", fmt.Errorf("git show: SIMULATED missing object")
			}
		}
		return orig(dir, args...)
	}
	t.Cleanup(func() { t.Logf("reads of c/keep.go: %d", reads) })
	_, out, e := hookRun(t, repo, "gitpush origin HEAD")
	// flipped in round 18: an unreadable split waives nothing, the push is refused.
	if !strings.Contains(out, `"deny"`) || !strings.Contains(out, "a package split could not be read") {
		t.Errorf("want a refusal naming the unreadable split: out=%q\n%.700s", out, e)
	}
}
