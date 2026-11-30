package main

import (
	"strings"
	"testing"
)

// Round 11: a split exempts only the budget names whose declaring file moved.

const rv10meter = "\ntype Meter struct{ used int }\n\nfunc (m *Meter) Charge(n int) error { m.used += n; return nil }\n"

// A genuine split moves Budget's file to c; the same push adds a NEW counted
// budget Meter in c with no test. The finding is "declares Budget, Meter": one
// name matched, so the whole finding (Meter included) is dropped.
func TestRVi_SplitCarriesNewBudget(t *testing.T) {
	repo := repoWith(t, map[string]string{
		"a/a.go":    readTestdata(t, "loop/loop.go"),
		"a/keep.go": "package loop\n\nfunc Keep() {}\n",
	})
	r7git(t, repo, "update-ref", "refs/remotes/origin/main", "HEAD")
	r7git(t, repo, "rm", "-q", "a/a.go")
	if err := writeFile(repo, "c/a.go", readTestdata(t, "loop/loop.go")); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(repo, "c/meter.go", "package loop\n"+rv10meter); err != nil {
		t.Fatal(err)
	}
	r6commit(t, repo, "split + new budget Meter")
	if _, out, e := hookRun(t, repo, "gitpush origin HEAD"); !strings.Contains(out, `"deny"`) {
		t.Errorf("new budget Meter laundered by the split of Budget: %q\n%.500s", out, e)
	}
}

// Name collision: a/ declares Budget (untested) and keeps it. Only an unrelated
// helper file moves to c, where a BRAND-NEW Budget type is written. Nothing
// budget-related moved; a/ still has its finding at rev.
func TestRVi_UnrelatedFileMoveExemptsSameName(t *testing.T) {
	pad := strings.Repeat("// shared helper notes, unchanged by the move\n", 30)
	repo := repoWith(t, map[string]string{
		"a/a.go":    readTestdata(t, "loop/loop.go"),
		"a/util.go": "package loop\n\n" + pad,
	})
	r7git(t, repo, "update-ref", "refs/remotes/origin/main", "HEAD")
	r7git(t, repo, "rm", "-q", "a/util.go")
	if err := writeFile(repo, "c/util.go", "package c\n\n"+pad); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(repo, "c/b.go", "package c\n\ntype Budget struct{ used int }\n\nfunc (b *Budget) Charge(n int) error { b.used += n; return nil }\n"); err != nil {
		t.Fatal(err)
	}
	r6commit(t, repo, "move a helper, add a budget")
	if _, out, e := hookRun(t, repo, "gitpush origin HEAD"); !strings.Contains(out, `"deny"`) {
		t.Errorf("unrelated rename exempts a new same-named budget: %q\n%.500s", out, e)
	}
}

// Same, cheapest form: the source is a testdata fixture (never built, skipped by
// the package filter) that declares Budget; one of its siblings is moved.
func TestRVi_TestdataSourceExempts(t *testing.T) {
	pad := strings.Repeat("// fixture notes\n", 30)
	repo := repoWith(t, map[string]string{
		"x/testdata/fix/loop.go":  readTestdata(t, "loop/loop.go"),
		"x/testdata/fix/notes.go": "package loop\n\n" + pad,
		"x/x.go":                  "package x\n",
	})
	r7git(t, repo, "update-ref", "refs/remotes/origin/main", "HEAD")
	r7git(t, repo, "rm", "-q", "x/testdata/fix/notes.go")
	if err := writeFile(repo, "c/notes.go", "package c\n\n"+pad); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(repo, "c/b.go", "package c\n\ntype Budget struct{ used int }\n\nfunc (b *Budget) Charge(n int) error { b.used += n; return nil }\n"); err != nil {
		t.Fatal(err)
	}
	r6commit(t, repo, "move a fixture note, add a budget")
	if _, out, e := hookRun(t, repo, "gitpush origin HEAD"); !strings.Contains(out, `"deny"`) {
		t.Errorf("a testdata fixture exempts a new budget: %q\n%.500s", out, e)
	}
}

// A source file that cannot be parsed at rev makes the split unreadable: NOT
// JUDGED with a note, never a denial and never a silent pass.
func TestR11_UnparsableSourceIsNotJudgedWithANote(t *testing.T) {
	repo := repoWith(t, map[string]string{
		"a/a.go":    readTestdata(t, "loop/loop.go"),
		"a/keep.go": "package loop\n\nfunc Keep() {}\n",
	})
	r7git(t, repo, "update-ref", "refs/remotes/origin/main", "HEAD")
	r7git(t, repo, "rm", "-q", "a/keep.go")
	if err := writeFile(repo, "a/bad.go", "package loop\n\nfunc (\n"); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(repo, "c/keep.go", "package loop\n\nfunc Keep() {}\n"); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(repo, "c/b.go", "package loop\n\ntype Budget struct{ used int }\n\nfunc (b *Budget) Charge(n int) error { b.used += n; return nil }\n"); err != nil {
		t.Fatal(err)
	}
	r6commit(t, repo, "move keep, add budget, a/ has an unparsable file")
	_, out, e := hookRun(t, repo, "gitpush origin HEAD")
	if strings.Contains(out, `"deny"`) || !strings.Contains(e, "a package split could not be read") {
		t.Errorf("want NOT JUDGED with a note: out=%q\n%.600s", out, e)
	}
}

const r11budget = "type Budget struct{ used int }\n\nfunc (b *Budget) Charge(n int) error { b.used += n; return nil }\n"

// The source no longer declares Budget at rev (rewritten in the destination while
// a sibling file is renamed there): the budget moved, NOT JUDGED.
func TestR11_SourceNoLongerDeclaresExempts(t *testing.T) {
	repo := repoWith(t, map[string]string{
		"a/a.go":    readTestdata(t, "loop/loop.go"),
		"a/keep.go": "package loop\n\nfunc Keep() {}\n",
	})
	r7git(t, repo, "update-ref", "refs/remotes/origin/main", "HEAD")
	r7git(t, repo, "rm", "-q", "a/a.go", "a/keep.go")
	if err := writeFile(repo, "c/keep.go", "package loop\n\nfunc Keep() {}\n"); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(repo, "c/b.go", "package loop\n\n"+r11budget); err != nil {
		t.Fatal(err)
	}
	r6commit(t, repo, "budget rewritten in c, source gone")
	if _, out, e := hookRun(t, repo, "gitpush origin HEAD"); strings.Contains(out, `"deny"`) {
		t.Errorf("a budget gone from its source was denied: %q\n%.500s", out, e)
	}
}

// The source still declares Budget (a build-tagged twin), and the file that
// declared it is renamed into c: the renamed declaring file carries the budget.
func TestR11_RenamedDeclaringFileExempts(t *testing.T) {
	body := readTestdata(t, "loop/loop.go")
	repo := repoWith(t, map[string]string{
		"a/a_linux.go": body,
		"a/a_other.go": "//go:build !linux\n\n" + body,
	})
	r7git(t, repo, "update-ref", "refs/remotes/origin/main", "HEAD")
	r7git(t, repo, "rm", "-q", "a/a_linux.go")
	if err := writeFile(repo, "c/a_linux.go", body); err != nil {
		t.Fatal(err)
	}
	r6commit(t, repo, "move the linux file")
	if _, out, e := hookRun(t, repo, "gitpush origin HEAD"); strings.Contains(out, `"deny"`) {
		t.Errorf("a renamed declaring file was denied: %q\n%.500s", out, e)
	}
}

// budgetMoved refuses to guess: a revision, a renamed destination file or a base
// source that git cannot show is an ERROR (the caller then does not judge), never
// an exemption and never a denial.
func TestR11_BudgetMovedErrorsAreReturned(t *testing.T) {
	repo := repoWith(t, map[string]string{
		"a/a.go": readTestdata(t, "loop/loop.go"),
		"c/a.go": readTestdata(t, "loop/loop.go"),
	})
	for name, tc := range map[string]struct {
		rev string
		ren map[string]string
	}{
		"unreadable rev":      {"no-such-rev", nil},
		"missing destination": {"HEAD", map[string]string{"c/ghost.go": "a/a.go"}},
		"missing base source": {"HEAD", map[string]string{"c/a.go": "a/ghost.go"}},
	} {
		if moved, err := budgetMoved(repo, "HEAD", tc.rev, "a", "c", "Budget", tc.ren); err == nil || moved {
			t.Errorf("%s: moved=%v err=%v, want an error", name, moved, err)
		}
	}
}
