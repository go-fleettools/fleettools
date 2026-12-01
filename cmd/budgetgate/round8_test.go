package main

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// Round 8 (review 491g): the reviewer's round-7 repros, ported and asserted,
// then a test for every path the fix adds.

func r7git(t *testing.T, repo string, args ...string) {
	t.Helper()
	if _, err := gitIn(repo, args...); err != nil {
		t.Fatal(err)
	}
}

func r7base(t *testing.T) string {
	t.Helper()
	repo := repoWith(t, map[string]string{"a/a.go": readTestdata(t, "loop/loop.go")})
	r7git(t, repo, "update-ref", "refs/remotes/origin/main", "HEAD")
	return repo
}

const r7second = "\t\tb := &Budget{} // site 1: a fresh budget per item\n\t\t_ = b\n\t\tb2 := &Budget{}\n\t\t_ = b2\n"

func r7addSecond(t *testing.T, repo string) {
	t.Helper()
	src := strings.Replace(readTestdata(t, "loop/loop.go"), "\t\tb := &Budget{} // site 1: a fresh budget per item\n\t\t_ = b\n", r7second, 1)
	if err := writeFile(repo, "a/a.go", src); err != nil {
		t.Fatal(err)
	}
	r6commit(t, repo, "second per-item site in perItem")
}

// failGit makes every git call whose arguments contain all of the words fail
// with err, and restores gitIn after the test.
func failGit(t *testing.T, err error, words ...string) {
	t.Helper()
	real := gitIn
	gitIn = func(dir string, args ...string) (string, error) {
		joined := " " + strings.Join(args, " ") + " "
		for _, w := range words {
			if !strings.Contains(joined, " "+w+" ") {
				return real(dir, args...)
			}
		}
		return "", err
	}
	t.Cleanup(func() { gitIn = real })
}

// realExit is a genuine failed-git error with exit status 128.
func realExit(t *testing.T) error {
	t.Helper()
	_, err := realGit(t.TempDir(), "rev-parse", "--show-toplevel")
	if err == nil || exitCode(err) != 128 {
		t.Fatalf("expected a git exit 128, got %v", err)
	}
	return err
}

func notJudged(t *testing.T, out, e, what string) {
	t.Helper()
	if strings.Contains(out, `"deny"`) || out != "" {
		t.Errorf("%s: a decision was emitted: %q", what, out)
	}
	if !strings.Contains(e, "NOT JUDGED") {
		t.Errorf("%s: no NOT JUDGED note: %q", what, e)
	}
}

// unjudgedRefused: a commit that cannot be judged is REFUSED (round 18), the
// reason on stdout as the deny reason.
func unjudgedRefused(t *testing.T, out, what string) {
	t.Helper()
	if !strings.Contains(out, `"deny"`) || !strings.Contains(out, "NOT JUDGED") {
		t.Errorf("%s: not refused as unjudged: %q", what, out)
	}
}

// Control: one base, a second per-item site in perItem is denied.
func TestR7ControlOneBaseDenies(t *testing.T) {
	repo := r7base(t)
	r7addSecond(t, repo)
	if _, out, e := hookRun(t, repo, "git push origin HEAD"); !strings.Contains(out, `"deny"`) {
		t.Fatalf("control: not denied: %q %q", out, e)
	}
}

// Two bases that BOTH hold the old finding: the old count is the MAX, not the
// sum, so the new finding is still new.
func TestR7TwoBasesSumHidesNew(t *testing.T) {
	repo := r7base(t)
	if err := writeFile(repo, "a/doc.go", "// Package loop.\npackage loop\n"); err != nil {
		t.Fatal(err)
	}
	r6commit(t, repo, "doc")
	r7git(t, repo, "update-ref", "refs/remotes/upstream/main", "HEAD")
	r7addSecond(t, repo)
	if _, out, e := hookRun(t, repo, "git push origin HEAD"); !strings.Contains(out, `"deny"`) {
		t.Errorf("new per-item site hidden by a second base: out=%q err=%.600s", out, e)
	}
}

// Two bases with DIFFERENT counts: the larger one is the old count.
func TestR8MaxOverBases(t *testing.T) {
	old := []Finding{{File: "f", Rule: "r", Func: "g"}}
	two := []Finding{{File: "f", Rule: "r", Func: "g"}, {File: "f", Rule: "r", Func: "g"}}
	now := []Finding{{File: "f", Rule: "r", Func: "g"}, {File: "f", Rule: "r", Func: "g"}, {File: "f", Rule: "r", Func: "g"}}
	fresh, olds, why := newAgainst(now, [][]Finding{old, two})
	if len(fresh) != 1 || len(olds) != 2 || why != "" {
		t.Errorf("fresh %d old %d why %q, want 1, 2, none", len(fresh), len(olds), why)
	}
}

// A pure file rename (git mv) is old debt, not a denial.
func TestR7FileRenameDenies(t *testing.T) {
	repo := r7base(t)
	r7git(t, repo, "mv", "a/a.go", "a/b.go")
	r6commit(t, repo, "rename file")
	if _, out, e := hookRun(t, repo, "git push origin HEAD"); strings.Contains(out, `"deny"`) {
		t.Errorf("a pure file rename is denied: %.300s %.300s", out, e)
	}
}

// A pure package move (git mv a c) is old debt, not a denial.
func TestR7PackageMoveDenies(t *testing.T) {
	repo := r7base(t)
	r7git(t, repo, "mv", "a", "c")
	r6commit(t, repo, "move package")
	if _, out, e := hookRun(t, repo, "git push origin HEAD"); strings.Contains(out, `"deny"`) {
		t.Errorf("a pure package move is denied: %.300s %.300s", out, e)
	}
}

// A renamed file with a NEW finding is still denied: the mapping removes the old
// debt only.
func TestR8RenameThenNewSiteDenies(t *testing.T) {
	repo := r7base(t)
	r7git(t, repo, "mv", "a", "c")
	r6commit(t, repo, "move package")
	src := strings.Replace(readTestdata(t, "loop/loop.go"), "\t\tb := &Budget{} // site 1: a fresh budget per item\n\t\t_ = b\n", r7second, 1)
	if err := writeFile(repo, "c/a.go", src); err != nil {
		t.Fatal(err)
	}
	r6commit(t, repo, "second site after the move")
	if _, out, e := hookRun(t, repo, "git push origin HEAD"); !strings.Contains(out, `"deny"`) {
		t.Errorf("a new site after a move is not denied: %q %.300s", out, e)
	}
}

// A function rename cannot be told from a new finding: NOT JUDGED, with a note.
func TestR7FuncRenameDenies(t *testing.T) {
	repo := r7base(t)
	src := strings.Replace(readTestdata(t, "loop/loop.go"), "func perItem(", "func perEach(", 1)
	if err := writeFile(repo, "a/a.go", src); err != nil {
		t.Fatal(err)
	}
	r6commit(t, repo, "rename func")
	_, out, e := hookRun(t, repo, "git push origin HEAD")
	_ = e
	unjudgedRefused(t, out, "a function rename")
}

// Rename detection that fails is NOT JUDGED.
func TestR8RenameDetectionErrorNotJudged(t *testing.T) {
	repo := r7base(t)
	r7addSecond(t, repo)
	failGit(t, errors.New("boom"), "-M")
	_, out, e := hookRun(t, repo, "git push origin HEAD")
	_ = e
	unjudgedRefused(t, out, "rename detection error")
}

// A rename list git cannot be read as is NOT JUDGED.
func TestR8RenameListUnreadable(t *testing.T) {
	real := gitIn
	gitIn = func(dir string, args ...string) (string, error) {
		for _, a := range args {
			if a == "-M" {
				return "M\x00x.go\x00y.go\x00", nil
			}
		}
		return real(dir, args...)
	}
	t.Cleanup(func() { gitIn = real })
	if _, err := renamesAt(t.TempDir(), "a", "b"); err == nil {
		t.Error("an unreadable rename list is accepted")
	}
}

// --tags / --follow-tags with anything are NOT JUDGED.
func TestR7TagsWithRefspecSilent(t *testing.T) {
	repo := r6repo(t)
	r7git(t, repo, "tag", "v9", "review-td")
	r7git(t, repo, "checkout", "-q", "-b", "clean", "HEAD~1")
	for _, c := range []string{"git push --tags origin clean", "git push --follow-tags origin clean", "git push --follow-tags", "git push --follow-tags origin"} {
		_, out, e := hookRun(t, repo, c)
		notJudged(t, out, e, c)
	}
}

// remote.<name>.push decides what a bare push sends.
func TestR7PushConfigSilent(t *testing.T) {
	repo := r6repo(t)
	r7git(t, repo, "checkout", "-q", "-b", "clean", "HEAD~1")
	r7git(t, repo, "config", "remote.origin.push", "refs/heads/review-td:refs/heads/review-td")
	_, out, e := hookRun(t, repo, "git push origin")
	notJudged(t, out, e, "remote.origin.push")
}

// push.default=matching decides what a bare push sends.
func TestR8PushDefaultMatching(t *testing.T) {
	repo := r6repo(t)
	r7git(t, repo, "config", "push.default", "Matching")
	_, out, e := hookRun(t, repo, "git push origin")
	notJudged(t, out, e, "push.default=matching")
}

// push.default=simple does not change what is judged; an explicit refspec ignores
// the configuration.
func TestR8PushConfigControls(t *testing.T) {
	repo := r6repo(t)
	r7git(t, repo, "config", "push.default", "simple")
	if _, out, e := hookRun(t, repo, "git push origin review-td"); !strings.Contains(out, `"deny"`) {
		t.Errorf("explicit refspec not denied: %q %.200s", out, e)
	}
	r7git(t, repo, "config", "remote.origin.push", "refs/heads/x:refs/heads/x")
	if _, out, e := hookRun(t, repo, "git push origin review-td"); !strings.Contains(out, `"deny"`) {
		t.Errorf("explicit refspec with remote.origin.push not denied: %q %.200s", out, e)
	}
}

// A configuration that cannot be read is NOT JUDGED.
func TestR8PushConfigReadError(t *testing.T) {
	repo := r6repo(t)
	for _, key := range []string{"--get-regexp", "--get"} {
		failGit(t, realExit(t), "config", key)
		_, out, e := hookRun(t, repo, "git push origin")
		notJudged(t, out, e, "config "+key)
		gitIn = realGit
	}
}

// `--repo .` is a local push, like `.`.
func TestR7RepoDotJudged(t *testing.T) {
	repo := r6repo(t)
	for _, c := range []string{"git push --repo .", "git push --repo ./"} {
		if code, out, _ := hookRun(t, repo, c); code != 0 || out != "" {
			t.Errorf("%q (local) judged: %d %.200s", c, code, out)
		}
	}
	// `--repo origin` is not local
	if refs, why := pushRefs([]string{"--repo", "origin"}); why != "" || len(refs) != 1 {
		t.Errorf("--repo origin: %v %q", refs, why)
	}
}

// The git errors that were swallowed are NOT JUDGED now.
func TestR8GitErrorsNotJudged(t *testing.T) {
	for name, words := range map[string][]string{
		"for-each-ref": {"for-each-ref"},
		"upstream":     {"rev-parse", "--verify", "--quiet", "HEAD@{upstream}"},
		"merge-base":   {"merge-base"},
	} {
		repo := r7base(t)
		r7addSecond(t, repo)
		failGit(t, realExit(t), words...)
		_, out, e := hookRun(t, repo, "git push origin HEAD")
		_ = e
		unjudgedRefused(t, out, name)
		if !strings.Contains(out, "the merge-base could not be found") {
			t.Errorf("%s: the refusal does not say the error: %q", name, out)
		}
		gitIn = realGit
	}
	// merge-base failing with a status other than 1 is an error, not "no base"
	repo := r7base(t)
	failGit(t, realExit(t), "merge-base")
	if _, err := baseCandidates(repo, "HEAD", "HEAD"); err == nil {
		t.Error("a failing merge-base is swallowed")
	}
}

// A git error that is not an exit status (the deadline) is NOT JUDGED too.
func TestR8GitErrorWithoutStatus(t *testing.T) {
	repo := r7base(t)
	failGit(t, errors.New("deadline"), "for-each-ref")
	if _, err := baseCandidates(repo, "HEAD", "HEAD"); err == nil {
		t.Error("an error of for-each-ref is swallowed")
	}
}

// The documented "none" answers stay normal: no upstream, no common ancestor.
func TestR8NoUpstreamNoAncestorAreNormal(t *testing.T) {
	repo := r7base(t)
	bases, err := baseCandidates(repo, "HEAD", "HEAD") // HEAD has no upstream
	if err != nil || len(bases) != 1 {
		t.Fatalf("no upstream: %v %v", bases, err)
	}
	r7git(t, repo, "checkout", "-q", "--orphan", "lone")
	r7git(t, repo, "rm", "-rfq", ".")
	if err := writeFile(repo, "z.txt", "z\n"); err != nil {
		t.Fatal(err)
	}
	r7git(t, repo, "add", "z.txt")
	r6commit(t, repo, "unrelated root")
	bases, err = baseCandidates(repo, "HEAD", "HEAD")
	if err != nil || len(bases) != 0 {
		t.Errorf("no common ancestor: %v %v", bases, err)
	}
}

// Two candidates with the SAME merge-base give ONE base.
func TestR8BasesAreDeduplicated(t *testing.T) {
	repo := r7base(t)
	r7git(t, repo, "update-ref", "refs/remotes/upstream/main", "HEAD")
	bases, err := baseCandidates(repo, "HEAD", "HEAD")
	if err != nil || len(bases) != 1 {
		t.Errorf("bases %v err %v, want one", bases, err)
	}
}

// An empty merge-base answer is no base.
func TestR8EmptyMergeBaseIsNoBase(t *testing.T) {
	repo := r7base(t)
	real := gitIn
	gitIn = func(dir string, args ...string) (string, error) {
		if len(args) > 0 && args[0] == "merge-base" {
			return "\n", nil
		}
		return real(dir, args...)
	}
	t.Cleanup(func() { gitIn = real })
	bases, err := baseCandidates(repo, "HEAD", "HEAD")
	if err != nil || len(bases) != 0 {
		t.Errorf("bases %v err %v, want none", bases, err)
	}
}

// The deadline is checked between packages: past it, the rest is NOT JUDGED.
func TestR8DeadlineInThePackageLoop(t *testing.T) {
	repo := r7base(t)
	r7addSecond(t, repo)
	if err := writeFile(repo, "b/b.go", readTestdata(t, "loop/loop.go")); err != nil {
		t.Fatal(err)
	}
	r6commit(t, repo, "second package")
	real := gitIn
	gitIn = func(dir string, args ...string) (string, error) { // git itself ignores the deadline here
		u := judgeUntil
		judgeUntil = time.Time{}
		defer func() { judgeUntil = u }()
		return real(dir, args...)
	}
	judgeUntil = time.Now().Add(-time.Second)
	t.Cleanup(func() { gitIn = real; judgeUntil = time.Time{} })
	refused, notice := judgeRef(repo, "HEAD", false)
	_ = notice
	if !strings.Contains(refused, "2 package(s) from a on") || !strings.Contains(refused, "time budget") {
		t.Errorf("refused %q notice %q", refused, notice)
	}
	judgeUntil = time.Now().Add(time.Minute)
	if refused, _ = judgeRef(repo, "HEAD", false); refused == "" {
		t.Error("inside the deadline the same push is not refused")
	}
}

// The note names the setting that makes the push unreadable.
func TestR8ConfigNotesName(t *testing.T) {
	repo := r6repo(t)
	r7git(t, repo, "config", "push.default", "matching")
	if _, _, e := hookRun(t, repo, "git push origin"); !strings.Contains(e, "push.default=matching") {
		t.Errorf("the note does not name push.default: %q", e)
	}
	if why := pushConfigWhy(repo); !strings.Contains(why, "matching") {
		t.Errorf("pushConfigWhy = %q", why)
	}
	r7git(t, repo, "config", "push.default", "current")
	if why := pushConfigWhy(repo); why != "" {
		t.Errorf("push.default=current is not a reason: %q", why)
	}
}

// A command that is only the waiver has no program: not a push, no panic.
func TestR8OnlyTheWaiver(t *testing.T) {
	if _, certain, _ := readPush("BUDGETGATE_SKIP=1", "/w"); certain {
		t.Error("a bare waiver is a push")
	}
}

// Round 9 (review 491h).

// A function moved to another file of its package (the first file stays: no git
// rename) is old debt.
func TestRV8FuncMovedToAnotherFile(t *testing.T) {
	repo := r7base(t)
	src := readTestdata(t, "loop/loop.go")
	fn := "func perItem(items []string) {\n\tfor range items {\n\t\tb := &Budget{} // site 1: a fresh budget per item\n\t\t_ = b\n\t}\n}\n"
	if !strings.Contains(src, fn) {
		t.Fatal("fixture drift")
	}
	if err := writeFile(repo, "a/a.go", strings.Replace(src, fn, "", 1)); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(repo, "a/b.go", "package loop\n\n"+fn); err != nil {
		t.Fatal(err)
	}
	r6commit(t, repo, "move perItem to b.go")
	_, out, e := hookRun(t, repo, "gitpush origin HEAD")
	if strings.Contains(out, `"deny"`) {
		t.Errorf("an old finding moved between files is denied: %.400s\nstderr %.400s", out, e)
	}
	// a second site, after the move, is still new
	src2 := strings.Replace(fn, "\t\t_ = b\n", r7second[len("\t\tb := &Budget{} // site 1: a fresh budget per item\n\t\t_ = b\n"):]+"\t\t_ = b\n", 1)
	if err := writeFile(repo, "a/b.go", "package loop\n\n"+src2); err != nil {
		t.Fatal(err)
	}
	r6commit(t, repo, "add a site in the moved function")
	if _, out, e := hookRun(t, repo, "gitpush origin HEAD"); !strings.Contains(out, `"deny"`) {
		t.Errorf("a new site beside the moved one is not denied: %q %.300s", out, e)
	}
}

// A package-level finding is not laundered by one file renamed into a package.
func TestRV8DirMapLaunders(t *testing.T) {
	pad := strings.Repeat("// shared helper notes, unchanged by the move\n", 30)
	repo := repoWith(t, map[string]string{
		"a/a.go": readTestdata(t, "loop/loop.go"),
		"a/x.go": "package loop\n\n" + pad,
	})
	r7git(t, repo, "update-ref", "refs/remotes/origin/main", "HEAD")
	cbody := "\ntype Meter struct{ used int }\n\nfunc (m *Meter) Charge(n int) error { m.used += n; return nil }\n"
	r7git(t, repo, "checkout", "-q", "-b", "control")
	if err := writeFile(repo, "c/c.go", "package c\n"+cbody); err != nil {
		t.Fatal(err)
	}
	r6commit(t, repo, "control: new package with a budget")
	if _, out, e := hookRun(t, repo, "gitpush origin HEAD"); !strings.Contains(out, `"deny"`) {
		t.Fatalf("control not denied: %q %.300s", out, e)
	}
	r7git(t, repo, "checkout", "-q", "-b", "abuse", "origin/main")
	r7git(t, repo, "rm", "-q", "a/x.go")
	if err := writeFile(repo, "c/x.go", "package c\n\n"+pad+cbody); err != nil {
		t.Fatal(err)
	}
	r6commit(t, repo, "abuse: rename a helper into c")
	if _, out, e := hookRun(t, repo, "gitpush origin HEAD"); !strings.Contains(out, `"deny"`) {
		t.Errorf("a new package-level finding laundered by a rename: %q %.600s", out, e)
	}
}

// A package-level finding follows a package that moved WHOLLY.
func TestR9WholeMoveKeepsPackageFinding(t *testing.T) {
	cbody := "package c\n\ntype Meter struct{ used int }\n\nfunc (m *Meter) Charge(n int) error { m.used += n; return nil }\n"
	repo := repoWith(t, map[string]string{"a/a.go": cbody})
	r7git(t, repo, "update-ref", "refs/remotes/origin/main", "HEAD")
	r7git(t, repo, "mv", "a", "c")
	r6commit(t, repo, "move the package")
	if _, out, e := hookRun(t, repo, "gitpush origin HEAD"); strings.Contains(out, `"deny"`) {
		t.Errorf("a whole package move is denied: %.300s %.300s", out, e)
	}
}

// The rename list of a base is read once, however many packages are judged.
func TestR9RenamesReadOncePerBase(t *testing.T) {
	repo := r7base(t)
	r7addSecond(t, repo)
	if err := writeFile(repo, "b/b.go", readTestdata(t, "loop/loop.go")); err != nil {
		t.Fatal(err)
	}
	r6commit(t, repo, "second package")
	real := gitIn
	n := 0
	gitIn = func(dir string, args ...string) (string, error) {
		for _, a := range args {
			if a == "-M" {
				n++
			}
		}
		return real(dir, args...)
	}
	t.Cleanup(func() { gitIn = real })
	judgeRef(repo, "HEAD", false)
	if n != 1 {
		t.Errorf("git diff -M ran %d times for one base, want 1", n)
	}
}

// movedWholly, goFilesAt and baseFindings: each branch asserted.
func r9moved(t *testing.T) string {
	t.Helper()
	repo := repoWith(t, map[string]string{"a/a.go": "package a\n", "a/x.go": "package a\n"})
	r7git(t, repo, "rm", "-q", "a/a.go")
	r7git(t, repo, "mv", "a/x.go", "a/y.txt")
	r7git(t, repo, "mv", "a/y.txt", "c.txt")
	r6commit(t, repo, "empty a")
	return repo
}

func TestR9MovedWholly(t *testing.T) {
	repo := r9moved(t)
	both := map[string]string{"a/a.go": "c/a.go", "a/x.go": "c/x.go"}
	if w, err := movedWholly(repo, "HEAD~1", "HEAD", "a", "c", both); err != nil || !w {
		t.Errorf("every file renamed into c, none left: %v %v", w, err)
	}
	if w, _ := movedWholly(repo, "HEAD~1", "HEAD", "a", "c", map[string]string{"a/x.go": "c/x.go"}); w {
		t.Error("a file deleted, not renamed, counts as moved")
	}
	if w, _ := movedWholly(repo, "HEAD~1", "HEAD", "a", "c", map[string]string{"a/a.go": "c/a.go", "a/x.go": "e/x.go"}); w {
		t.Error("a file renamed to another directory counts as moved into c")
	}
	if w, err := movedWholly(repo, "HEAD~1", "HEAD", "nosuch", "c", both); w || err != nil {
		t.Errorf("a directory with no Go file: %v %v", w, err)
	}
	if w, _ := movedWholly(repo, "HEAD~1", "HEAD~1", "a", "c", both); w {
		t.Error("a directory that still has its files counts as moved")
	}
}

func TestR9MovedWhollyErrors(t *testing.T) {
	repo := r9moved(t)
	both := map[string]string{"a/a.go": "c/a.go", "a/x.go": "c/x.go"}
	failGit(t, realExit(t), "ls-tree")
	if _, err := goFilesAt(repo, "HEAD", "a"); err == nil {
		t.Error("goFilesAt swallows an error")
	}
	if _, err := movedWholly(repo, "HEAD~1", "HEAD", "a", "c", both); err == nil {
		t.Error("movedWholly swallows the base listing error")
	}
	if _, err := baseFindings(repo, "HEAD~1", "HEAD", "c", map[string]string{"c/a.go": "a/a.go"}); err == nil {
		t.Error("baseFindings swallows a movedWholly error")
	}
	gitIn = realGit
	failGit(t, realExit(t), "ls-tree", "HEAD")
	if _, err := movedWholly(repo, "HEAD~1", "HEAD", "a", "c", both); err == nil {
		t.Error("movedWholly swallows the listing error at the pushed commit")
	}
}

// Only the listing of the old directory fails: the package is still unread, and
// that is an error, not "not moved".
func TestR9MovedWhollyErrorIsNotSwallowedByTheCaller(t *testing.T) {
	repo := r9moved(t)
	// only the FIRST listing of a/ fails (the one movedWholly makes): the later
	// scan of the package reads fine, so the error must come from movedWholly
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
	ren := map[string]string{"c/a.go": "a/a.go", "c/x.go": "a/x.go"} // new path -> old path
	if _, err := baseFindings(repo, "HEAD~1", "HEAD", "c", ren); err == nil {
		t.Error("baseFindings swallows the failed listing of the old directory")
	}
}
