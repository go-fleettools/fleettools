package main

import (
	"errors"
	"go/ast"
	"go/token"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

var linuxAMD64 = config{goos: "linux", goarch: "amd64"}

// touchCase commits a base with a broken package sub, a package imp importing it
// and an unrelated one, then the change, and asks touchedBy about a complaint in
// sub/s.go.
func touchCase(t *testing.T, change func(dir string)) bool {
	t.Helper()
	dir := newClone(t, false)
	write(t, dir, "sub/s.go", "package sub\n\n// F is.\nfunc F() int { return 1 }\n")
	write(t, dir, "imp/i.go", "package imp\n\nimport \"example.test/sub\"\n\nvar X = sub.F()\n")
	write(t, dir, "other/o.go", "package other\n\nvar Y = 1\n")
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "tree")
	git(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
	base := git(t, dir, "rev-parse", "HEAD")
	change(dir)
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "change")
	v := vetFailure{cfg: linuxAMD64, module: "."}
	return touchedBy(dir, base, v, []complaint{{file: "sub/s.go", msg: "m"}})
}

func TestTouchedBy(t *testing.T) {
	for _, c := range []struct {
		name   string
		want   bool
		change func(dir string)
	}{
		{"nothing relevant", false, func(d string) { write(t, d, "README.md", "x\n") }},
		{"go.mod", true, func(d string) { write(t, d, "go.mod", "module example.test\n\ngo 1.27\n\n// c\n") }},
		{"go.sum", true, func(d string) { write(t, d, "go.sum", "\n") }},
		{"go.work", true, func(d string) { write(t, d, "go.work", "go 1.27\n") }},
		{"go.work.sum", true, func(d string) { write(t, d, "go.work.sum", "\n") }},
		{"a native file", true, func(d string) { write(t, d, "sub/f.s", "\n") }},
		{"a comment in the broken file", false, func(d string) {
			write(t, d, "sub/s.go", "package sub\n\n// F is changed.\nfunc F() int { return 1 }\n")
		}},
		{"spacing of the broken file", false, func(d string) {
			write(t, d, "sub/s.go", "package sub\n\n\n\n// F is.\nfunc  F()  int  { return  1 }\n")
		}},
		{"a line break inside a body (conservative)", true, func(d string) {
			write(t, d, "sub/s.go", "package sub\n\n// F is.\nfunc F() int {\n\treturn 1\n}\n")
		}},
		{"code in the broken file", true, func(d string) {
			write(t, d, "sub/s.go", "package sub\n\n// F is.\nfunc F() int { return 2 }\n")
		}},
		{"a new file in the broken package", true, func(d string) { write(t, d, "sub/n.go", "package sub\n") }},
		{"a new empty file the build takes", true, func(d string) { write(t, d, "sub/n.go", "") }},
		{"a new file the build leaves out", false, func(d string) { write(t, d, "sub/n_windows.go", "package sub\n") }},
		{"code of an importer", true, func(d string) {
			write(t, d, "imp/i.go", "package imp\n\nimport \"example.test/sub\"\n\nvar X = sub.F() + 1\n")
		}},
		{"an unrelated package", false, func(d string) { write(t, d, "other/o.go", "package other\n\nvar Y = 2\n") }},
		{"a build constraint added", true, func(d string) {
			write(t, d, "sub/s.go", "//go:build ignore\n\npackage sub\n\n// F is.\nfunc F() int { return 1 }\n")
		}},
		{"a directive added", true, func(d string) {
			write(t, d, "sub/s.go", "package sub\n\n// F is.\n//go:noinline\nfunc F() int { return 1 }\n")
		}},
		{"a file that cannot be parsed", true, func(d string) { write(t, d, "other/o.go", "garbage\n") }},
		{"a deleted file of the package", true, func(d string) {
			if err := os.Remove(filepath.Join(d, "sub/s.go")); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		if got := touchCase(t, c.change); got != c.want {
			t.Errorf("%s: touchedBy = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestTouchedByAnUnreadableDiffSaysYes(t *testing.T) {
	if !touchedBy(t.TempDir(), "0123456789012345678901234567890123456789", vetFailure{module: "."}, nil) {
		t.Fatal("a diff that cannot be read vouched")
	}
}

func TestTouchedByOtherModuleIgnoresChangesOutsideIt(t *testing.T) {
	dir := newClone(t, false)
	git(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
	base := git(t, dir, "rev-parse", "HEAD")
	commit(t, dir, "elsewhere/x.go", "package x\n\nvar Z = 1\n")
	write(t, dir, "mod/go.mod", "module example.test/mod\n\ngo 1.27\n")
	write(t, dir, "mod/m.go", "package m\n")
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "mod")
	v := vetFailure{cfg: linuxAMD64, module: "mod"}
	// mod/go.mod is the module's own: touched.
	if !touchedBy(dir, base, v, []complaint{{file: "m.go", msg: "m"}}) {
		t.Fatal("the module's own go.mod changed and nothing was said")
	}
	base2 := git(t, dir, "rev-parse", "HEAD")
	commit(t, dir, "elsewhere/y.go", "package x\n\nvar W = 1\n")
	if touchedBy(dir, base2, v, []complaint{{file: "m.go", msg: "m"}}) {
		t.Fatal("a change outside the module touched it")
	}
}

// No Go file changed: the module's sources are not even read, so a module with no
// go.mod to read is not a reason to say "touched".
func TestTouchedByNeedsNoImportGraphWhenNoGoFileChanged(t *testing.T) {
	dir := newClone(t, false)
	git(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
	base := git(t, dir, "rev-parse", "HEAD")
	commit(t, dir, "mod/README.md", "x\n")
	v := vetFailure{cfg: linuxAMD64, module: "mod"}
	if touchedBy(dir, base, v, []complaint{{file: "m.go", msg: "m"}}) {
		t.Fatal("a documentation change touched a module")
	}
}

func TestImportersOfSkipsNestedModulesAndSaysNoToAnUnreadableDirectory(t *testing.T) {
	d := t.TempDir()
	write(t, d, "go.mod", "module m.test\n")
	write(t, d, "b/b.go", "package b\n\nvar X = 1\n")
	write(t, d, "nested/go.mod", "module m.test/nested\n")
	write(t, d, "nested/n.go", "package n\n\nimport \"m.test/b\"\n\nvar _ = b.X\n")
	reach, ok := importersOf(d, map[string]bool{"b": true})
	if !ok || reach["nested"] {
		t.Fatalf("another module's package counted as an importer: %v %v", reach, ok)
	}
	locked := filepath.Join(d, "locked")
	write(t, d, "locked/l.go", "package l\n")
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(locked, 0o755)
	if _, err := os.ReadDir(locked); err == nil {
		t.Skip("directory permissions are not enforced here (running as root?)")
	}
	if _, ok := importersOf(d, nil); ok {
		t.Fatal("a directory that cannot be read was skipped")
	}
}

func TestImportersOfNeedsAReadableModule(t *testing.T) {
	if _, ok := importersOf(t.TempDir(), nil); ok {
		t.Fatal("a directory with no go.mod answered")
	}
	d := t.TempDir()
	write(t, d, "go.mod", "module m.test\n")
	write(t, d, "a.go", "package a\n\nimport \"m.test/b\"\n\nvar _ = b.X\n")
	write(t, d, "b/b.go", "package b\n\nvar X = 1\n")
	write(t, d, "c/c.go", "package c\n\nimport \"m.test\"\n\nvar _ = a.X\n")
	write(t, d, "vendor/v/v.go", "package v\n\nimport \"m.test/b\"\n")
	write(t, d, "d/d.go", "package d\n")
	reach, ok := importersOf(d, map[string]bool{"b": true})
	if !ok || !reach["b"] || !reach["."] || !reach["c"] || reach["d"] || reach["vendor/v"] {
		t.Fatalf("%v %v", reach, ok)
	}
	write(t, d, "d/bad.go", "not go\n")
	if _, ok := importersOf(d, nil); ok {
		t.Fatal("a file that cannot be parsed was skipped")
	}
}

func TestSameSemantics(t *testing.T) {
	for _, c := range []struct {
		name, a, b string
		want       bool
	}{
		{"identical", "package a\n", "package a\n", true},
		{"identical but unparseable", "garbage\n", "garbage\n", true},
		{"comment", "package a\n// x\nvar V = 1\n", "package a\n// y\nvar V = 1\n", true},
		{"layout", "package a\nvar V = 1\n", "package a\n\nvar  V  =  1\n", true},
		{"code", "package a\nvar V = 1\n", "package a\nvar V = 2\n", false},
		{"directive", "package a\n//go:noinline\nfunc F() {}\n", "package a\n//go:norace\nfunc F() {}\n", false},
		{"cgo preamble", "package a\n\n// int x;\nimport \"C\"\n", "package a\n\n// int y;\nimport \"C\"\n", false},
		{"unparseable", "garbage\n", "other garbage\n", false},
	} {
		if got := sameSemantics([]byte(c.a), []byte(c.b)); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
	if got := directives([]byte("a\n\t//go:x\n// plain\n//line a.go:1\n//export F\n// +build x\n/*line b.go:1*/\n")); len(got) != 5 {
		t.Errorf("directives = %q", got)
	}
}

func TestInBuild(t *testing.T) {
	for _, c := range []struct {
		name, file, src string
		cfg             config
		want            bool
	}{
		{"plain", "a.go", "package a\n", linuxAMD64, true},
		{"other os suffix", "a_windows.go", "package a\n", linuxAMD64, false},
		{"own os suffix", "a_linux.go", "package a\n", linuxAMD64, true},
		{"constraint out", "a.go", "//go:build windows\n\npackage a\n", linuxAMD64, false},
		{"constraint in", "a.go", "//go:build linux\n\npackage a\n", linuxAMD64, true},
		{"tag", "a.go", "//go:build foo\n\npackage a\n", config{goos: "linux", goarch: "amd64", tags: []string{"foo"}}, true},
		{"tag absent", "a.go", "//go:build foo\n\npackage a\n", linuxAMD64, false},
		{"cgo only", "a.go", "//go:build cgo\n\npackage a\n", linuxAMD64, true},
	} {
		if got := inBuild(c.cfg, c.file, []byte(c.src)); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}

func TestTakeAllNeedsEveryComplaintAndUsesUpNothingOtherwise(t *testing.T) {
	two := vetFailure{out: "# p\na.go:1:2: m\na.go:5:6: m\n"}
	key := complaint{file: "a.go", msg: "m"}.key()
	if _, ok := takeAll(nil, two, "/d"); ok {
		t.Fatal("an empty base vouched")
	}
	one := map[string]int{key: 1}
	if rest, ok := takeAll(one, two, "/d"); ok || one[key] != 1 || rest[key] != 1 {
		t.Fatalf("one copy on the base vouched for two, or was used up: %v %v", one, rest)
	}
	both := map[string]int{key: 2}
	if rest, ok := takeAll(both, two, "/d"); !ok || rest[key] != 0 || both[key] != 2 {
		t.Fatalf("two copies did not vouch for two, or were not used up: %v", rest)
	}
	if _, ok := takeAll(map[string]int{key: 5}, vetFailure{out: "exec error\n"}, "/d"); ok {
		t.Fatal("an unparseable output was inherited")
	}
}

// A failure with no complaint line in its output (the old allErrLines fell back to
// the error's own text there, and two such failures compared equal) is never
// inherited, even when the base has the very same one.
func TestAFailureWithoutAComplaintLineIsNeverInherited(t *testing.T) {
	silent := vetFailure{cfg: linuxAMD64, module: ".", err: "exit status 2", out: ""}
	added, inherited := splitInherited([]vetFailure{silent}, []vetFailure{silent}, "/d", "/b")
	if len(inherited) != 0 || len(added) != 1 {
		t.Fatalf("added %v inherited %v", added, inherited)
	}
}

func TestModulePath(t *testing.T) {
	d := t.TempDir()
	if _, err := modulePath(d); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("no go.mod: %v", err)
	}
	write(t, d, "go.mod", "// c\nmodule \"quoted.test/m\"\n\ngo 1.27\n")
	if got, err := modulePath(d); got != "quoted.test/m" || err != nil {
		t.Fatalf("%q %v", got, err)
	}
	write(t, d, "go.mod", "go 1.27\n")
	if _, err := modulePath(d); !errors.Is(err, errNoModuleLine) {
		t.Fatalf("no module line: %v", err)
	}
	write(t, d, "go.mod", "module \"\"\n")
	if _, err := modulePath(d); !errors.Is(err, errNoModuleLine) {
		t.Fatalf("an empty module path: %v", err)
	}
	write(t, d, "go.mod", "module\nmodulex wrong.test\nmodule real.test\n")
	if got, _ := modulePath(d); got != "real.test" {
		t.Fatalf("a bare or longer keyword was taken for the module line: %q", got)
	}
}

// ---- the base worktrees -----------------------------------------------------------

func TestSweepStaleRemovesOnlyOldBaseDirectories(t *testing.T) {
	dir := newClone(t, false)
	parent := t.TempDir()
	old := time.Now().Add(-3 * time.Hour)
	for _, n := range []string{"base-old", "base-new", "other-old"} {
		write(t, parent, n+"/f", "x\n")
	}
	write(t, parent, "base-file", "x\n")
	for _, n := range []string{"base-old", "other-old", "base-file"} {
		if err := os.Chtimes(filepath.Join(parent, n), old, old); err != nil {
			t.Fatal(err)
		}
	}
	sweepStale(dir, parent, time.Now())
	for n, want := range map[string]bool{"base-old": false, "base-new": true, "other-old": true, "base-file": true} {
		_, err := os.Stat(filepath.Join(parent, n))
		if (err == nil) != want {
			t.Errorf("%s present=%v, want %v", n, err == nil, want)
		}
	}
	if err := sweepStale(dir, parent, time.Now()); err != nil {
		t.Fatalf("a readable parent: %v", err)
	}
	if err := sweepStale(dir, filepath.Join(parent, "absent"), time.Now()); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a parent that cannot be listed said %v", err)
	}
}

// The three calls that cannot fail on a source that parsed are replaced, to hold
// the refusal that follows each.
func TestTheRefusalsAfterCallsThatCannotFail(t *testing.T) {
	boomErr := errors.New("boom")
	a, b := []byte("package a\nvar V = 1\n"), []byte("package a\n\nvar  V  =  1\n")
	if !sameSemantics(a, b) {
		t.Fatal("control: same code, other layout")
	}
	old := printFile
	printFile = func(io.Writer, *token.FileSet, *ast.File) error { return boomErr }
	same := sameSemantics(a, b)
	printFile = old
	if same {
		t.Fatal("a source that could not be printed was vouched for")
	}

	d := t.TempDir()
	write(t, d, "go.mod", "module m.test\n")
	write(t, d, "a/a.go", "package a\n\nimport \"m.test/b\"\n\nvar _ = b.X\n")
	write(t, d, "b/b.go", "package b\n\nvar X = 1\n")
	if _, ok := importersOf(d, map[string]bool{"b": true}); !ok {
		t.Fatal("control: a readable module")
	}
	oldRel := relPath
	relPath = func(string, string) (string, error) { return "", boomErr }
	_, okRel := importersOf(d, nil)
	relPath = oldRel
	if okRel {
		t.Fatal("a path that could not be made relative was skipped")
	}
	oldUnq := unquote
	unquote = func(string) (string, error) { return "", boomErr }
	_, okUnq := importersOf(d, nil)
	unquote = oldUnq
	if okUnq {
		t.Fatal("an import that could not be unquoted was skipped")
	}
}

// Without the refusals a line that is no complaint is read as one and the base
// vouches for an empty complaint: both are asserted, none left to a crash.
func TestParseComplaintLineAndTheUseUpGuard(t *testing.T) {
	if c, ok := parseComplaintLine("not a complaint", "/d"); ok || c != (complaint{}) {
		t.Fatalf("%+v %v", c, ok)
	}
	if c, ok := parseComplaintLine("vet: /d/sub/a.go:1:2: boom in /d", "/d"); !ok || c.file != "sub/a.go" || c.msg != "boom in <dir>" {
		t.Fatalf("%+v %v", c, ok)
	}
	if cs, ok := parseComplaints("# p\nnot a complaint\n", "/d"); ok || cs != nil {
		t.Fatalf("%+v %v", cs, ok)
	}
	if cs, ok := parseComplaints("a.go:1:2: before any header\n", "/d"); ok || cs != nil {
		t.Fatalf("%+v %v", cs, ok)
	}
	// An exhausted count is refused without a crash on a nil map.
	if _, ok := takeAll(nil, vetFailure{out: "# p\na.go:1:2: m\n"}, "/d"); ok {
		t.Fatal("an empty base vouched")
	}
}

func TestSweepStaleUnregistersAKilledRunsWorktree(t *testing.T) {
	dir := newClone(t, false)
	parent := t.TempDir()
	wt := filepath.Join(parent, "base-dead")
	git(t, dir, "worktree", "add", "--detach", wt)
	old := time.Now().Add(-3 * time.Hour)
	if err := os.Chtimes(wt, old, old); err != nil {
		t.Fatal(err)
	}
	sweepStale(dir, parent, time.Now())
	if _, err := os.Stat(filepath.Join(dir, ".git", "worktrees", "base-dead")); err == nil {
		t.Fatal("the registration of the dead worktree is still there")
	}
	if _, err := os.Stat(wt); err == nil {
		t.Fatal("the dead worktree is still there")
	}
}

// Another session's worktree whose directory is momentarily away must keep its
// registration: a repository-wide `git worktree prune` would drop it.
func TestJudgingTheBaseDoesNotPruneOtherWorktrees(t *testing.T) {
	dir := aDiffOnABase(t)
	homeAt(t, t.TempDir())
	other := filepath.Join(t.TempDir(), "wt-other")
	git(t, dir, "worktree", "add", "--detach", other)
	away := other + "-away"
	if err := os.Rename(other, away); err != nil {
		t.Fatal(err)
	}
	judged(t, dir, []vetFailure{boom})
	if _, err := os.Stat(filepath.Join(dir, ".git", "worktrees", "wt-other")); err != nil {
		t.Fatalf("another worktree's registration was pruned: %v", err)
	}
}

// The base is vetted under the BASE's configurations: a base whose workflows
// declare none has nothing to inherit from.
func TestABaseWhoseConfigurationsCannotBeReadKeepsTheFindings(t *testing.T) {
	dir := newClone(t, false) // no workflow on the base
	// A workflow that is a dangling link cannot be read: scan of the base errors.
	if err := os.MkdirAll(filepath.Join(dir, ".github", "workflows"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("nowhere.yml", filepath.Join(dir, ".github", "workflows", "ci.yml")); err != nil {
		t.Skip("symlinks unavailable: " + err.Error())
	}
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "ci")
	git(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
	if err := os.Remove(filepath.Join(dir, ".github", "workflows", "ci.yml")); err != nil {
		t.Fatal(err)
	}
	write(t, dir, ".github/workflows/ci.yml", ciYML)
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "x")
	homeAt(t, t.TempDir())
	f, msg, _, _ := judged(t, dir, []vetFailure{boom})
	if len(f.vetFail) != 1 || len(f.inherited) != 0 {
		t.Fatalf("%+v %q", f, msg)
	}
	if !strings.Contains(msg, "configurations of the base tree cannot be read") {
		t.Fatalf("no reason given: %q", msg)
	}
}

func TestAnInheritedConfigurationIsNotFiledAsPassed(t *testing.T) {
	dir := baseWithFinding(t)
	commit(t, dir, "x_windows.go", "package a\n")
	vetRun(t, dir)
	tree := git(t, dir, "rev-parse", "HEAD^{tree}")
	r, ok, err := lookupRecord(tree)
	if err != nil || !ok {
		t.Fatalf("%v %v", ok, err)
	}
	f, err := scan(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if r.Base != git(t, dir, "rev-parse", "origin/main") {
		t.Fatalf("record base %q", r.Base)
	}
	for _, c := range f.configs {
		if c.goos == "linux" && c.goarch == "amd64" && slices.Contains(r.Configs, c.key()) {
			t.Fatalf("the inherited configuration %s is filed as passed: %v", c.key(), r.Configs)
		}
	}
	if len(r.Inherited) == 0 {
		t.Fatalf("%+v", r)
	}
}

func TestAMessageWithInheritedFindingsSaysNotJudged(t *testing.T) {
	dir := baseWithFinding(t)
	commit(t, dir, "x_windows.go", "package a\n")
	if msg := vetRun(t, dir); !strings.Contains(msg, "INHERITED, not judged") {
		t.Fatalf("%q", msg)
	}
}
