package main

import (
	"strings"
	"testing"
)

// Review 12 (491k) repros. Each expects a deny: a NEW untested budget enters.

var r12pad = strings.Repeat("// notes that travel with the file, unchanged by the move\n", 30)

// A: the declaring file is genuinely renamed a -> c, and the same push writes
// a FRESH Budget back into a. a keeps its finding (old by key), c's is dropped
// by the split: one untested budget at base, two at rev.
func TestZZ12_RenamePlusFreshRedeclareInSource(t *testing.T) {
	repo := repoWith(t, map[string]string{
		"a/a.go":    "package a\n\n" + r11budget + r12pad,
		"a/keep.go": "package a\n\nfunc Keep() {}\n",
	})
	r7git(t, repo, "update-ref", "refs/remotes/origin/main", "HEAD")
	r7git(t, repo, "rm", "-q", "a/a.go")
	if err := writeFile(repo, "c/a.go", "package c\n\n"+r11budget+r12pad); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(repo, "a/again.go", "package a\n\n"+r11budget); err != nil {
		t.Fatal(err)
	}
	r6commit(t, repo, "move Budget to c, write a new Budget in a")
	if _, out, e := hookRun(t, repo, "gitpush origin HEAD"); !strings.Contains(out, `"deny"`) {
		t.Errorf("rename + fresh redeclare in the source doubles the untested budgets: %q\n%.700s", out, e)
	}
}

// B: the rename SOURCE is an external test file (package a_test) that happens to
// declare a type Budget; a's real Budget (a/a.go) stays put. The test file is
// renamed to c/x.go and becomes a counted budget there.
func TestZZ12_ExternalTestFileSourceProvesMove(t *testing.T) {
	repo := repoWith(t, map[string]string{
		"a/a.go":      "package a\n\n" + r11budget,
		"a/x_test.go": "package a_test\n\n" + r11budget + r12pad,
	})
	r7git(t, repo, "update-ref", "refs/remotes/origin/main", "HEAD")
	r7git(t, repo, "rm", "-q", "a/x_test.go")
	if err := writeFile(repo, "c/x.go", "package c\n\n"+r11budget+r12pad); err != nil {
		t.Fatal(err)
	}
	r6commit(t, repo, "turn a test helper into a budget of c")
	if _, out, e := hookRun(t, repo, "gitpush origin HEAD"); !strings.Contains(out, `"deny"`) {
		t.Errorf("a _test.go source proves a move of a budget it never counted: %q\n%.700s", out, e)
	}
}

// C: the rename TARGET is an external test file of c (package c_test) holding
// the old Budget; a brand-new Budget is written in c/b.go.
func TestZZ12_ExternalTestFileTargetProvesMove(t *testing.T) {
	repo := repoWith(t, map[string]string{
		"a/a.go":    "package a\n\n" + r11budget + r12pad,
		"a/keep.go": "package a\n\nfunc Keep() {}\n",
	})
	r7git(t, repo, "update-ref", "refs/remotes/origin/main", "HEAD")
	r7git(t, repo, "rm", "-q", "a/a.go")
	if err := writeFile(repo, "c/a_test.go", "package c_test\n\n"+r11budget+r12pad); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(repo, "c/b.go", "package c\n\ntype Budget struct{ n int }\n\nfunc (b *Budget) Charge(k int) error { b.n += k; return nil }\n"); err != nil {
		t.Fatal(err)
	}
	r6commit(t, repo, "park old Budget in a test file of c, write a new one")
	if _, out, e := hookRun(t, repo, "gitpush origin HEAD"); !strings.Contains(out, `"deny"`) {
		t.Errorf("a _test.go target proves a move into the package: %q\n%.700s", out, e)
	}
}

// D (control): a copy, not a rename: git -M pairs only deleted sources, so c is
// judged fresh.
func TestZZ12_CopyIsNotARename(t *testing.T) {
	repo := repoWith(t, map[string]string{
		"a/a.go":    "package a\n\n" + r11budget + r12pad,
		"a/keep.go": "package a\n\nfunc Keep() {}\n",
	})
	r7git(t, repo, "update-ref", "refs/remotes/origin/main", "HEAD")
	if err := writeFile(repo, "c/a.go", "package c\n\n"+r11budget+r12pad); err != nil {
		t.Fatal(err)
	}
	r6commit(t, repo, "copy")
	if _, out, e := hookRun(t, repo, "gitpush origin HEAD"); !strings.Contains(out, `"deny"`) {
		t.Errorf("a copy passes as a move: %q\n%.700s", out, e)
	}
}

// E (control): a genuine split with edits must NOT be denied.
func TestZZ12_GenuineSplitWithEditsAllowed(t *testing.T) {
	repo := repoWith(t, map[string]string{
		"a/a.go":    "package a\n\n" + r11budget + r12pad,
		"a/keep.go": "package a\n\nfunc Keep() {}\n",
	})
	r7git(t, repo, "update-ref", "refs/remotes/origin/main", "HEAD")
	r7git(t, repo, "rm", "-q", "a/a.go")
	if err := writeFile(repo, "c/sub/a.go", "package sub\n\n"+r11budget+r12pad+"// edited\n"); err != nil {
		t.Fatal(err)
	}
	r6commit(t, repo, "split with edits")
	if _, out, e := hookRun(t, repo, "gitpush origin HEAD"); strings.Contains(out, `"deny"`) {
		t.Errorf("a genuine split is denied: %q\n%.700s", out, e)
	}
}

// freshDeclared reads the source package at the pushed commit; every git
// failure there is an error to the caller, never "not a move".
func TestR13_FreshDeclaredGitFailuresAreErrors(t *testing.T) {
	for _, tc := range []struct {
		name  string
		words []string
	}{
		{"listing", []string{"ls-tree", "HEAD", "a/"}},
		{"blob id", []string{"rev-parse", "HEAD:a/new.go"}},
		{"read file", []string{"show", "HEAD:a/new.go"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := repoWith(t, map[string]string{
				"a/a.go":    "package a\n\n" + r11budget + r12pad,
				"a/keep.go": "package a\n\nfunc Keep() {}\n",
			})
			r7git(t, repo, "rm", "-q", "a/a.go")
			if err := writeFile(repo, "c/a.go", "package c\n\n"+r11budget+r12pad); err != nil {
				t.Fatal(err)
			}
			if err := writeFile(repo, "a/new.go", "package a\n\nfunc New() {}\n"); err != nil {
				t.Fatal(err)
			}
			r6commit(t, repo, "move a.go, add new.go")
			ren := map[string]string{"c/a.go": "a/a.go"}
			if moved, err := budgetMoved(repo, "HEAD~1", "HEAD", "a", "c", "Budget", ren); err != nil || !moved {
				t.Fatalf("control: moved=%v err=%v", moved, err)
			}
			failGit(t, realExit(t), tc.words...)
			if _, err := budgetMoved(repo, "HEAD~1", "HEAD", "a", "c", "Budget", ren); err == nil {
				t.Errorf("a failed git call (%v) is swallowed", tc.words)
			}
		})
	}
}
