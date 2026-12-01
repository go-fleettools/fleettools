package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// r14repo: a/a.go declares Budget; one commit moves it to c/a.go and adds the
// extra files. Returns the repository; base is HEAD~1, the pushed rev HEAD.
func r14repo(t *testing.T, extra map[string]string) string {
	t.Helper()
	repo := repoWith(t, map[string]string{
		"a/a.go":    "package a\n\n" + r11budget + r12pad,
		"a/keep.go": "package a\n\nfunc Keep() {}\n",
		"y/a.go":    "package y\n\n" + r11budget + r12pad,
	})
	r7git(t, repo, "rm", "-q", "a/a.go")
	if err := writeFile(repo, "c/a.go", "package c\n\n"+r11budget+r12pad); err != nil {
		t.Fatal(err)
	}
	for p, s := range extra {
		if err := writeFile(repo, p, s); err != nil {
			t.Fatal(err)
		}
	}
	r6commit(t, repo, "move a/a.go to c")
	return repo
}

func moved(t *testing.T, repo, od, d string, ren map[string]string) (bool, error) {
	t.Helper()
	return budgetMoved(repo, "HEAD~1", "HEAD", od, d, "Budget", ren)
}

// An untouched file after a "package" line is no build constraint.
func TestR14ConstraintAfterPackageClauseIsNoConstraint(t *testing.T) {
	twin := "package a\n\n" + r11budget + "\n//go:build linux\n"
	repo := repoWith(t, map[string]string{
		"a/a.go":    "package a\n\n" + r11budget + r12pad,
		"a/twin.go": twin,
	})
	r7git(t, repo, "rm", "-q", "a/a.go")
	if err := writeFile(repo, "c/a.go", "package c\n\n"+r11budget+r12pad); err != nil {
		t.Fatal(err)
	}
	r6commit(t, repo, "move")
	if m, err := moved(t, repo, "a", "c", map[string]string{"c/a.go": "a/a.go"}); err != nil || m {
		t.Errorf("a trailing //go:build exempted the move: moved=%v err=%v", m, err)
	}
}

// A twin with a real constraint, untouched, is the one exemption.
func TestR14ConstrainedTwinIsExempt(t *testing.T) {
	repo := repoWith(t, map[string]string{
		"a/a.go":    "package a\n\n" + r11budget + r12pad,
		"a/twin.go": "//go:build !linux\n\npackage a\n\n" + r11budget,
	})
	r7git(t, repo, "rm", "-q", "a/a.go")
	if err := writeFile(repo, "c/a.go", "package c\n\n"+r11budget+r12pad); err != nil {
		t.Fatal(err)
	}
	r6commit(t, repo, "move")
	if m, err := moved(t, repo, "a", "c", map[string]string{"c/a.go": "a/a.go"}); err != nil || !m {
		t.Errorf("a constrained untouched twin voided the move: moved=%v err=%v", m, err)
	}
}

// A source file that does not parse is an error, never "not a move".
func TestR14UnparsableSourceFileIsAnError(t *testing.T) {
	repo := r14repo(t, map[string]string{"a/bad.go": "package a\n\nfunc (\n"})
	if _, err := moved(t, repo, "a", "c", map[string]string{"c/a.go": "a/a.go"}); err == nil {
		t.Error("an unparsable file of the source is swallowed")
	}
}

// The unread file is an untouched one: its show fails.
func TestR14UnreadableUntouchedSourceFileIsAnError(t *testing.T) {
	repo := r14repo(t, nil)
	failGit(t, realExit(t), "show", "HEAD:a/keep.go")
	if _, err := moved(t, repo, "a", "c", map[string]string{"c/a.go": "a/a.go"}); err == nil {
		t.Error("a failed read of an untouched source file is swallowed")
	}
}

// Only a rename from od to d proves the move.
func TestR14RenameOutsideTheTwoPackagesProvesNothing(t *testing.T) {
	repo := r14repo(t, nil)
	// target in another directory
	if m, err := moved(t, repo, "a", "c", map[string]string{"x/a.go": "a/a.go"}); err == nil && m {
		t.Error("a rename into another package proved the move into c")
	}
	// source in another directory: y/a.go declared Budget at base
	if m, err := moved(t, repo, "a", "c", map[string]string{"c/a.go": "y/a.go"}); err == nil && m {
		t.Error("a rename from another package proved a move out of a")
	}
}

// The rename target declares the budget, but its source never did.
func TestR14SourceThatNeverDeclaredTheBudgetProvesNothing(t *testing.T) {
	repo := repoWith(t, map[string]string{
		"a/a.go": "package a\n\n" + r11budget + r12pad,
		"a/u.go": "package a\n\nfunc U() {}\n" + r12pad,
	})
	r7git(t, repo, "rm", "-q", "a/a.go", "a/u.go")
	if err := writeFile(repo, "c/u.go", "package c\n\n"+r11budget+r12pad); err != nil {
		t.Fatal(err)
	}
	r6commit(t, repo, "u.go becomes a budget file of c, a.go deleted")
	if m, err := moved(t, repo, "a", "c", map[string]string{"c/u.go": "a/u.go"}); err != nil || m {
		t.Errorf("a rename of a file that never declared Budget proved a move: moved=%v err=%v", m, err)
	}
}

// A budget is a split's only when EVERY base says it moved.
func TestR14DropSplitNeedsEveryBase(t *testing.T) {
	repo := r14repo(t, nil)
	f := Finding{Rule: RuleNoAmplTest, File: filepath.Join(repo, "c"),
		Msg: "declares Budget and no test of the amplification shape"}
	cache := map[string]map[string]string{"HEAD~1": {"c/a.go": "a/a.go"}, "HEAD": {}}
	for _, tc := range []struct {
		bases []string
		kept  int
	}{
		{[]string{"HEAD~1"}, 0},
		{[]string{"HEAD~1", "HEAD"}, 1},
		{[]string{"HEAD", "HEAD~1"}, 1},
	} {
		var notes, unjudged []string
		got := dropSplit(repo, "HEAD", "c", tc.bases, cache, []Finding{f}, &notes, &unjudged)
		if len(got) != tc.kept {
			t.Errorf("bases %v: kept %d findings, want %d (%s)", tc.bases, len(got), tc.kept, strings.Join(notes, "|"))
		}
	}
}

// The exemption says what it is: an assumption that exempts, not a judgment.
func TestR19SplitExemptionNoticeIsAccurate(t *testing.T) {
	repo := r14repo(t, nil)
	f := Finding{Rule: RuleNoAmplTest, File: filepath.Join(repo, "c"),
		Msg: "declares Budget and no test of the amplification shape"}
	cache := map[string]map[string]string{"HEAD~1": {"c/a.go": "a/a.go"}}
	var notes, unjudged []string
	if got := dropSplit(repo, "HEAD", "c", []string{"HEAD~1"}, cache, []Finding{f}, &notes, &unjudged); len(got) != 0 || len(notes) != 1 {
		t.Fatalf("kept %v notes %v", got, notes)
	}
	n := notes[0]
	for _, want := range []string{"package-split EXEMPTION", "[" + RuleNoAmplTest + "]", "in c", "from a", "ASSUMED", "NOT counted against this push", "not verified"} {
		if !strings.Contains(n, want) {
			t.Errorf("notice lacks %q: %s", want, n)
		}
	}
	for _, bad := range []string{"NOT JUDGED", "allowed"} {
		if strings.Contains(n, bad) {
			t.Errorf("notice still says %q: %s", bad, n)
		}
	}
}

// A package that moved WHOLLY is no split source (its findings follow the
// directory); one that kept a file is.
func TestR14SplitSourcesSkipsAWhollyMovedPackage(t *testing.T) {
	ren := map[string]string{"c/a.go": "a/a.go"}
	repo := r14repo(t, nil)
	got, err := splitSources(repo, "HEAD~1", "HEAD", "c", ren)
	if err != nil || got["Budget"] != "a" {
		t.Errorf("partial move: got %v err %v, want Budget from a", got, err)
	}
	r7git(t, repo, "mv", "a/keep.go", "c/keep.go")
	r6commit(t, repo, "a is gone")
	ren["c/keep.go"] = "a/keep.go"
	got, err = splitSources(repo, "HEAD~2", "HEAD", "c", ren)
	if err != nil || len(got) != 0 {
		t.Errorf("whole move: got %v err %v, want none", got, err)
	}
}

// An unreadable split waives NOTHING (fail closed, flipped in round 18): every
// finding stays judged and the split is reported unjudged.
func TestR14DropSplitKeepsOtherRulesWhenSplitUnreadable(t *testing.T) {
	repo := r14repo(t, nil)
	cache := map[string]map[string]string{"nope": {"c/a.go": "a/a.go"}}
	other := Finding{Rule: RulePerItem, File: filepath.Join(repo, "c", "a.go"), Msg: "per item"}
	ampl := Finding{Rule: RuleNoAmplTest, File: filepath.Join(repo, "c"), Msg: "declares Budget and no test"}
	var notes, unjudged []string
	got := dropSplit(repo, "HEAD", "c", []string{"nope"}, cache, []Finding{other, ampl}, &notes, &unjudged)
	if len(got) != 2 || len(unjudged) == 0 {
		t.Errorf("kept %v unjudged %v, want both findings and a reason (%s)", got, unjudged, strings.Join(notes, "|"))
	}
}
