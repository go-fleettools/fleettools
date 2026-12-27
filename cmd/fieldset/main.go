// Command fieldset prints every site of a package where a struct field receives
// a value, read from the type-checked syntax tree.
//
// ⛔ THE CASE IT WAS WRITTEN FOR. A guard was judged by grepping for one
// assignment form. `grep "\.owner = "` returned one hit, and the code held a
// POSITIONAL composite literal `ref{f, at, r.line, key, …}` setting the same
// field with the field name appearing nowhere in the text. A textual scan
// reported "one writer" about a field with several. The answer must not depend
// on spelling, so it is read from go/ast and go/types.
package main

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/go-fleettools/fleettools/internal/fleet"
	cli "github.com/go-fleettools/fleettools/internal/hcli"
	"github.com/go-hamadryad/hamadryad/cobra"
	"golang.org/x/tools/go/packages"
)

const longHelp = `Prints every site where a field of a struct type receives a value, in the
package of one directory and its tests.

  assign      x.f = v, x.f += v
  incdec      x.f++, x.f--
  range       for x.f = range ...
  keyed       T{f: v}, promoted keys included
  positional  T{v1, v2, v3}: the field name is nowhere in the source
  zero        left at its zero value on purpose: a literal that omits it,
              var x T, new(T), a named result
  address     &x.f: not a write, but whoever holds the pointer may write

The last line, "N package(s), M file(s), K composite literal(s)", is the control
against a blind scan. "unread:" lines name files the build constraints left out
(see --tags, GOOS and GOARCH): what they write is NOT in the answer.

Not seen: writes through reflect, unsafe or a decoder handed the whole struct;
whole-struct copies (*p = other); elements of x.f (x.f[i] = v); a method with a
pointer receiver called on x.f; make([]T, n).

Exit status: 0 the package was read and every --must appeared, 1 nothing could
be read (a package that does not type-check, a symlinked file, an unknown type
or field) or a --must did not appear, 2 a usage error.`

// The bounds on what is read: the input is source text nobody vouched for.
const (
	maxFiles     = 2000
	maxFileBytes = 4 << 20
	maxBytes     = 64 << 20
	loadTimeout  = 3 * time.Minute
)

var osExit = os.Exit

func main() {
	fleet.WarnIfStale(os.Stderr)
	osExit(cli.Drive(RootCmd(), os.Args[1:], os.Stdout, os.Stderr))
}

type options struct {
	typeName, field, tags string
	must                  []string
	tests                 bool
}

// RootCmd builds the command.
func RootCmd() *cobra.Command {
	var o options
	c := cli.New("fieldset --type <Name> --field <Name> [flags] <package dir>",
		"Every site where a struct field receives a value", longHelp)
	c.RunE = func(cmd *cobra.Command, args []string) error {
		if len(args) != 1 || o.typeName == "" || o.field == "" {
			return cli.Unanswerable("usage: fieldset --type <Name> --field <Name> <package dir>")
		}
		if err := run(cli.Out(cmd), args[0], o); err != nil {
			// hcli leaves a status of 1 to explain itself.
			fmt.Fprintln(cli.Err(cmd), "fieldset:", err)
			return cli.FromStatus(1)
		}
		return nil
	}
	c.Flags().StringVar(&o.typeName, "type", "", "the struct type, declared at package level (required)")
	c.Flags().StringVar(&o.field, "field", "", "the field, declared by that type (required)")
	c.Flags().StringArrayVar(&o.must, "must", nil, "a substring some site line must hold, as the positive control (repeatable)")
	c.Flags().StringVar(&o.tags, "tags", "", "build tags, comma separated")
	c.Flags().BoolVar(&o.tests, "tests", true, "read the test files too")
	return c
}

func run(out io.Writer, dir string, o options) error {
	if err := checkDir(dir); err != nil {
		return err
	}
	pkgs, fset, err := load(dir, o)
	if err != nil {
		return err
	}
	s := &scanner{fset: fset, field: o.field, typeName: o.typeName}
	if err := s.resolve(pkgs); err != nil {
		return err
	}
	var files int
	var unread []string
	for _, p := range pkgs {
		s.pkg = p
		for _, f := range p.Syntax {
			files++
			s.file(f)
		}
		for _, f := range p.IgnoredFiles {
			if strings.HasSuffix(f, ".go") {
				unread = append(unread, filepath.Base(f))
			}
		}
	}

	sort.Slice(s.sites, func(i, j int) bool { return s.sites[i].before(s.sites[j]) })
	for _, site := range s.sites {
		fmt.Fprintln(out, site.line())
	}
	sort.Strings(unread)
	for i, f := range unread {
		if i == 0 || f != unread[i-1] {
			fmt.Fprintf(out, "unread: %s (excluded by build constraints)\n", f)
		}
	}
	fmt.Fprintf(out, "%d package(s), %d file(s), %d composite literal(s)\n", len(pkgs), files, s.literals)

	var missing []string
	for _, m := range o.must {
		if !s.holdsLine(m) {
			missing = append(missing, fmt.Sprintf("%q", m))
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("positive control FAILED: no site line holds %s, so the list above means nothing", strings.Join(missing, ", "))
	}
	return nil
}

// checkDir refuses what would take the read outside the directory given, and
// what is too large to be read at all.
func checkDir(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var files, total int64
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".go") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%s is not a regular file: a symlink is not followed out of %s", e.Name(), dir)
		}
		files++
		total += info.Size()
		if info.Size() > maxFileBytes || files > maxFiles || total > maxBytes {
			return fmt.Errorf("%s is beyond the bounds (%d files, %d bytes a file, %d in all)", dir, maxFiles, maxFileBytes, maxBytes)
		}
	}
	if files == 0 {
		return fmt.Errorf("parsed nothing: no .go file in %s", dir)
	}
	return nil
}

// load type-checks the package of dir. With tests, the variant built for the
// test binary replaces the plain one, so that no file is read twice.
func load(dir string, o options) ([]*packages.Package, *token.FileSet, error) {
	ctx, cancel := context.WithTimeout(context.Background(), loadTimeout)
	defer cancel()
	fset := token.NewFileSet()
	cfg := &packages.Config{
		Context: ctx,
		Dir:     dir,
		Fset:    fset,
		Tests:   o.tests,
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedSyntax | packages.NeedForTest |
			packages.NeedTypes | packages.NeedTypesInfo | packages.NeedDeps | packages.NeedImports,
	}
	if o.tags != "" {
		cfg.BuildFlags = []string{"-tags=" + o.tags}
	}
	loaded, err := packages.Load(cfg, ".")
	if err != nil {
		return nil, nil, err
	}
	best := map[string]*packages.Package{}
	for _, p := range loaded {
		// The generated test main is no source of the directory.
		if strings.HasSuffix(p.PkgPath, ".test") {
			continue
		}
		if len(p.Errors) > 0 {
			return nil, nil, fmt.Errorf("parsed nothing that can be trusted: %s", p.Errors[0])
		}
		if was := best[p.PkgPath]; was == nil || len(p.Syntax) > len(was.Syntax) {
			best[p.PkgPath] = p
		}
	}
	var out []*packages.Package
	for _, p := range best {
		if len(p.Syntax) > 0 {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		return nil, nil, errors.New("parsed nothing: the directory holds no file of this build")
	}
	sort.Slice(out, func(i, j int) bool { return out[i].PkgPath < out[j].PkgPath })
	return out, fset, nil
}

type site struct {
	file       string
	at, column int
	kind, what string
}

func (s site) line() string {
	return fmt.Sprintf("%s:%d:%d: %-10s %s", s.file, s.at, s.column, s.kind, s.what)
}

func (s site) before(t site) bool {
	if s.file != t.file {
		return s.file < t.file
	}
	if s.at != t.at {
		return s.at < t.at
	}
	return s.column < t.column
}

type scanner struct {
	fset            *token.FileSet
	pkg             *packages.Package
	typeName, field string
	// The type and the field are named by where they are declared: the plain and
	// the test variant of a package hold distinct objects for one declaration,
	// and so does each instance of a generic type.
	typeAt, fieldAt string
	literals        int
	sites           []site
}

func (s *scanner) resolve(pkgs []*packages.Package) error {
	for _, p := range pkgs {
		obj, ok := p.Types.Scope().Lookup(s.typeName).(*types.TypeName)
		if !ok {
			continue
		}
		st, ok := obj.Type().Underlying().(*types.Struct)
		if !ok {
			return fmt.Errorf("%s is not a struct type", s.typeName)
		}
		for i := range st.NumFields() {
			if st.Field(i).Name() == s.field {
				s.typeAt, s.fieldAt = s.pos(obj), s.pos(st.Field(i))
				return nil
			}
		}
		return fmt.Errorf("%s declares no field %s (for a promoted field, name the type that declares it)", s.typeName, s.field)
	}
	return fmt.Errorf("no type %s in the package", s.typeName)
}

func (s *scanner) pos(o types.Object) string { return s.fset.Position(o.Pos()).String() }

func (s *scanner) isField(o types.Object) bool {
	v, ok := o.(*types.Var)
	return ok && v.IsField() && s.pos(v.Origin()) == s.fieldAt
}

func (s *scanner) isType(t types.Type) bool {
	n, ok := types.Unalias(t).(*types.Named)
	return ok && s.pos(n.Obj()) == s.typeAt
}

// holds says whether a zero value of t contains, by value, a zero value of the
// type asked about.
func (s *scanner) holds(t types.Type, seen map[types.Type]bool) bool {
	if s.isType(t) {
		return true
	}
	if seen[t] {
		return false
	}
	seen[t] = true
	switch u := t.Underlying().(type) {
	case *types.Struct:
		for i := range u.NumFields() {
			if s.holds(u.Field(i).Type(), seen) {
				return true
			}
		}
	case *types.Array:
		return u.Len() > 0 && s.holds(u.Elem(), seen)
	}
	return false
}

// omits says whether a struct literal of type t, which assigns the fields
// reached by paths, leaves the field asked about at zero.
func (s *scanner) omits(t types.Type, st *types.Struct, paths [][]int) bool {
	for i := range st.NumFields() {
		var assigned bool
		var below [][]int
		for _, p := range paths {
			if p[0] == i {
				assigned = assigned || len(p) == 1
				below = append(below, p[1:])
			}
		}
		f := st.Field(i)
		switch {
		case assigned:
		case s.isType(t):
			if below == nil && s.pos(f.Origin()) == s.fieldAt {
				return true
			}
		case below == nil:
			if s.holds(f.Type(), map[types.Type]bool{}) {
				return true
			}
		default:
			// Keys promoted through an embedded struct set part of it.
			if inner, ok := f.Type().Underlying().(*types.Struct); ok && s.omits(f.Type(), inner, below) {
				return true
			}
		}
	}
	return false
}

func (s *scanner) add(at token.Pos, kind, format string, a ...any) {
	p := s.fset.Position(at)
	what := fmt.Sprintf("%s.%s ", s.typeName, s.field) + fmt.Sprintf(format, a...)
	// One site, one line: a multi-line expression is folded.
	s.sites = append(s.sites, site{filepath.Base(p.Filename), p.Line, p.Column, kind, strings.Join(strings.Fields(what), " ")})
}

func (s *scanner) holdsLine(sub string) bool {
	for _, site := range s.sites {
		if strings.Contains(site.line(), sub) {
			return true
		}
	}
	return false
}

// selected is the selector e writes to, if it is the field asked about.
func (s *scanner) selected(e ast.Expr) (*ast.SelectorExpr, bool) {
	sel, ok := ast.Unparen(e).(*ast.SelectorExpr)
	if !ok {
		return nil, false
	}
	found := s.pkg.TypesInfo.Selections[sel]
	return sel, found != nil && found.Kind() == types.FieldVal && s.isField(found.Obj())
}

func (s *scanner) file(f *ast.File) {
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			for i, l := range n.Lhs {
				if sel, ok := s.selected(l); ok {
					rhs := n.Rhs[0]
					if len(n.Rhs) == len(n.Lhs) {
						rhs = n.Rhs[i]
					}
					s.add(sel.Pos(), "assign", "%s %s %s", types.ExprString(sel), n.Tok, types.ExprString(rhs))
				}
			}
		case *ast.IncDecStmt:
			if sel, ok := s.selected(n.X); ok {
				s.add(sel.Pos(), "incdec", "%s%s", types.ExprString(sel), n.Tok)
			}
		case *ast.RangeStmt:
			for _, e := range []ast.Expr{n.Key, n.Value} {
				if sel, ok := s.selected(e); ok {
					s.add(sel.Pos(), "range", "%s = range %s", types.ExprString(sel), types.ExprString(n.X))
				}
			}
		case *ast.UnaryExpr:
			if sel, ok := s.selected(n.X); ok && n.Op == token.AND {
				s.add(n.Pos(), "address", "&%s", types.ExprString(sel))
			}
		case *ast.CompositeLit:
			s.literals++
			s.literal(n)
		case *ast.ValueSpec:
			if len(n.Values) == 0 {
				s.zeros(n.Names, "var")
			}
		case *ast.FuncType:
			if n.Results != nil {
				for _, r := range n.Results.List {
					s.zeros(r.Names, "result")
				}
			}
		case *ast.CallExpr:
			s.newCall(n)
		}
		return true
	})
}

func (s *scanner) zeros(names []*ast.Ident, how string) {
	for _, name := range names {
		v, ok := s.pkg.TypesInfo.Defs[name].(*types.Var)
		// A struct field is a ValueSpec never, and a constant no struct.
		if ok && s.holds(v.Type(), map[types.Type]bool{}) {
			s.add(name.Pos(), "zero", "left zero by %s %s %s", how, name.Name, s.typeString(v.Type()))
		}
	}
}

func (s *scanner) newCall(c *ast.CallExpr) {
	id, ok := ast.Unparen(c.Fun).(*ast.Ident)
	if !ok || len(c.Args) != 1 || s.pkg.TypesInfo.Uses[id] != types.Universe.Lookup("new") {
		return
	}
	// new(expr) copies a value and leaves nothing zero.
	if tv := s.pkg.TypesInfo.Types[c.Args[0]]; tv.IsType() && s.holds(tv.Type, map[types.Type]bool{}) {
		s.add(c.Pos(), "zero", "left zero by new(%s)", s.typeString(tv.Type))
	}
}

func (s *scanner) typeString(t types.Type) string {
	return types.TypeString(t, types.RelativeTo(s.pkg.Types))
}

func (s *scanner) literal(lit *ast.CompositeLit) {
	t := s.pkg.TypesInfo.Types[lit].Type
	if t == nil {
		return
	}
	// An elided &T in []*T{{…}} may be recorded as the pointer.
	if p, ok := t.Underlying().(*types.Pointer); ok {
		t = p.Elem()
	}
	name := s.typeString(t)
	switch u := t.Underlying().(type) {
	case *types.Array:
		if int64(len(lit.Elts)) < u.Len() && s.holds(u.Elem(), map[types.Type]bool{}) {
			s.add(lit.Pos(), "zero", "left zero by the elements %s{} omits", name)
		}
	case *types.Struct:
		var paths [][]int
		for i, e := range lit.Elts {
			kv, keyed := e.(*ast.KeyValueExpr)
			if !keyed {
				// The spec: without keys, one element per field, in the order
				// the fields are declared.
				paths = append(paths, []int{i})
				if s.isField(u.Field(i).Origin()) {
					s.add(e.Pos(), "positional", "<- %s in %s{}", types.ExprString(e), name)
				}
				continue
			}
			key, ok := kv.Key.(*ast.Ident)
			if !ok {
				continue
			}
			obj, path, _ := types.LookupFieldOrMethod(t, false, s.pkg.Types, key.Name)
			if obj == nil {
				continue
			}
			paths = append(paths, path)
			if s.isField(origin(obj)) {
				s.add(e.Pos(), "keyed", "<- %s in %s{}", types.ExprString(kv.Value), name)
			}
		}
		if s.omits(t, u, paths) {
			s.add(lit.Pos(), "zero", "left zero by %s{}, which omits it", name)
		}
	}
}

func origin(o types.Object) types.Object {
	if v, ok := o.(*types.Var); ok {
		return v.Origin()
	}
	return o
}
