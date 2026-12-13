package main

import (
	"os"
	"path/filepath"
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
	commit(t, dir, "NOTES.md", "x\n")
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
	commit(t, dir, "NOTES.md", "x\n")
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
	commit(t, dir, "NOTES.md", "x\n")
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
	commit(t, dir, "NOTES.md", "x\n")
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
	commit(t, dir, "NOTES.md", "x\n")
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
	mk := func(c config, m, msg string) vetFailure {
		return vetFailure{cfg: c, module: m, out: "# p\nvet: " + msg + "\n"}
	}
	base := []vetFailure{mk(c1, ".", "/b/a.go:1:2: boom"), mk(c1, "sub", "/b/a.go:1:2: boom")}
	cur := []vetFailure{
		mk(c1, ".", "/c/a.go:9:9: boom"),   // same file and message, another line: inherited
		mk(c2, ".", "/c/a.go:1:2: boom"),   // other configuration
		mk(c1, "sub", "/c/a.go:2:2: bang"), // other message
		mk(c1, "other", "/c/a.go:1:2: boom"),
		mk(c1, "sub", "/c/b.go:1:2: boom"), // other file
	}
	added, inh := splitInherited(cur, base, "/c", "/b")
	if len(inh) != 1 || len(added) != 4 {
		t.Fatalf("added %d inherited %d", len(added), len(inh))
	}
}

// The complaints are a multiset: N of them behind N-1 in the base is an addition.
func TestSplitInheritedCountsComplaintsAsAMultiset(t *testing.T) {
	c := config{goos: "linux", goarch: "amd64"}
	one := vetFailure{cfg: c, module: ".", out: "# p\nvet: /b/a.go:1:2: boom\n"}
	two := vetFailure{cfg: c, module: ".", out: "# p\n/c/a.go:1:2: boom\n/c/a.go:5:2: boom\n"}
	added, inh := splitInherited([]vetFailure{two}, []vetFailure{one}, "/c", "/b")
	if len(inh) != 0 || len(added) != 1 {
		t.Fatalf("two complaints inherited from one: added %d inherited %d", len(added), len(inh))
	}
	added, inh = splitInherited([]vetFailure{one}, []vetFailure{two}, "/b", "/c")
	if len(inh) != 1 || len(added) != 0 {
		t.Fatalf("one complaint not inherited from two: added %d inherited %d", len(added), len(inh))
	}
}

// Only a "file:line:col: message" under a "# pkg" header is a complaint; a load
// error, an exec error or a "go:" line is never inheritable.
func TestParseComplaints(t *testing.T) {
	got, ok := parseComplaints("# p\nvet: /d/sub/a.go:1:2: boom\n./t.go:7:13: bang\n", "/d")
	if !ok || len(got) != 2 || got[0].file != "sub/a.go" || got[0].msg != "boom" || got[1].file != "t.go" || got[1].msg != "bang" {
		t.Fatalf("%+v %v", got, ok)
	}
	for _, out := range []string{
		"",
		"# p\n",
		"a.go:1:2: no header\n",
		"# p\nvet: a.go:1:2: boom\ngo: something else\n",
		"# p\nexec: \"go\": executable file not found\n",
		"m.go:3:8: no required module provides package x\n\tgo get x\n",
	} {
		if _, ok := parseComplaints(out, "/d"); ok {
			t.Errorf("inheritable: %q", out)
		}
	}
}

// ---- judgeAgainstBase, one guard at a time ----------------------------------

var boom = vetFailure{cfg: config{goos: "linux", goarch: "amd64"}, module: ".", err: "boom", out: "# p\nvet: a.go:1:2: boom\n"}

// judged runs judgeAgainstBase on dir with the findings, counting the calls vetBase
// gets and the tree it was handed.
func judged(t *testing.T, dir string, fails []vetFailure) (f finding, stderr string, calls int, tree string) {
	t.Helper()
	old := vetBase
	defer func() { vetBase = old }()
	vetBase = func(_ finding, d string) []vetFailure { calls++; tree = d; return nil }
	var b strings.Builder
	f = judgeAgainstBase(&b, dir, finding{vetFail: fails})
	return f, b.String(), calls, tree
}

// aDiffOnABase is a clean clone whose HEAD is one commit past origin/main.
func aDiffOnABase(t *testing.T) string {
	t.Helper()
	dir := newClone(t, true)
	commit(t, dir, "NOTES.md", "x\n")
	return dir
}

// homeAt points the user config directory at a place under root.
func homeAt(t *testing.T, root string) {
	t.Helper()
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "xdg"))
}

func TestShortCutsAtTwelve(t *testing.T) {
	for in, want := range map[string]string{
		"": "", "abc": "abc", "123456789012": "123456789012",
		"1234567890123": "123456789012", "123456789012345678": "123456789012",
	} {
		if got := short(in); got != want {
			t.Errorf("short(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNoFindingMeansTheBaseIsNeverTouched(t *testing.T) {
	dir := aDiffOnABase(t)
	f, msg, calls, _ := judged(t, dir, nil)
	if calls != 0 || msg != "" || len(f.vetFail) != 0 || len(f.inherited) != 0 {
		t.Fatalf("calls %d msg %q f %+v", calls, msg, f)
	}
}

func TestADirtyTreeKeepsTheFindingsWithoutTouchingTheBase(t *testing.T) {
	dir := aDiffOnABase(t)
	write(t, dir, "untracked.txt", "x\n")
	f, msg, calls, _ := judged(t, dir, []vetFailure{boom})
	if calls != 0 || msg != "" || len(f.vetFail) != 1 {
		t.Fatalf("calls %d msg %q f %+v", calls, msg, f)
	}
}

func TestADirectoryThatIsNotARepositoryKeepsTheFindingsInSilence(t *testing.T) {
	f, msg, calls, _ := judged(t, t.TempDir(), []vetFailure{boom})
	if calls != 0 || msg != "" || len(f.vetFail) != 1 {
		t.Fatalf("calls %d msg %q f %+v", calls, msg, f)
	}
}

func TestAHeadThatIsTheBaseHasNothingToInherit(t *testing.T) {
	dir := newClone(t, true) // HEAD == origin/main
	f, msg, calls, _ := judged(t, dir, []vetFailure{boom})
	if calls != 0 || msg != "" || len(f.vetFail) != 1 || len(f.inherited) != 0 {
		t.Fatalf("calls %d msg %q f %+v", calls, msg, f)
	}
}

func TestNoConfigDirectoryKeepsTheFindingsAndSaysWhy(t *testing.T) {
	dir := aDiffOnABase(t)
	t.Setenv("HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	f, msg, calls, _ := judged(t, dir, []vetFailure{boom})
	if calls != 0 || len(f.vetFail) != 1 || !strings.Contains(msg, "findings kept: no place for the base tree: ") ||
		!strings.Contains(msg, "HOME") {
		t.Fatalf("calls %d msg %q", calls, msg)
	}
}

func TestAConfigDirectoryThatCannotBeCreatedKeepsTheFindingsAndSaysWhy(t *testing.T) {
	dir := aDiffOnABase(t)
	root := t.TempDir()
	// a FILE where a directory is needed: HOME/Library on macOS, XDG elsewhere
	write(t, root, "Library", "file\n")
	write(t, root, "xdg", "file\n")
	homeAt(t, root)
	f, msg, calls, _ := judged(t, dir, []vetFailure{boom})
	if calls != 0 || len(f.vetFail) != 1 || !strings.Contains(msg, "findings kept: no place for the base tree: ") ||
		!strings.Contains(msg, "not a directory") {
		t.Fatalf("calls %d msg %q", calls, msg)
	}
}

func TestAnUnwritableParentKeepsTheFindingsAndSaysWhy(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes anywhere")
	}
	dir := aDiffOnABase(t)
	homeAt(t, t.TempDir())
	cfg, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	parent := filepath.Join(cfg, "buildscan", "base")
	if err := os.MkdirAll(parent, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(parent, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(parent, 0o755) })
	f, msg, calls, _ := judged(t, dir, []vetFailure{boom})
	if calls != 0 || len(f.vetFail) != 1 || !strings.Contains(msg, "findings kept: no place for the base tree: ") ||
		!strings.Contains(msg, "permission denied") {
		t.Fatalf("calls %d msg %q", calls, msg)
	}
}

// The parent is ABSENT and its own parent unwritable: it is MkdirAll that fails,
// and says "permission denied"; without that guard MkdirTemp would fail instead,
// with "no such file or directory".
func TestAParentThatCannotBeCreatedKeepsTheFindingsAndSaysWhy(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes anywhere")
	}
	dir := aDiffOnABase(t)
	homeAt(t, t.TempDir())
	cfg, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	bs := filepath.Join(cfg, "buildscan")
	if err := os.MkdirAll(bs, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(bs, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(bs, 0o755) })
	f, msg, calls, _ := judged(t, dir, []vetFailure{boom})
	if calls != 0 || len(f.vetFail) != 1 || !strings.Contains(msg, "findings kept: no place for the base tree: ") ||
		!strings.Contains(msg, "permission denied") || strings.Contains(msg, "no such file") {
		t.Fatalf("calls %d msg %q", calls, msg)
	}
}

func TestABaseThatCannotBeCheckedOutKeepsTheFindingsAndSaysWhy(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes anywhere")
	}
	dir := aDiffOnABase(t)
	homeAt(t, t.TempDir())
	gitDir := filepath.Join(dir, ".git")
	if err := os.Chmod(gitDir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(gitDir, 0o755) })
	f, msg, calls, _ := judged(t, dir, []vetFailure{boom})
	if calls != 0 || len(f.vetFail) != 1 || !strings.Contains(msg, "findings kept: the base tree ") ||
		!strings.Contains(msg, " cannot be read: git worktree add") {
		t.Fatalf("calls %d msg %q", calls, msg)
	}
}

func TestTheBaseIsVettedUnderItsResolvedPathAndLeftNothingBehind(t *testing.T) {
	dir := aDiffOnABase(t)
	real := t.TempDir()
	link := real + "-link"
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(link) })
	homeAt(t, link)
	_, _, calls, tree := judged(t, dir, []vetFailure{boom})
	if calls != 1 {
		t.Fatalf("vetBase called %d times", calls)
	}
	resolved, err := filepath.EvalSymlinks(real)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(tree, resolved) || strings.Contains(tree, "-link") {
		t.Fatalf("the base was vetted under %q, not under the resolved %q", tree, resolved)
	}
	if _, err := os.Stat(tree); err == nil {
		t.Fatalf("base worktree %q was not removed", tree)
	}
}

func TestRelativeReplace(t *testing.T) {
	for _, c := range []struct {
		mod  string
		want bool
	}{
		{"module m\n\nreplace x => ../x\n", true},
		{"module m\n\nreplace x => ./x\n", true},
		{"module m\n\nreplace x => y v1.0.0\n", false},
		{"module m\n", false},
	} {
		d := t.TempDir()
		if err := os.WriteFile(filepath.Join(d, "go.mod"), []byte(c.mod), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := relativeReplace(d); got != c.want {
			t.Errorf("%q: %v", c.mod, got)
		}
	}
	if relativeReplace(t.TempDir()) {
		t.Error("no go.mod reads as a relative replace")
	}
}
