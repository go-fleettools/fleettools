package copycheck

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func unreadReason(t *testing.T, bad FleetRepo) string {
	t.Helper()
	rep := compare(t, mkRepo(t, "a", map[string]string{"mix.go": dupA}), bad)
	if len(rep.Unread) != 1 || rep.Unread[0].Repo != bad.Name || len(rep.Read) != 1 {
		t.Fatalf("not unread: %+v", rep)
	}
	return rep.Unread[0].Reason
}

// Each failure says what failed, not what the next step made of it.
func TestFleetUnreadReasons(t *testing.T) {
	dir := t.TempDir()
	if got := unreadReason(t, FleetRepo{Name: "x", Dir: filepath.Join(dir, "nope")}); !strings.Contains(got, "nope") {
		t.Errorf("missing directory: %q", got)
	}
	defer func() { statRoot = os.Stat }()
	statRoot = func(p string) (fs.FileInfo, error) {
		if filepath.Base(p) == "gone" {
			// The info is valid, so that only the error can stop the reading.
			info, _ := os.Stat(p)
			return info, errors.New("stat refused")
		}
		return os.Stat(p)
	}
	gone := filepath.Join(dir, "gone")
	if err := os.Mkdir(gone, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := unreadReason(t, FleetRepo{Name: "x", Dir: gone}); got != "stat refused" {
		t.Errorf("stat: %q", got)
	}
}

// A part that cannot be read makes the whole repository unread, never clean.
func TestFleetUnreadableParts(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("permission bits do not refuse reads here")
	}
	for _, c := range []struct {
		name, path string
		mode       os.FileMode
	}{
		{"unlistable directory", "sub", 0},
		{"unreadable file", "sub/w.go", 0},
		{"listable but unsearchable directory", "sub", 0o400},
	} {
		r := mkRepo(t, "x", map[string]string{"mix.go": dupA, "sub/w.go": otherGo})
		p := filepath.Join(r.Dir, filepath.FromSlash(c.path))
		if err := os.Chmod(p, c.mode); err != nil {
			t.Fatal(err)
		}
		got := unreadReason(t, r)
		if err := os.Chmod(p, 0o755); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(got, "permission denied") {
			t.Errorf("%s: %q", c.name, got)
		}
	}
}

func TestSameBlockAndOrder(t *testing.T) {
	base := DupLocation{"a", "f.go", 10, 20}
	for _, c := range []struct {
		b    DupLocation
		same bool
	}{
		{DupLocation{"a", "f.go", 12, 22}, true},
		{DupLocation{"b", "f.go", 10, 20}, false},
		{DupLocation{"a", "g.go", 10, 20}, false},
		{DupLocation{"a", "f.go", 19, 40}, false},
	} {
		if sameBlock(base, c.b) != c.same {
			t.Errorf("sameBlock(%+v) = %v", c.b, !c.same)
		}
	}
	// Each later field opposes the one that must decide.
	for _, p := range [][2]DupLocation{
		{{"a", "z", 9, 9}, {"b", "a", 1, 1}},
		{{"a", "a", 9, 9}, {"a", "b", 1, 1}},
		{{"a", "a", 1, 9}, {"a", "a", 2, 3}},
		{{"a", "a", 1, 2}, {"a", "a", 1, 3}},
	} {
		if !lessLoc(p[0], p[1]) || lessLoc(p[1], p[0]) {
			t.Errorf("order of %+v", p)
		}
	}
}

func TestMergeBlocksOrder(t *testing.T) {
	at := func(repo, file string) DupLocation { return DupLocation{repo, file, 1, 50} }
	pair := func(kind string, test bool, tokens int, a, b DupLocation) DupBlock {
		return DupBlock{Kind: kind, Test: test, Tokens: tokens, Locations: []DupLocation{a, b}}
	}
	for name, c := range map[string]struct {
		pairs []DupBlock
		want  []string
	}{
		"tests last, however large": {[]DupBlock{
			pair("code", true, 900, at("a", "a_test.go"), at("b", "a_test.go")),
			pair("code", false, 100, at("a", "z.go"), at("b", "z.go")),
		}, []string{"code a/z.go b/z.go", "code a/a_test.go b/a_test.go"}},
		"larger first": {[]DupBlock{
			pair("code", false, 100, at("a", "a.go"), at("b", "a.go")),
			pair("code", false, 200, at("a", "z.go"), at("b", "z.go")),
		}, []string{"code a/z.go b/z.go", "code a/a.go b/a.go"}},
		"then by the first location that differs": {[]DupBlock{
			pair("table", false, 100, at("a", "a.go"), at("b", "a.go")),
			pair("code", false, 100, at("a", "a.go"), at("c", "a.go")),
		}, []string{"table a/a.go b/a.go", "code a/a.go c/a.go"}},
		"then the fewer locations": {[]DupBlock{
			pair("code", false, 100, at("a", "a.go"), at("b", "a.go")),
			pair("code", false, 100, at("a", "a.go"), at("c", "a.go")),
			pair("table", false, 100, at("a", "a.go"), at("b", "a.go")),
		}, []string{"table a/a.go b/a.go", "code a/a.go b/a.go c/a.go"}},
		"then by kind": {[]DupBlock{
			pair("table", false, 100, at("a", "a.go"), at("b", "a.go")),
			pair("code", false, 100, at("a", "a.go"), at("b", "a.go")),
		}, []string{"code a/a.go b/a.go", "table a/a.go b/a.go"}},
	} {
		// The groups come out of a map: repeat so that a lost rule cannot pass by luck.
		for range 64 {
			var got []string
			for _, b := range mergeBlocks(c.pairs) {
				s := b.Kind
				for _, l := range b.Locations {
					s += " " + l.Repo + "/" + l.File
				}
				got = append(got, s)
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("%s: %q", name, got)
				break
			}
		}
	}
}

func composite(t *testing.T, expr string) *ast.CompositeLit {
	t.Helper()
	e, err := parser.ParseExpr(expr)
	if err != nil {
		t.Fatal(err)
	}
	return e.(*ast.CompositeLit)
}

func TestLiteralReaders(t *testing.T) {
	for expr, want := range map[string]string{
		"[]byte{1, 0x02}": "\x01\x02",
		"[2]uint8{3, 4}":  "\x03\x04",
		"[]int{1, 2}":     "",
		"[]pkg.T{1}":      "",
		"T{1, 2}":         "",
		"[]byte{a}":       "",
		"[]byte{'a'}":     "",
		"[]byte{1, 300}":  "",
		"[]byte{}":        "",
	} {
		b, ok := byteLiteral(composite(t, expr))
		if string(b) != want || ok != (want != "") {
			t.Errorf("byteLiteral(%s) = %v %v", expr, b, ok)
		}
	}
	for expr, want := range map[string]string{
		"X{1, 2, 840}": "1.2.840",
		"X{1, a}":      "",
		`X{1, "2"}`:    "",
	} {
		if got := intLiterals(composite(t, expr)); got != want {
			t.Errorf("intLiterals(%s) = %q", expr, got)
		}
	}
	// Four arcs, the third too large for any real identifier.
	huge := []byte{0x55, 0x1d, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x01}
	if got, ok := derOID(huge); ok {
		t.Errorf("accepted %q", got)
	}
}

func TestAPIAnchor(t *testing.T) {
	for src, want := range map[string]string{
		"func Seal(k, p []byte) []byte":   "seal([]byte,[]byte)([]byte)",
		"func seal(k, p []byte) []byte":   "",
		"func (s S) Seal(k, p int) int":   "",
		"func New() (int, int, int)":      "",
		"func Abs(a int) int":             "",
		"func Put(a, b int, c string)":    "put(int,int,string)()",
		"func Do(a int) (int, error)":     "do(int)(int,error)",
		"func Open(a, b int) (err error)": "open(int,int)(error)",
	} {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, "p.go", "package p\n"+src, 0)
		if err != nil {
			t.Fatal(err)
		}
		got, ok := apiAnchor(fset, f.Decls[0].(*ast.FuncDecl))
		if got != want || ok != (want != "") {
			t.Errorf("%s: %q %v", src, got, ok)
		}
	}
}

func TestFunctionalOrder(t *testing.T) {
	o := DefaultFleetOptions()
	// Not in name order: members are sorted by name, not by the order given.
	o.Repos = []FleetRepo{{Name: "b"}, {Name: "a"}, {Name: "d"}, {Name: "c"}}
	low := []Anchor{{"spec", "RFC 1"}}
	high := []Anchor{{"spec", "RFC 2"}, {"oid", "1.2.3.4.5"}, {"algorithm", "cmac"}}
	var facts []*pkgFacts
	for repo, as := range [][]Anchor{low, low, high, high} {
		p := &pkgFacts{repo: repo, dir: ".", seen: map[Anchor]DupLocation{}}
		for i, a := range as {
			p.seen[a] = DupLocation{File: "f.go", Start: len(as) - i}
		}
		facts = append(facts, p)
	}
	for range 64 {
		got, _, _ := functionalPass(o, facts)
		if len(got) != 2 || got[0].Members[0].Repo != "c" || got[1].Members[0].Repo != "a" || got[0].Score <= got[1].Score {
			t.Fatalf("%+v", got)
		}
	}
}
