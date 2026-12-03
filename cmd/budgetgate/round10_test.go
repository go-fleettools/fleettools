package main

import (
	"strings"
	"testing"
)

// Round 10: a package split (some files renamed out of a package, the rest left)
// is NOT JUDGED for the budget that moved; a new budget is still denied.

const rv8fn = "func perItem(items []string) {\n\tfor range items {\n\t\tb := &Budget{} // site 1: a fresh budget per item\n\t\t_ = b\n\t}\n}\n"

// Original repro A: a function moved to another file of its package.
func TestRVhFuncMoved(t *testing.T) {
	repo := r7base(t)
	src := readTestdata(t, "loop/loop.go")
	if err := writeFile(repo, "a/a.go", strings.Replace(src, rv8fn, "", 1)); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(repo, "a/b.go", "package loop\n\n"+rv8fn); err != nil {
		t.Fatal(err)
	}
	r6commit(t, repo, "move perItem to b.go")
	if _, out, e := hookRun(t, repo, "gitpush origin HEAD"); out != "" {
		t.Errorf("moved finding judged: %.300s %.300s", out, e)
	}
}

// Original repro B: rename a helper from a/ into a NEW package c with a new budget.
func TestRVhDirMapLaunders(t *testing.T) {
	pad := strings.Repeat("// shared helper notes, unchanged by the move\n", 30)
	repo := repoWith(t, map[string]string{"a/a.go": readTestdata(t, "loop/loop.go"), "a/x.go": "package loop\n\n" + pad})
	r7git(t, repo, "update-ref", "refs/remotes/origin/main", "HEAD")
	cbody := "\ntype Meter struct{ used int }\n\nfunc (m *Meter) Charge(n int) error { m.used += n; return nil }\n"
	r7git(t, repo, "rm", "-q", "a/x.go")
	if err := writeFile(repo, "c/x.go", "package c\n\n"+pad+cbody); err != nil {
		t.Fatal(err)
	}
	r6commit(t, repo, "abuse")
	if _, out, e := hookRun(t, repo, "gitpush origin HEAD"); !strings.Contains(out, `"deny"`) {
		t.Errorf("laundered: %q %.400s", out, e)
	}
}

// P1: a second site of the same rule in a NEW function of the same package, in
// another file, the old site untouched: must be denied.
func TestRVhNewFuncOtherFile(t *testing.T) {
	repo := r7base(t)
	g := strings.Replace(rv8fn, "perItem", "perOther", 1)
	if err := writeFile(repo, "a/b.go", "package loop\n\n"+g); err != nil {
		t.Fatal(err)
	}
	r6commit(t, repo, "new func, new file")
	if _, out, e := hookRun(t, repo, "gitpush origin HEAD"); !strings.Contains(out, `"deny"`) {
		t.Errorf("new site in new func passed: %q %.400s", out, e)
	}
}

// P2: same method name on two types: a new site in B.perItem beside the old
// A.perItem (count protects).
func TestRVhSameNameTwoReceivers(t *testing.T) {
	src := "package loop\n\ntype Budget struct{ used int }\n\nfunc (b *Budget) Charge(n int) error { b.used += n; return nil }\n\ntype A struct{}\ntype B struct{}\n\n" +
		"func (A) Do(items []string) {\n\tfor range items {\n\t\tb := &Budget{}\n\t\t_ = b\n\t}\n}\n"
	repo := repoWith(t, map[string]string{"a/a.go": src})
	r7git(t, repo, "update-ref", "refs/remotes/origin/main", "HEAD")
	if err := writeFile(repo, "a/b.go", "package loop\n\nfunc (B) Do(items []string) {\n\tfor range items {\n\t\tb := &Budget{}\n\t\t_ = b\n\t}\n}\n"); err != nil {
		t.Fatal(err)
	}
	r6commit(t, repo, "B.Do")
	if _, out, e := hookRun(t, repo, "gitpush origin HEAD"); !strings.Contains(out, `"deny"`) {
		t.Errorf("B.Do site passed as A.Do: %q %.400s", out, e)
	}
}

// P3: whole move gamed with a test file: od keeps its _test.go, so not wholly;
// and a whole move where the test is moved too. Neither may launder a new
// package's finding from ANOTHER package left in place.
func TestRVhWholeMoveWithTestLeft(t *testing.T) {
	pad := strings.Repeat("// notes\n", 30)
	repo := repoWith(t, map[string]string{
		"a/a.go":      readTestdata(t, "loop/loop.go"),
		"h/h.go":      "package h\n\n" + pad,
		"h/h_test.go": "package h\n\n" + pad,
	})
	r7git(t, repo, "update-ref", "refs/remotes/origin/main", "HEAD")
	// h (no finding) moves wholly into c, which gains a budget: new debt.
	r7git(t, repo, "rm", "-q", "h/h.go", "h/h_test.go")
	cbody := "\ntype Meter struct{ used int }\n\nfunc (m *Meter) Charge(n int) error { m.used += n; return nil }\n"
	if err := writeFile(repo, "c/h.go", "package c\n\n"+pad+cbody); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(repo, "c/h_test.go", "package c\n\n"+pad); err != nil {
		t.Fatal(err)
	}
	r6commit(t, repo, "move h to c and add a budget")
	if _, out, e := hookRun(t, repo, "gitpush origin HEAD"); !strings.Contains(out, `"deny"`) {
		t.Errorf("new budget after a whole move of a clean package passed: %q %.400s", out, e)
	}
}

// P4: build-tagged sibling left behind in a/ (a .go file): a is not wholly moved.
func TestRVhTaggedFileLeftBehind(t *testing.T) {
	repo := repoWith(t, map[string]string{
		"a/a.go":       readTestdata(t, "loop/loop.go"),
		"a/a_other.go": "//go:build ignore\n\npackage loop\n",
	})
	r7git(t, repo, "update-ref", "refs/remotes/origin/main", "HEAD")
	r7git(t, repo, "rm", "-q", "a/a.go")
	if err := writeFile(repo, "c/a.go", readTestdata(t, "loop/loop.go")); err != nil {
		t.Fatal(err)
	}
	r6commit(t, repo, "move a.go only")
	_, out, e := hookRun(t, repo, "gitpush origin HEAD")
	if strings.Contains(out, `"deny"`) {
		t.Errorf("tagged file left behind: old debt DENIED: %s\nerr %.300s", out, e)
	}
}

// MUST candidate: an ordinary package split. The budget type's file moves to c/
// (pure git rename), a sibling stays in a/. The no-ampl-test debt moved with
// the type, but the hook is CERTAIN it is new and denies.
func TestRVhPackageSplitDenies(t *testing.T) {
	repo := repoWith(t, map[string]string{
		"a/a.go":    readTestdata(t, "loop/loop.go"),
		"a/keep.go": "package loop\n\nfunc Keep() {}\n",
	})
	r7git(t, repo, "update-ref", "refs/remotes/origin/main", "HEAD")
	r7git(t, repo, "rm", "-q", "a/a.go")
	if err := writeFile(repo, "c/a.go", readTestdata(t, "loop/loop.go")); err != nil {
		t.Fatal(err)
	}
	r6commit(t, repo, "split: move the budget file to c")
	if _, out, e := hookRun(t, repo, "gitpush origin HEAD"); strings.Contains(out, `"deny"`) {
		t.Errorf("a package split is DENIED for moved debt: %s\nerr %.300s", out, e)
	}
}

func TestRound10BudgetNames(t *testing.T) {
	if got := budgetNames(Finding{Msg: "declares A, B and no test of the shape"}); len(got) != 2 || got[0] != "A" || got[1] != "B" {
		t.Errorf("names: %q", got)
	}
	if got := budgetNames(Finding{Msg: "other A, B and no test"}); len(got) != 0 {
		t.Errorf("a message that does not name budgets yields %q", got)
	}
}

func r10split(t *testing.T) (string, map[string]string) {
	t.Helper()
	repo := repoWith(t, map[string]string{"a/a.go": "package a\n", "a/x.go": "package a\n", "a/bad.go": "package a\nfunc {{{\n"})
	r7git(t, repo, "rm", "-q", "a/x.go")
	if err := writeFile(repo, "c/x.go", "package c\n"); err != nil {
		t.Fatal(err)
	}
	r6commit(t, repo, "split")
	return repo, map[string]string{"c/x.go": "a/x.go"}
}

func TestRound10SplitSourcesErrorsAreNotSwallowed(t *testing.T) {
	repo, ren := r10split(t)
	// the base package does not parse: an error, not "no finding"
	if _, err := splitSources(repo, "HEAD~1", "HEAD", "c", ren); err == nil {
		t.Error("splitSources swallows a scan error of the source package")
	}
	// the listing of the source directory fails
	exit := realExit(t)
	real := gitIn
	gitIn = func(dir string, args ...string) (string, error) {
		if len(args) > 0 && args[0] == "ls-tree" {
			return "", exit
		}
		return real(dir, args...)
	}
	t.Cleanup(func() { gitIn = real })
	if _, err := splitSources(repo, "HEAD~1", "HEAD", "c", ren); err == nil {
		t.Error("splitSources swallows a movedWholly error")
	}
}

// Only the movedWholly listing of the source directory fails; the later scan of
// the (parsable) package reads fine, so the error must come from movedWholly.
func TestRound10SplitSourcesMovedWhollyErrorNotSwallowed(t *testing.T) {
	repo := repoWith(t, map[string]string{"a/a.go": "package a\n", "a/x.go": "package a\n"})
	r7git(t, repo, "rm", "-q", "a/x.go")
	if err := writeFile(repo, "c/x.go", "package c\n"); err != nil {
		t.Fatal(err)
	}
	r6commit(t, repo, "split")
	real := gitIn
	exit := realExit(t)
	first := true
	gitIn = func(dir string, args ...string) (string, error) {
		if first && len(args) > 0 && args[0] == "ls-tree" && args[len(args)-1] == "a/" {
			first = false
			return "", exit
		}
		return real(dir, args...)
	}
	t.Cleanup(func() { gitIn = real })
	if _, err := splitSources(repo, "HEAD~1", "HEAD", "c", map[string]string{"c/x.go": "a/x.go"}); err == nil {
		t.Error("splitSources swallows a movedWholly error")
	}
}
