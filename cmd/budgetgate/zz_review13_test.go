package main

import (
	"strings"
	"testing"
)

// Review 13 (491l) repros. Each expects a deny unless named Control.

var r13pad = strings.Repeat("// notes that travel with the file, unchanged by the move\n", 30)

const r13other = "type IOBudget struct{ used int }\n\nfunc (b *IOBudget) Charge(n int) error { b.used += n; return nil }\n"

// A: rename a -> c, and a fresh budget of ANOTHER name written in a. a's finding
// keeps its key (dir|rule|func, no name) so it is old; freshDeclared looks for
// "Budget" only, so c's finding is dropped as a split. 1 untested budget -> 2.
func TestZZ13_FreshBudgetOfAnotherNameInSource(t *testing.T) {
	repo := repoWith(t, map[string]string{
		"a/a.go":    "package a\n\n" + r11budget + r12pad,
		"a/keep.go": "package a\n\nfunc Keep() {}\n",
	})
	r7git(t, repo, "update-ref", "refs/remotes/origin/main", "HEAD")
	r7git(t, repo, "rm", "-q", "a/a.go")
	if err := writeFile(repo, "c/a.go", "package c\n\n"+r11budget+r12pad); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(repo, "a/again.go", "package a\n\n"+r13other); err != nil {
		t.Fatal(err)
	}
	r6commit(t, repo, "move Budget to c, write IOBudget in a")
	if _, out, e := hookRun(t, repo, "gitpush origin HEAD"); !strings.Contains(out, `"deny"`) {
		t.Errorf("rename + fresh budget of another name in the source: %q\n%.700s", out, e)
	}
}

// B: round 12 A split over two pushes. Push 1 (to the branch's upstream) adds a
// fresh Budget file in a: allowed, a's key is old. Push 2 renames a/a.go -> c.
// Against the upstream base the fresh file is "untouched", and dropSplit takes
// the UNION over bases, so c is dropped. Against origin/main: 1 -> 2.
func TestZZ13_UpstreamBaseLaundersFreshRedeclare(t *testing.T) {
	repo := repoWith(t, map[string]string{
		"a/a.go":    "package a\n\n" + r11budget + r12pad,
		"a/keep.go": "package a\n\nfunc Keep() {}\n",
	})
	r7git(t, repo, "update-ref", "refs/remotes/origin/main", "HEAD")
	r7git(t, repo, "remote", "add", "origin", "/nonexistent")
	if err := writeFile(repo, "a/again.go", "package a\n\n"+r11budget); err != nil {
		t.Fatal(err)
	}
	r6commit(t, repo, "push 1: a second Budget file in a")
	if _, out, e := hookRun(t, repo, "gitpush origin HEAD"); strings.Contains(out, `"deny"`) {
		t.Fatalf("push 1 premise: expected allowed, got %q\n%.500s", out, e)
	}
	r7git(t, repo, "update-ref", "refs/remotes/origin/feature", "HEAD")
	r7git(t, repo, "branch", "-u", "origin/feature")
	r7git(t, repo, "rm", "-q", "a/a.go")
	if err := writeFile(repo, "c/a.go", "package c\n\n"+r11budget+r12pad); err != nil {
		t.Fatal(err)
	}
	r6commit(t, repo, "push 2: move a/a.go to c")
	if _, out, e := hookRun(t, repo, "gitpush origin HEAD"); !strings.Contains(out, `"deny"`) {
		t.Errorf("an upstream base launders the fresh redeclare: %q\n%.700s", out, e)
	}
}

// C: the deviation's own cost. A twin merged earlier (a's key was old, so it
// passed) stays untouched; the move of the other half is exempt, and a keeps a
// live budget beside c's.
func TestZZ13_MergedTwinThenMove(t *testing.T) {
	repo := repoWith(t, map[string]string{
		"a/a.go":    "package a\n\n" + r11budget + r12pad,
		"a/keep.go": "package a\n\nfunc Keep() {}\n",
	})
	r7git(t, repo, "update-ref", "refs/remotes/origin/main", "HEAD")
	if err := writeFile(repo, "a/again.go", "package a\n\n"+r11budget); err != nil {
		t.Fatal(err)
	}
	r6commit(t, repo, "PR 1: a second Budget file in a")
	if _, out, e := hookRun(t, repo, "gitpush origin HEAD"); strings.Contains(out, `"deny"`) {
		t.Fatalf("PR 1 premise: expected allowed, got %q\n%.500s", out, e)
	}
	r7git(t, repo, "update-ref", "refs/remotes/origin/main", "HEAD") // PR 1 merged
	r7git(t, repo, "rm", "-q", "a/a.go")
	if err := writeFile(repo, "c/a.go", "package c\n\n"+r11budget+r12pad); err != nil {
		t.Fatal(err)
	}
	r6commit(t, repo, "PR 2: move a/a.go to c")
	if _, out, e := hookRun(t, repo, "gitpush origin HEAD"); !strings.Contains(out, `"deny"`) {
		t.Errorf("an untouched twin left in a exempts the move: 2 live budgets: %q\n%.700s", out, e)
	}
}

// D (control): a file renamed INTO a that declares Budget is new at its path:
// freshDeclared sees it, the move is not exempt, c is denied.
func TestZZ13_ControlRenameIntoSourceDenies(t *testing.T) {
	repo := repoWith(t, map[string]string{
		"a/a.go":    "package a\n\n" + r11budget + r12pad,
		"a/keep.go": "package a\n\nfunc Keep() {}\n",
		"x/y.go":    "package x\n\n" + r11budget + strings.Repeat("// y\n", 40),
	})
	r7git(t, repo, "update-ref", "refs/remotes/origin/main", "HEAD")
	r7git(t, repo, "rm", "-q", "a/a.go", "x/y.go")
	if err := writeFile(repo, "c/a.go", "package c\n\n"+r11budget+r12pad); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(repo, "a/y.go", "package a\n\n"+r11budget+strings.Repeat("// y\n", 40)); err != nil {
		t.Fatal(err)
	}
	r6commit(t, repo, "move a's Budget to c, x's into a")
	if _, out, e := hookRun(t, repo, "gitpush origin HEAD"); !strings.Contains(out, `"deny"`) {
		t.Errorf("control: rename into a should not prove the move: %q\n%.700s", out, e)
	}
}
