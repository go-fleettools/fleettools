package main

import (
	"bytes"
	"errors"
	"go/ast"
	"go/types"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	cli "github.com/go-fleettools/fleettools/internal/hcli"
	"golang.org/x/tools/go/packages"
)

func drive(args ...string) (int, string, string) {
	var out, errOut bytes.Buffer
	c := RootCmd()
	c.SetOut(&out)
	c.SetErr(&errOut)
	code := cli.Drive(c, args, &out, &errOut)
	return code, out.String(), errOut.String()
}

// sites runs on the testdata and returns the output lines of one kind.
func sites(t *testing.T, kind string) []string {
	t.Helper()
	code, out, errOut := drive("--type", "ref", "--field", "owner", "testdata/shapes")
	if code != 0 {
		t.Fatalf("status %d: %s", code, errOut)
	}
	var got []string
	for _, l := range strings.Split(out, "\n") {
		if f := strings.Fields(l); len(f) > 1 && f[1] == kind {
			got = append(got, l)
		}
	}
	return got
}

func same(t *testing.T, got []string, want ...string) {
	t.Helper()
	if g, w := strings.Join(got, "\n"), strings.Join(want, "\n"); g != w {
		t.Errorf("got:\n%s\nwant:\n%s", g, w)
	}
}

func TestSelectorAssignment(t *testing.T) {
	same(t, sites(t, "assign"),
		`shapes.go:20:2: assign     ref.owner r.owner = "a"`,
		`shapes.go:21:3: assign     ref.owner r.owner += "b"`,
		`shapes.go:22:10: assign     ref.owner r.owner = "c"`,
	)
}

func TestKeyedLiteral(t *testing.T) {
	same(t, sites(t, "keyed"),
		`shapes.go:25:31: keyed      ref.owner <- "k" in ref{}`,
		`shapes.go:33:38: keyed      ref.owner <- "q" in outer{}`,
	)
}

func TestPositionalLiteral(t *testing.T) {
	same(t, sites(t, "positional"),
		`shapes.go:27:41: positional ref.owner <- "p" in ref{}`,
		`shapes.go:29:44: positional ref.owner <- "e" in ref{}`,
	)
}

func TestZeroValue(t *testing.T) {
	same(t, sites(t, "zero"),
		`shapes.go:31:29: zero       ref.owner left zero by ref{}, which omits it`,
		`shapes.go:35:32: zero       ref.owner left zero by outer{}, which omits it`,
		`shapes.go:37:18: zero       ref.owner left zero by result named ref`,
		`shapes.go:38:6: zero       ref.owner left zero by var v ref`,
		`shapes.go:39:7: zero       ref.owner left zero by new(ref)`,
		`shapes.go:40:7: zero       ref.owner left zero by the elements [2]ref{} omits`,
	)
}

const volume = "2 package(s), 2 file(s), 11 composite literal(s)"

func TestWholeOutput(t *testing.T) {
	code, out, errOut := drive("--type", "ref", "--field", "owner", "--must", "positional", "--must", `<- "k"`, "testdata/shapes")
	if code != 0 {
		t.Fatalf("status %d: %s", code, errOut)
	}
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	same(t, lines[len(lines)-2:], "unread: tagged.go (excluded by build constraints)", volume)
	for _, want := range []string{
		`shapes.go:47:9: range      ref.owner r.owner = range []string{…}`,
		`shapes.go:49:9: address    ref.owner &r.owner`,
	} {
		if !strings.Contains(out, want+"\n") {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if len(lines) != 17 {
		t.Errorf("%d lines, want 17:\n%s", len(lines), out)
	}
}

func TestTagsAndTestsFlags(t *testing.T) {
	_, out, errOut := drive("--type", "ref", "--field", "owner", "--tags", "extra", "--tests=false", "testdata/shapes")
	if strings.Contains(out, "unread:") || !strings.Contains(out, `tagged.go:5:23: assign     ref.owner r.owner = "t"`) {
		t.Errorf("tags: %s %s", out, errOut)
	}
	if !strings.Contains(out, "1 package(s), 2 file(s), 11 composite literal(s)\n") {
		t.Errorf("volume: %s", out)
	}
}

func TestIncDec(t *testing.T) {
	_, out, errOut := drive("--type", "count", "--field", "n", "testdata/shapes")
	if !strings.Contains(out, "incdec     count.n c.n++\n") {
		t.Errorf("%s %s", out, errOut)
	}
}

func TestMustAbsentFails(t *testing.T) {
	code, out, errOut := drive("--type", "ref", "--field", "owner", "--must", "positional", "--must", "nowhere", "testdata/shapes")
	if code != 1 || !strings.Contains(errOut, `no site line holds "nowhere"`) {
		t.Errorf("status %d: %s", code, errOut)
	}
	if !strings.Contains(out, volume) {
		t.Errorf("the volume line is printed even then: %s", out)
	}
}

// module writes a throwaway module holding the files given.
func module(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	files["go.mod"] = "module example.test/m\n\ngo 1.24\n"
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func refused(t *testing.T, dir, typ, field, why string) {
	t.Helper()
	code, out, errOut := drive("--type", typ, "--field", field, dir)
	if code != 1 || out != "" || !strings.Contains(errOut, why) {
		t.Errorf("%s: status %d, out %q, err %q", why, code, out, errOut)
	}
}

func TestRefusals(t *testing.T) {
	refused(t, filepath.Join(t.TempDir(), "absent"), "ref", "owner", "no such file")
	refused(t, t.TempDir(), "ref", "owner", "no .go file")
	refused(t, module(t, map[string]string{"a.go": "package m\n\nfunc {"}), "ref", "owner", "can be trusted")
	refused(t, module(t, map[string]string{"a.go": "package m\n\nvar x int = \"\"\n"}), "ref", "owner", "can be trusted")
	refused(t, module(t, map[string]string{"a.go": "//go:build never\n\npackage m\n"}), "ref", "owner", "build constraints exclude all Go files")
	refused(t, "testdata/shapes", "nothing", "owner", "no type nothing")
	refused(t, "testdata/shapes", "ref", "nothing", "declares no field nothing")
	refused(t, "testdata/shapes", "outer", "owner", "name the type that declares it")
	refused(t, module(t, map[string]string{"a.go": "package m\n\ntype n int\n"}), "n", "owner", "not a struct")
	refused(t, module(t, map[string]string{"a.go": "package m\n" + strings.Repeat(" ", maxFileBytes)}), "ref", "owner", "beyond the bounds")
}

func TestSymlinkIsNotFollowed(t *testing.T) {
	outside := module(t, map[string]string{"secret.go": "package m\n"})
	dir := module(t, map[string]string{})
	if err := os.Symlink(filepath.Join(outside, "secret.go"), filepath.Join(dir, "a.go")); err != nil {
		t.Skip(err) // Windows without the privilege.
	}
	refused(t, dir, "ref", "owner", "not a regular file")
}

// A generic type's instances are one declaration, and a cycle through a
// pointer does not hang the walk.
func TestGenericType(t *testing.T) {
	dir := module(t, map[string]string{"a.go": `package m

type box[T any] struct {
	v    T
	next *box[T]
}

type list struct{ head *list }

func f(b *box[int]) {
	b.v = 1
	_ = box[string]{v: "s"}
	var l list
	_ = l
}
`})
	_, out, errOut := drive("--type", "box", "--field", "v", dir)
	same(t, strings.Split(out, "\n"),
		"a.go:11:2: assign     box.v b.v = 1",
		`a.go:12:18: keyed      box.v <- "s" in box[string]{}`,
		"1 package(s), 1 file(s), 1 composite literal(s)",
		"")
	if errOut != "" {
		t.Error(errOut)
	}
}

func TestUsageAndHelp(t *testing.T) {
	for _, args := range [][]string{{"testdata/shapes"}, {"--type", "ref", "testdata/shapes"}, {"--type", "ref", "--field", "owner"}} {
		if code, _, _ := drive(args...); code != 2 {
			t.Errorf("%v: status %d, want 2", args, code)
		}
	}
	if code, out, errOut := drive("--help"); code != 0 || out != "" || !strings.Contains(errOut, "positional") {
		t.Errorf("help: %d %q %q", code, out, errOut)
	}
}

func TestMainExits(t *testing.T) {
	var code int
	oldExit, oldArgs := osExit, os.Args
	defer func() { osExit, os.Args = oldExit, oldArgs }()
	osExit = func(c int) { code = c }
	os.Args = []string{"fieldset"}
	main()
	if code != 2 {
		t.Errorf("status %d, want 2", code)
	}
}

// Sites are ordered by file first, whatever their line numbers.
func TestSitesSortByFileThenLine(t *testing.T) {
	dir := module(t, map[string]string{
		"a.go": "package m\n\ntype ref struct{ owner string }\n\n\n\nfunc a(r *ref) { r.owner = \"a\" }\n",
		"b.go": "package m\n\nfunc b(r *ref) { r.owner = \"b\" }\n",
	})
	_, out, errOut := drive("--type", "ref", "--field", "owner", dir)
	same(t, strings.Split(out, "\n"),
		`a.go:7:18: assign     ref.owner r.owner = "a"`,
		`b.go:3:18: assign     ref.owner r.owner = "b"`,
		"1 package(s), 2 file(s), 0 composite literal(s)",
		"")
	if errOut != "" {
		t.Error(errOut)
	}
}

// The zero value is found through a struct holding the type, and through an
// embedded one whose other field a promoted key sets.
func TestZeroValueNestedAndPromoted(t *testing.T) {
	dir := module(t, map[string]string{"a.go": `package m

type ref struct {
	owner string
	n     int
}

type box struct{ inner ref }

type wrap struct{ ref }

func f() {
	var b box
	_ = b
	_ = wrap{n: 1}
}
`})
	// A promoted field as a key is Go 1.27.
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.test/m\n\ngo 1.27\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, out, errOut := drive("--type", "ref", "--field", "owner", dir)
	same(t, strings.Split(out, "\n"),
		"a.go:13:6: zero       ref.owner left zero by var b box",
		"a.go:15:6: zero       ref.owner left zero by wrap{}, which omits it",
		"1 package(s), 1 file(s), 1 composite literal(s)",
		"")
	if errOut != "" {
		t.Error(errOut)
	}
}

// A type already visited is not walked again: without that, a chain of structs
// holding the previous one twice costs 2^n.
func TestHoldsVisitsATypeOnce(t *testing.T) {
	pkgs, fset, err := load("testdata/shapes", options{})
	if err != nil {
		t.Fatal(err)
	}
	s := &scanner{fset: fset, typeName: "ref", field: "owner"}
	if err := s.resolve(pkgs); err != nil {
		t.Fatal(err)
	}
	outer := pkgs[0].Types.Scope().Lookup("outer").Type()
	if !s.holds(outer, map[types.Type]bool{}) {
		t.Error("outer holds a ref")
	}
	if s.holds(outer, map[types.Type]bool{outer: true}) {
		t.Error("a visited type was walked again")
	}
}

func TestLiteralWithNoRecordedTypeIsSkipped(t *testing.T) {
	s := &scanner{pkg: &packages.Package{TypesInfo: &types.Info{}}}
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("literal panicked: %v", r)
		}
	}()
	s.literal(&ast.CompositeLit{})
	if len(s.sites) != 0 {
		t.Error(s.sites)
	}
}

// A directory that can be listed but not entered: the entries cannot be judged.
func TestEntryThatCannotBeStatedIsRefused(t *testing.T) {
	dir := module(t, map[string]string{"a.go": "package m\n"})
	if err := os.Chmod(dir, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if _, err := os.Lstat(filepath.Join(dir, "a.go")); err == nil {
		t.Skip("this user or platform enters the directory anyway")
	}
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("checkDir panicked: %v", r)
		}
	}()
	if err := checkDir(dir); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("got %v", err)
	}
}

func TestNoGoCommandIsRefused(t *testing.T) {
	t.Setenv("PATH", "")
	refused(t, "testdata/shapes", "ref", "owner", "executable file not found")
}

func TestOnlyExternalTestsWithoutTestsFlag(t *testing.T) {
	dir := module(t, map[string]string{"a_test.go": "package m_test\n"})
	code, out, errOut := drive("--type", "ref", "--field", "owner", "--tests=false", dir)
	if code != 1 || out != "" || !strings.Contains(errOut, "holds no file of this build") {
		t.Errorf("status %d, out %q, err %q", code, out, errOut)
	}
}

// An expression that is no selector is answered before the type information is
// consulted: the scanner here has none.
func TestSelectedLeavesOtherExpressionsAlone(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("selected panicked: %v", r)
		}
	}()
	if sel, ok := new(scanner).selected(&ast.Ident{Name: "x"}); sel != nil || ok {
		t.Error(sel, ok)
	}
}

// A field of an instance is the field its generic type declares; anything else
// is itself.
func TestOrigin(t *testing.T) {
	pkg := types.NewPackage("p", "p")
	param := types.NewTypeParam(types.NewTypeName(0, pkg, "T", nil), types.Universe.Lookup("any").Type())
	box := types.NewNamed(types.NewTypeName(0, pkg, "box", nil), nil, nil)
	box.SetTypeParams([]*types.TypeParam{param})
	generic := types.NewField(0, pkg, "v", param, false)
	box.SetUnderlying(types.NewStruct([]*types.Var{generic}, nil))
	inst, err := types.Instantiate(nil, box, []types.Type{types.Typ[types.Int]}, true)
	if err != nil {
		t.Fatal(err)
	}
	field := inst.Underlying().(*types.Struct).Field(0)
	if field == generic || origin(field) != generic {
		t.Errorf("instance field %v: origin %v", field, origin(field))
	}
	if origin(box.Obj()) != box.Obj() {
		t.Error("an object with no other origin is itself")
	}
}
