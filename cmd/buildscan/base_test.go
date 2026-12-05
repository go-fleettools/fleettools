package main

import (
	"strings"
	"testing"
)

const badGo = "package a\n\nvar v int = \"not an int\"\n"

// baseWithFinding is a clone whose origin/main already holds a vet finding.
func baseWithFinding(t *testing.T) string {
	t.Helper()
	dir := newClone(t, true)
	commit(t, dir, "bad.go", badGo)
	git(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
	return dir
}

func TestBaseFindingWithACleanDiffRecordsAPass(t *testing.T) {
	dir := baseWithFinding(t)
	commit(t, dir, "x_windows.go", "package a\n")
	msg := vetRun(t, dir)
	if !strings.Contains(msg, "inherited from base") || !strings.Contains(msg, "recorded a vet pass") {
		t.Fatalf("inherited finding blocked the pass or was silent: %q", msg)
	}
	if d := decide(pushOf(dir)); d.deny {
		t.Fatalf("refused after a pass: %+v", d)
	}
	tree := git(t, dir, "rev-parse", "HEAD^{tree}")
	r, ok, err := lookupRecord(tree)
	if err != nil || !ok || len(r.Inherited) == 0 {
		t.Fatalf("record does not name what it inherited: %+v %v %v", r, ok, err)
	}
}

func TestADiffThatAddsAFindingIsRefused(t *testing.T) {
	dir := baseWithFinding(t)
	// Another package: vet stops at a package's first type error, so a second
	// error in the same one would never be printed.
	commit(t, dir, "sub/worse.go", "package sub\n\nvar w string = 1\n")
	msg := vetRun(t, dir)
	if strings.Contains(msg, "recorded a vet pass") {
		t.Fatalf("an added finding was recorded: %q", msg)
	}
	commit(t, dir, "x_windows.go", "package a\n")
	if d := decide(pushOf(dir)); !d.deny {
		t.Fatalf("vouched: %+v", d)
	}
}

func TestAnUnreadableBaseKeepsTheRefusal(t *testing.T) {
	dir := baseWithFinding(t)
	commit(t, dir, "x_windows.go", "package a\n")
	git(t, dir, "update-ref", "-d", "refs/remotes/origin/main")
	msg := vetRun(t, dir)
	if strings.Contains(msg, "recorded a vet pass") || !strings.Contains(msg, "base tree cannot be judged") {
		t.Fatalf("unreadable base: %q", msg)
	}
}

func TestABaseThatCannotBeVettedKeepsTheFinding(t *testing.T) {
	old := vetBase
	defer func() { vetBase = old }()
	vetBase = func(finding, string) []vetFailure { return nil }
	dir := baseWithFinding(t)
	commit(t, dir, "x_windows.go", "package a\n")
	if msg := vetRun(t, dir); strings.Contains(msg, "recorded a vet pass") {
		t.Fatalf("a base with no finding vouched for a finding: %q", msg)
	}
}

// A package none of whose files belong to the configuration is not a broken build
// (cmd/go's NoGoError); a real error beside it still is.
func TestAPackageWithNoFileForTheConfigurationIsNotAFailure(t *testing.T) {
	// A clean base: were the NoGoError a finding, it would be an ADDED one, not
	// inherited, and refuse.
	old := vetBase
	defer func() { vetBase = old }()
	vetBase = func(finding, string) []vetFailure { return nil }
	dir := newClone(t, false)
	write(t, dir, ".github/workflows/ci.yml",
		"jobs:\n  test:\n    runs-on: ubuntu-latest\n    steps:\n      - run: go vet ./ ./sub\n")
	write(t, dir, "sub/x_windows.go", "package sub\n")
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "ci")
	git(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
	commit(t, dir, "y_windows.go", "package a\n")
	if msg := vetRun(t, dir); !strings.Contains(msg, "recorded a vet pass") {
		t.Fatalf("NoGoError counted as a failure: %q", msg)
	}
}

// Several NoGoError packages in one configuration beside a real error in another
// package: the real error still refuses.
func TestNoGoErrorsDoNotHideARealOne(t *testing.T) {
	dir := newClone(t, false)
	write(t, dir, ".github/workflows/ci.yml",
		"jobs:\n  test:\n    runs-on: ubuntu-latest\n    steps:\n      - run: go vet ./ ./sub ./sub2 ./bad\n")
	write(t, dir, "sub/x_windows.go", "package sub\n")
	write(t, dir, "sub2/x_windows.go", "package sub2\n")
	write(t, dir, "bad/b.go", "package bad\n\nvar v int = \"x\"\n")
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "ci")
	git(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
	commit(t, dir, "y_windows.go", "package a\n")
	// the base holds the same real error: it must be SEEN (and named inherited),
	// not skipped along with the NoGo lines.
	msg := vetRun(t, dir)
	if !strings.Contains(msg, "inherited from base") {
		t.Fatalf("a real error was hidden by NoGo lines: %q", msg)
	}
	// An added real error (not in the base) must refuse outright.
	dir2 := newClone(t, false)
	write(t, dir2, ".github/workflows/ci.yml",
		"jobs:\n  test:\n    runs-on: ubuntu-latest\n    steps:\n      - run: go vet ./ ./sub ./sub2 ./bad\n")
	write(t, dir2, "sub/x_windows.go", "package sub\n")
	write(t, dir2, "sub2/x_windows.go", "package sub2\n")
	write(t, dir2, "bad/b.go", "package bad\n")
	git(t, dir2, "add", "-A")
	git(t, dir2, "commit", "-q", "-m", "ci")
	git(t, dir2, "update-ref", "refs/remotes/origin/main", "HEAD")
	commit(t, dir2, "bad/b.go", "package bad\n\nvar v int = \"x\"\n")
	if msg := vetRun(t, dir2); strings.Contains(msg, "recorded a vet pass") {
		t.Fatalf("an added real error beside NoGo lines was recorded: %q", msg)
	}
}

func TestNoGoOnly(t *testing.T) {
	ng := "# p\npackage p: build constraints exclude all Go files in /x\n"
	for out, want := range map[string]bool{
		ng: true,
		ng + "package q: build constraints exclude all Go files in /y\n": true,
		ng + "./a.go:3:1: syntax error\n":                                false,
		"./a.go:3:1: syntax error\n":                                     false,
		"":                                                               false,
	} {
		if got := noGoOnly(out); got != want {
			t.Errorf("noGoOnly(%q) = %v", out, got)
		}
	}
}

func TestSplitInheritedComparesByConfigModuleAndMessage(t *testing.T) {
	c1 := config{goos: "linux", goarch: "amd64"}
	c2 := config{goos: "linux", goarch: "arm64"}
	mk := func(c config, m, line string) vetFailure { return vetFailure{cfg: c, module: m, line: line} }
	base := []vetFailure{mk(c1, ".", "/b/a.go:1: boom"), mk(c1, "sub", "/b/a.go:1: boom")}
	cur := []vetFailure{
		mk(c1, ".", "/c/a.go:1: boom"),   // same: inherited
		mk(c2, ".", "/c/a.go:1: boom"),   // other configuration
		mk(c1, "sub", "/c/a.go:2: boom"), // other message
		mk(c1, "other", "/c/a.go:1: boom"),
	}
	added, inh := splitInherited(cur, base, "/c", "/b")
	if len(inh) != 1 || len(added) != 3 {
		t.Fatalf("added %d inherited %d", len(added), len(inh))
	}
}
