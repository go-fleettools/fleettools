package main

import (
	"errors"
	"go/ast"
	"go/parser"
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
		// Fail closed (ruling on #566 round 1): no build constraint, no package
		// boundary and no import path shelters a change of Go code.
		{"a new file the build leaves out", true, func(d string) { write(t, d, "sub/n_windows.go", "package sub\n") }},
		{"a new file under a tool tag", true, func(d string) {
			write(t, d, "sub/n.go", "//go:build amd64.v1 || arm64.v8.0\n\npackage sub\n")
		}},
		{"code of an importer", true, func(d string) {
			write(t, d, "imp/i.go", "package imp\n\nimport \"example.test/sub\"\n\nvar X = sub.F() + 1\n")
		}},
		{"an unrelated package", true, func(d string) { write(t, d, "other/o.go", "package other\n\nvar Y = 2\n") }},
		{"a file embedded, or any file that is not prose", true, func(d string) { write(t, d, "sub/data.json", "{}\n") }},
		{"a vendored file", true, func(d string) { write(t, d, "vendor/m/v.txt", "x\n") }},
		{"a workflow", false, func(d string) { write(t, d, ".github/workflows/x.yml", "x: 1\n") }},
		// The raw diff is read by record, whatever the names look like.
		{"a doc named with spaces", false, func(d string) { write(t, d, "my notes.md", "x\n") }},
		{"a doc named like a raw record", false, func(d string) {
			write(t, d, ":100644 100644 aaaaaaa bbbbbbb M.md", "x\n")
		}},
		{"a code file named like a raw record", true, func(d string) {
			write(t, d, ":100644 100644 aaaaaaa bbbbbbb M.go", "package z\n")
		}},
		{"a doc a cgo preamble includes", true, func(d string) {
			write(t, d, "sub/c.go", "package sub\n\n/*\n#include \"t.md\"\n*/\nimport \"C\"\n")
			write(t, d, "sub/t.md", "x\n")
		}},
		{"a line directive in a comment-only change", true, func(d string) {
			write(t, d, "sub/s.go", "package sub\n\n// F is.\nfunc F() int { return /*line other.go:9:1*/ 1 }\n")
		}},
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

// A change anywhere in the repository counts, in or out of the module the finding
// is in (a `replace` may point out of it): only prose is exempt.
func TestTouchedByCountsAChangeOutsideTheModule(t *testing.T) {
	dir := newClone(t, false)
	write(t, dir, "mod/go.mod", "module example.test/mod\n\ngo 1.27\n")
	write(t, dir, "mod/m.go", "package m\n")
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "mod")
	git(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
	base := git(t, dir, "rev-parse", "HEAD")
	v := vetFailure{cfg: linuxAMD64, module: "mod"}
	cs := []complaint{{file: "m.go", msg: "m"}}
	commit(t, dir, "mod/README.md", "x\n")
	if touchedBy(dir, base, v, cs) {
		t.Fatal("a documentation change touched a module")
	}
	commit(t, dir, "elsewhere/x.go", "package x\n\nvar Z = 1\n")
	if !touchedBy(dir, base, v, cs) {
		t.Fatal("Go code outside the module changed and nothing was said")
	}
}

// A complaint that is not about a file of the module, or about one of a module
// nested in it, is never vouched for (opus D1; security S5).
func TestTouchedByRefusesAComplaintOfAFileThatIsNotTheModules(t *testing.T) {
	dir := newClone(t, false)
	write(t, dir, "third/go.mod", "module example.test/dep\n\ngo 1.27\n")
	write(t, dir, "third/d.go", "package dep\n")
	write(t, dir, "m.go", "package m\n")
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "tree")
	git(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
	base := git(t, dir, "rev-parse", "HEAD")
	commit(t, dir, "README.md", "x\n")
	v := vetFailure{cfg: linuxAMD64, module: "."}
	for name, f := range map[string]string{"nested module": "third/d.go", "absent": "gone.go", "a directory": "third"} {
		if !touchedBy(dir, base, v, []complaint{{file: f, msg: "m"}}) {
			t.Errorf("%s: vouched for", name)
		}
	}
	if touchedBy(dir, base, v, []complaint{{file: "m.go", msg: "m"}}) {
		t.Fatal("control: the module's own file is refused")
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
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "x.go", "package a\n\n//go:x\n// plain\n//export F\n// +build x\nvar V int /*go:y*/\n", parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	if got := directives(f); len(got) != 4 {
		t.Errorf("directives = %q", got)
	}
}

// A directive moved to another declaration, into a body, or out of its place in
// the printed tree is a change of code, a plain comment moved is not.
func TestAMovedDirectiveIsNotTheSameCode(t *testing.T) {
	for _, c := range []struct {
		name, a, b string
		want       bool
	}{
		{"moved to a var", "package a\n\n//go:embed x.txt\nvar A string\nvar N int\n", "package a\n\nvar A string\n//go:embed x.txt\nvar N int\n", false},
		{"moved into a body", "package a\n\n//go:noinline\nfunc F() {}\n\nfunc G() {\n}\n", "package a\n\nfunc F() {}\n\nfunc G() {\n\t//go:noinline\n}\n", false},
		{"plain comment edited", "package a\n\n// about A\nvar A string\nvar N int\n", "package a\n\n// about B\nvar A string\nvar N int\n", true},
		{"directive kept in place", "package a\n\n// about F\n//go:noinline\nfunc F() {}\n", "package a\n\n// about F\n//go:noinline\nfunc  F()  {}\n", true},
		{"directive wrapped in a block", "package a\n\n//go:noinline\nfunc F() {}\n", "package a\n\n/*go:noinline*/\nfunc F() {}\n", false},
		{"trailing directive", "package a\n\nfunc F() {}\n", "package a\n\nfunc F() {} //go:noinline\n", false},
		{"build line below the clause", "package a\n\nvar V = 1\n", "package a\n\n//+build x\nvar V = 1\n", false},
		{"raw string import C", "package a\n\n// int x;\nimport `C`\n", "package a\n\n// int y;\nimport `C`\n", false},
		{"escaped import C", "package a\n\n// int x;\nimport \"\\x43\"\n", "package a\n\n// int y;\nimport \"\\x43\"\n", false},
	} {
		if got := sameSemantics([]byte(c.a), []byte(c.b)); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}

// A line directive, whole-line or in the middle of one, changes the file name vet
// prints: a source holding one is never "the same code" as another (security S8).
func TestALineDirectiveIsNeverTheSameCode(t *testing.T) {
	for _, d := range []string{"//line x.go:5:1", "/*line x.go:5:1*/", "/*line :9*/", "//line"} {
		a := "package a\n\nvar V = 1\n"
		b := "package a\n\nvar V = 1 " + d + "\n\n"
		if strings.HasPrefix(d, "//") {
			b = "package a\n\n" + d + "\nvar V = 1\n"
		}
		if sameSemantics([]byte(a), []byte(b)) || sameSemantics([]byte(b), []byte(a)) {
			t.Errorf("%q: a source holding it was vouched for", d)
		}
		if !lineDirective([]byte(b)) {
			t.Errorf("%q: not seen", d)
		}
	}
	if lineDirective([]byte("package a\n// a line\nvar V = 1\n")) {
		t.Error("prose about a line is no directive")
	}
}

func TestTakeAllNeedsEveryComplaintAndUsesUpNothingOtherwise(t *testing.T) {
	two := vetFailure{out: "# p\na.go:1:2: m\na.go:5:6: m\n"}
	key := complaint{pkg: "# p", file: "a.go", msg: "m"}.key()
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

// The identity holds the package of the header (security S5), and a finding with no
// header at all is never inherited (S7), the base's copy included.
func TestTheIdentityHoldsThePackageAndNoHeaderMeansNoInheritance(t *testing.T) {
	mk := func(out string) vetFailure { return vetFailure{cfg: linuxAMD64, module: ".", err: "e", out: out} }
	base := []vetFailure{mk("# example.test/a\nbad.go:5:13: boom\n")}
	for name, cur := range map[string]string{
		"another package, the same file and message": "# example.test/dep\nbad.go:5:13: boom\n",
		"no header": "bad.go:5:13: boom\n",
	} {
		added, inherited := splitInherited([]vetFailure{mk(cur)}, base, "/d", "/b")
		if len(inherited) != 0 || len(added) != 1 {
			t.Errorf("%s: added %v inherited %v", name, added, inherited)
		}
	}
	headerless := []vetFailure{mk("bad.go:5:13: boom\n")}
	added, inherited := splitInherited([]vetFailure{mk("# example.test/a\nbad.go:5:13: boom\n")}, headerless, "/d", "/b")
	if len(inherited) != 0 || len(added) != 1 {
		t.Errorf("a headerless base finding vouched: added %v inherited %v", added, inherited)
	}
	added, inherited = splitInherited([]vetFailure{mk("# example.test/a\nbad.go:7:1: boom\n")}, base, "/d", "/b")
	if len(inherited) != 1 || len(added) != 0 {
		t.Errorf("control: added %v inherited %v", added, inherited)
	}
}

// A file outside the directory vet ran in, or climbing out of it, is no complaint.
func TestAComplaintOutsideTheDirectoryIsNotOne(t *testing.T) {
	for _, line := range []string{"/elsewhere/x.go:1:2: boom", "../x.go:1:2: boom", "/d/../x.go:1:2: boom"} {
		if c, ok := parseComplaintLine(line, "/d"); ok {
			t.Errorf("%q read as %+v", line, c)
		}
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
	commit(t, dir, "NOTES.md", "x\n")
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
	commit(t, dir, "NOTES.md", "x\n")
	if msg := vetRun(t, dir); !strings.Contains(msg, "INHERITED, not judged") {
		t.Fatalf("%q", msg)
	}
}
