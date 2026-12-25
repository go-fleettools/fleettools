// Copyright (c) the go-fleettools authors.
// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Command is one place where the source declares a cobra command.
type Command struct {
	File    string // slash-separated, relative to the scanned directory
	Line    int
	Use     string // the literal, unquoted; empty when Dynamic
	Word    string // the first word of Use: the command's name
	Root    bool   // bound to the root of a binary (see isRootFunc)
	Dynamic bool   // Use is not a string literal: it was not read
}

// UseWord is the name a Use string gives its command: its first word.
func UseWord(use string) string {
	f := strings.Fields(use)
	if len(f) == 0 {
		return ""
	}
	return f[0]
}

// SplitUse cuts a hyphenated command name into the words a NOUN VERB tree
// would nest: "image-upload" gives ["image" "upload"]. Empty pieces are
// dropped, so no part is ever empty and none contains a hyphen.
func SplitUse(word string) []string {
	var parts []string
	for _, p := range strings.Split(word, "-") {
		if p != "" {
			parts = append(parts, p)
		}
	}
	return parts
}

// rootFuncs are the function names whose returned command is a binary's root.
// The rule is deliberately narrow: a root that is built anywhere else is
// treated as a subcommand and refused, because a gate that guesses "root" wrongly
// lets a hyphenated subcommand through, while the other error costs one
// allowlist line.
var rootFuncs = map[string]bool{"rootcmd": true, "newrootcmd": true}

// rootVars are package-level variables that hold a root command.
var rootVars = map[string]bool{"rootcmd": true}

// skipDir reports the directories that are not the module's own code.
func skipDir(name string) bool {
	switch name {
	case "testdata", "vendor", "node_modules":
		return true
	}
	return strings.HasPrefix(name, ".") && name != "."
}

type parsedFile struct {
	fset *token.FileSet
	f    *ast.File
	rel  string
}

// Scan parses every non-test Go file under dir (no build, no type check) and
// returns the cobra commands it declares. Whatever could not be read is
// returned in unread: a file that does not parse is never counted as clean.
func Scan(dir string) (cmds []Command, unread []string) {
	var parsed []parsedFile
	fset := token.NewFileSet()
	werr := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			unread = append(unread, p+": "+err.Error())
			return nil
		}
		if d.IsDir() {
			if p != dir && skipDir(d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		rel, rerr := filepath.Rel(dir, p)
		if rerr != nil {
			rel = p
		}
		src, rerr := os.ReadFile(p)
		if rerr != nil {
			unread = append(unread, filepath.ToSlash(rel)+": "+rerr.Error())
			return nil
		}
		f, perr := parser.ParseFile(fset, rel, src, 0)
		if perr != nil {
			unread = append(unread, filepath.ToSlash(rel)+": "+perr.Error())
			return nil
		}
		parsed = append(parsed, parsedFile{fset, f, filepath.ToSlash(rel)})
		return nil
	})
	if werr != nil {
		unread = append(unread, dir+": "+werr.Error())
	}
	// A constant or helper is visible only inside its own package, so what
	// one directory declares never answers for another's.
	byDir := map[string][]*ast.File{}
	for _, pf := range parsed {
		d := path.Dir(pf.rel)
		byDir[d] = append(byDir[d], pf.f)
	}
	pkgs := map[string]*pkgInfo{}
	for d, files := range byDir {
		pkgs[d] = collectPkg(files)
		el, terr := typedCommands(fset, files)
		if terr != nil {
			unread = append(unread, d+": "+terr.Error())
		}
		pkgs[d].elided = el
	}
	for _, pf := range parsed {
		cmds = append(cmds, scanFileWith(pf.fset, pf.f, pf.rel, pkgs[path.Dir(pf.rel)])...)
	}
	sort.Slice(cmds, func(i, j int) bool {
		if cmds[i].File != cmds[j].File {
			return cmds[i].File < cmds[j].File
		}
		return cmds[i].Line < cmds[j].Line
	})
	return cmds, unread
}

// cmdExpr returns the node that constructs a command when e is one: a
// cobra.Command composite literal (with or without &), or a call of
// cli.New / hcli.New, the fleet constructor whose first argument is Use.
func cmdExpr(e ast.Expr) ast.Node { return cmdExprNames(e, defaultNames) }

// importNames are the local names a file binds the cobra package and the fleet
// constructor package to: the default spellings, plus whatever the file's
// import declarations rename them to.
type importNames struct {
	cobra, cli map[string]bool
}

var defaultNames = importNames{
	cobra: map[string]bool{"cobra": true},
	cli:   map[string]bool{"cli": true, "hcli": true},
}

// namesOf reads the file's imports: a renamed cobra import ("c" for
// github.com/spf13/cobra or the hamadryad copy) must not hide its commands.
func namesOf(f *ast.File) importNames {
	n := importNames{cobra: map[string]bool{"cobra": true}, cli: map[string]bool{"cli": true, "hcli": true}}
	for _, im := range f.Imports {
		path, err := strconv.Unquote(im.Path.Value)
		if err != nil || im.Name == nil || im.Name.Name == "_" || im.Name.Name == "." {
			continue
		}
		switch {
		case path == "github.com/spf13/cobra" || path == "github.com/go-hamadryad/hamadryad/cobra":
			n.cobra[im.Name.Name] = true
		case strings.HasSuffix(path, "/cli"):
			n.cli[im.Name.Name] = true
		}
	}
	return n
}

func cmdExprNames(e ast.Expr, names importNames) ast.Node {
	switch x := e.(type) {
	case *ast.ParenExpr:
		return cmdExprNames(x.X, names)
	case *ast.UnaryExpr:
		if x.Op == token.AND {
			return cmdExprNames(x.X, names)
		}
	case *ast.CompositeLit:
		if sel, ok := x.Type.(*ast.SelectorExpr); ok && sel.Sel.Name == "Command" && inSet(sel.X, names.cobra) {
			return x
		}
	case *ast.CallExpr:
		if sel, ok := x.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "New" &&
			inSet(sel.X, names.cli) && len(x.Args) > 0 {
			return x
		}
	}
	return nil
}

func inSet(e ast.Expr, set map[string]bool) bool {
	id, ok := e.(*ast.Ident)
	return ok && set[id.Name]
}

func isIdent(e ast.Expr, name string) bool {
	id, ok := e.(*ast.Ident)
	return ok && id.Name == name
}

// markRoots records the command nodes that are a binary's root:
//
//   - inside a function named RootCmd or newRootCmd (any case of the first
//     letter): the command returned directly, or bound to the identifier the
//     function returns;
//   - a package-level variable named rootCmd.
func markRoots(f *ast.File) map[ast.Node]bool {
	root := map[ast.Node]bool{}
	names := namesOf(f)
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.GenDecl:
			for _, s := range d.Specs {
				vs, ok := s.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, n := range vs.Names {
					if i < len(vs.Values) && rootVars[strings.ToLower(n.Name)] {
						if c := cmdExprNames(vs.Values[i], names); c != nil {
							root[c] = true
						}
					}
				}
			}
		case *ast.FuncDecl:
			if d.Body == nil || !rootFuncs[strings.ToLower(d.Name.Name)] {
				continue
			}
			returned := map[string]bool{}
			ast.Inspect(d.Body, func(n ast.Node) bool {
				if _, lit := n.(*ast.FuncLit); lit {
					return false // a closure's return is not the function's
				}
				if r, ok := n.(*ast.ReturnStmt); ok {
					for _, e := range r.Results {
						if id, ok := e.(*ast.Ident); ok {
							returned[id.Name] = true
						} else if c := cmdExprNames(e, names); c != nil {
							root[c] = true
						}
					}
				}
				return true
			})
			ast.Inspect(d.Body, func(n ast.Node) bool {
				switch s := n.(type) {
				case *ast.FuncLit:
					return false
				case *ast.AssignStmt:
					for i, l := range s.Lhs {
						if id, ok := l.(*ast.Ident); ok && i < len(s.Rhs) && returned[id.Name] {
							if c := cmdExprNames(s.Rhs[i], names); c != nil {
								root[c] = true
							}
						}
					}
				case *ast.ValueSpec:
					for i, id := range s.Names {
						if i < len(s.Values) && returned[id.Name] {
							if c := cmdExprNames(s.Values[i], names); c != nil {
								root[c] = true
							}
						}
					}
				}
				return true
			})
		}
	}
	return root
}

// useOf reads the Use string of a command node. ok is false when Use is not a
// plain string literal (a variable, a concatenation): it was not read.
func useOf(n ast.Node) (use string, ok bool) {
	lit, isLit := useExpr(n).(*ast.BasicLit)
	if !isLit || lit.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(lit.Value)
	if err != nil {
		return "", false
	}
	return s, true
}

// useOfWith is useOf that also reads a Use given as the name of a string
// constant of the package.
func useOfWith(n ast.Node, consts map[string]string) (use string, ok bool) {
	if s, ok := useOf(n); ok {
		return s, true
	}
	if id, isID := useExpr(n).(*ast.Ident); isID {
		s, ok := consts[id.Name]
		return s, ok
	}
	return "", false
}

// useExpr is the expression a command node gives as its Use.
func useExpr(n ast.Node) ast.Expr {
	var e ast.Expr
	switch x := n.(type) {
	case *ast.CompositeLit:
		for _, el := range x.Elts {
			kv, isKV := el.(*ast.KeyValueExpr)
			if isKV && isIdent(kv.Key, "Use") {
				e = kv.Value
			}
		}
	case *ast.CallExpr:
		e = x.Args[0]
	}
	return e
}

// stringOf reads e as a string: a literal, or an identifier that names a
// package-level string constant.
func stringOf(e ast.Expr, consts map[string]string) (string, bool) {
	switch x := e.(type) {
	case *ast.BasicLit:
		if x.Kind != token.STRING {
			return "", false
		}
		s, err := strconv.Unquote(x.Value)
		if err != nil {
			return "", false
		}
		return s, true
	case *ast.Ident:
		s, ok := consts[x.Name]
		return s, ok
	}
	return "", false
}

// pkgInfo is what one pass over every file of the scanned tree learns before
// any file is judged: the string constants, and the helper functions that build
// a command from a name they are given (resourceGroup(use string) ...).
type pkgInfo struct {
	consts map[string]string
	ctors  map[string]int // function name -> index of the parameter that is Use
	// ctorLits are the literals inside a helper whose Use is that helper's
	// own parameter: they are judged at each call of the helper instead.
	ctorLits map[ast.Node]bool
	// elided are the composite literals the type checker gives the type
	// cobra.Command (or a pointer to it): see typedCommands.
	elided map[ast.Node]bool
}

func collectPkg(files []*ast.File) *pkgInfo {
	p := &pkgInfo{consts: map[string]string{}, ctors: map[string]int{}, ctorLits: map[ast.Node]bool{}}
	defer func() {
		// A name that is also declared locally somewhere (a variable, a
		// parameter, a local const) may be a shadow at the use site, and a
		// shadow is not the package constant: such a name is not trusted.
		for _, f := range files {
			ast.Inspect(f, func(n ast.Node) bool {
				var ids []*ast.Ident
				switch x := n.(type) {
				case *ast.AssignStmt:
					if x.Tok == token.DEFINE {
						for _, l := range x.Lhs {
							if id, ok := l.(*ast.Ident); ok {
								ids = append(ids, id)
							}
						}
					}
				case *ast.DeclStmt:
					if gd, ok := x.Decl.(*ast.GenDecl); ok {
						for _, s := range gd.Specs {
							if vs, ok := s.(*ast.ValueSpec); ok {
								ids = append(ids, vs.Names...)
							}
						}
					}
				case *ast.FuncType:
					for _, fl := range []*ast.FieldList{x.Params, x.Results} {
						if fl == nil {
							continue
						}
						for _, fld := range fl.List {
							ids = append(ids, fld.Names...)
						}
					}
				case *ast.RangeStmt:
					for _, e := range []ast.Expr{x.Key, x.Value} {
						if id, ok := e.(*ast.Ident); ok {
							ids = append(ids, id)
						}
					}
				}
				for _, id := range ids {
					delete(p.consts, id.Name)
				}
				return true
			})
		}
	}()
	for _, f := range files {
		names := namesOf(f)
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.GenDecl:
				if d.Tok != token.CONST {
					continue
				}
				for _, s := range d.Specs {
					vs, ok := s.(*ast.ValueSpec)
					if !ok {
						continue
					}
					for i, n := range vs.Names {
						if i < len(vs.Values) {
							if s, ok := stringOf(vs.Values[i], nil); ok {
								p.consts[n.Name] = s
							}
						}
					}
				}
			case *ast.FuncDecl:
				if d.Body == nil || d.Recv != nil {
					continue
				}
				params := map[string]int{}
				i := 0
				for _, fld := range d.Type.Params.List {
					if len(fld.Names) == 0 {
						i++
					}
					for _, n := range fld.Names {
						params[n.Name] = i
						i++
					}
				}
				ast.Inspect(d.Body, func(n ast.Node) bool {
					cl, ok := n.(*ast.CompositeLit)
					if !ok || cmdExprNames(cl, names) == nil {
						return true
					}
					for _, el := range cl.Elts {
						kv, isKV := el.(*ast.KeyValueExpr)
						if !isKV || !isIdent(kv.Key, "Use") {
							continue
						}
						if id, ok := kv.Value.(*ast.Ident); ok {
							if idx, isParam := params[id.Name]; isParam {
								p.ctors[d.Name.Name] = idx
								p.ctorLits[cl] = true
							}
						}
					}
					return true
				})
			}
		}
	}
	return p
}

// commandAt answers the command node n is, or nil. A node that only wraps a
// command (&, parentheses) answers nil: the literal under it is visited on its
// own, so each command is counted once. A statement or a file is not an
// expression and cmdExpr(nil) is nil; cmdExpr never answers a unary with
// itself. TestScanFileFilterIsEquivalentToTheGuardedOne holds this filter
// equal to the one with explicit "not an expression" and "unary" guards.
func commandAt(n ast.Node) ast.Node { return commandAtNames(n, defaultNames) }

func commandAtNames(n ast.Node, names importNames) ast.Node {
	e, _ := n.(ast.Expr)
	c := cmdExprNames(e, names)
	if c == nil || c != n {
		return nil
	}
	return c
}

// cobraPaths are the import paths whose Command is the one the gate reads.
var cobraPaths = map[string]bool{
	"github.com/spf13/cobra":                  true,
	"github.com/go-hamadryad/hamadryad/cobra": true,
}

// stubImporter answers every import without reading any module: the two cobra
// paths get one shared stub declaring Command, every other path an empty
// package. The type checker then resolves, by construction, every name that
// leads to cobra.Command through this package's own declarations (aliases,
// defined types, generics, any scope) and reports the rest as errors, which
// typedCommands ignores. Nothing is downloaded and nothing is compiled.
type stubImporter struct {
	command *types.Named
	pkgs    map[string]*types.Package
}

func newStubImporter() *stubImporter {
	pkg := types.NewPackage("github.com/spf13/cobra", "cobra")
	str := types.NewStruct([]*types.Var{
		types.NewField(token.NoPos, pkg, "Use", types.Typ[types.String], false),
		types.NewField(token.NoPos, pkg, "Aliases", types.NewSlice(types.Typ[types.String]), false),
	}, nil)
	obj := types.NewTypeName(token.NoPos, pkg, "Command", nil)
	cmd := types.NewNamed(obj, str, nil)
	pkg.Scope().Insert(obj)
	pkg.MarkComplete()
	im := &stubImporter{command: cmd, pkgs: map[string]*types.Package{}}
	for p := range cobraPaths {
		im.pkgs[p] = pkg
	}
	return im
}

func (im *stubImporter) Import(p string) (*types.Package, error) {
	if pkg, ok := im.pkgs[p]; ok {
		return pkg, nil
	}
	pkg := types.NewPackage(p, path.Base(p))
	pkg.MarkComplete()
	im.pkgs[p] = pkg
	return pkg, nil
}

// typedCommands answers every composite literal of the files whose type, once
// aliases are resolved and a pointer is dereferenced, has cobra.Command's
// underlying type: elided literals ([]*cobra.Command{{Use: "x"}}), literals of
// a named, aliased, generic or function-local type, map keys, all of them at
// once, with no walk of its own. Files of one directory are checked together,
// per package name, so a type declared in a sibling file is known. What stays
// unknown is a type declared in ANOTHER package (it is imported as an empty
// package) and code that does not type-check in this package.
//
// Two more reads close what a stub cannot type. A literal whose container
// mentions a type of another package (a map keyed by kit.Key, an array of
// length kit.N) has no type here, so its elided elements are read from the
// literal's own type expression (fillElided). And each file is also checked
// alone, because two files of one directory may declare the same name for two
// build constraints; a name declared twice inside ONE file does not compile
// and is refused. A check that outlasts checkBudget (go/types, like go build,
// can take exponential time on some generic code) is refused, never waited on.
func typedCommands(fset *token.FileSet, files []*ast.File) (map[ast.Node]bool, error) {
	type result struct {
		out map[ast.Node]bool
		err error
	}
	done := make(chan result, 1)
	// Read before the goroutine starts: it can outlive this call.
	check := typeCheck
	go func() {
		out, err := check(fset, files)
		done <- result{out, err}
	}()
	select {
	case r := <-done:
		return r.out, r.err
	case <-time.After(checkBudget):
		return map[ast.Node]bool{}, errors.New("type check exceeded " + checkBudget.String() + ": the commands of this directory were not read")
	}
}

// checkBudget bounds the type check of one directory.
var checkBudget = 20 * time.Second

// typeCheck is the check that budget bounds. A test replaces it with one that
// does not return: against a real check no budget is small enough, since when
// both cases of the select are ready either one may be taken.
var typeCheck = typedCommandsUnbounded

func typedCommandsUnbounded(fset *token.FileSet, files []*ast.File) (map[ast.Node]bool, error) {
	out := map[ast.Node]bool{}
	byPkg := map[string][]*ast.File{}
	for _, f := range files {
		byPkg[f.Name.Name] = append(byPkg[f.Name.Name], f)
	}
	var redeclared error
	var unknown []*ast.CompositeLit // judged after every check: a per-file check may type one
	check := func(name string, group []*ast.File, whole bool) {
		im := newStubImporter()
		info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}}
		conf := types.Config{Importer: im, FakeImportC: true, Error: func(e error) {
			if te, ok := e.(types.Error); ok && len(group) == 1 && strings.Contains(te.Msg, "redeclared") && redeclared == nil {
				redeclared = errors.New(fset.Position(te.Pos).String() + ": " + te.Msg + ": the file does not compile, so its commands were not read")
			}
		}}
		_, _ = conf.Check(name, fset, group, info)
		want := im.command.Underlying()
		for _, f := range group {
			names := namesOf(f)
			ast.Inspect(f, func(n ast.Node) bool {
				switch lit := n.(type) {
				case *ast.CompositeLit:
					t := types.Unalias(info.Types[lit].Type)
					if p, isPtr := t.(*types.Pointer); isPtr {
						t = types.Unalias(p.Elem())
					}
					if t != nil && t.Underlying() == want {
						out[lit] = true
					}
					fillElided(lit, lit.Type, names, out)
					if whole && !out[lit] && hasUseKey(lit) && (t == nil || t == types.Typ[types.Invalid]) {
						unknown = append(unknown, lit)
					}
				}
				return true
			})
		}
	}
	for name, group := range byPkg {
		check(name, group, true)
		if len(group) > 1 {
			for _, f := range group {
				check(name, []*ast.File{f}, false)
			}
		}
	}
	if redeclared != nil {
		return out, redeclared
	}
	for _, lit := range unknown {
		if !out[lit] {
			return out, errors.New(fset.Position(lit.Pos()).String() + ": composite literal with a Use field whose type is unknown (a type of another package?): its command was not read")
		}
	}
	return out, nil
}

// hasUseKey reports whether lit has a keyed element whose key is the bare
// identifier Use, the mark of a command literal.
func hasUseKey(lit *ast.CompositeLit) bool {
	for _, el := range lit.Elts {
		if kv, ok := el.(*ast.KeyValueExpr); ok {
			if id, ok := kv.Key.(*ast.Ident); ok && id.Name == "Use" {
				return true
			}
		}
	}
	return false
}

// fillElided reads the elided elements of lit from its written type t: an
// element of an array, slice or map type whose element type is (a pointer to)
// cobra.Command is a command, and so, recursively, is the elided element of an
// elided container.
func fillElided(lit *ast.CompositeLit, t ast.Expr, names importNames, out map[ast.Node]bool) {
	for {
		switch x := t.(type) {
		case *ast.ParenExpr:
			t = x.X
			continue
		case *ast.StarExpr:
			t = x.X
			continue
		}
		break
	}
	switch tt := t.(type) {
	case *ast.SelectorExpr:
		if tt.Sel.Name == "Command" && inSet(tt.X, names.cobra) {
			out[lit] = true
		}
	case *ast.ArrayType:
		for _, el := range lit.Elts {
			if kv, ok := el.(*ast.KeyValueExpr); ok {
				el = kv.Value
			}
			if c, ok := el.(*ast.CompositeLit); ok && c.Type == nil {
				fillElided(c, tt.Elt, names, out)
			}
		}
	case *ast.MapType:
		for _, el := range lit.Elts {
			if kv, ok := el.(*ast.KeyValueExpr); ok {
				if c, ok := kv.Key.(*ast.CompositeLit); ok && c.Type == nil {
					fillElided(c, tt.Key, names, out)
				}
				if c, ok := kv.Value.(*ast.CompositeLit); ok && c.Type == nil {
					fillElided(c, tt.Value, names, out)
				}
			}
		}
	}
}

func scanFile(fset *token.FileSet, f *ast.File, rel string) []Command {
	p := collectPkg([]*ast.File{f})
	p.elided, _ = typedCommands(fset, []*ast.File{f})
	return scanFileWith(fset, f, rel, p)
}

// scanFileWith judges one file with what the whole tree taught: its constants
// and its command-building helpers. Besides the command literals themselves it
// reads every other place a command's name is given: a call of such a helper,
// an assignment to a .Use field, and each string of an Aliases list.
func scanFileWith(fset *token.FileSet, f *ast.File, rel string, p *pkgInfo) []Command {
	names := namesOf(f)
	roots := markRoots(f)
	var out []Command
	add := func(pos token.Pos, use string, ok bool, root bool) {
		out = append(out, Command{
			File:    rel,
			Line:    fset.Position(pos).Line,
			Use:     use,
			Word:    UseWord(use),
			Root:    root,
			Dynamic: !ok,
		})
	}
	elided := p.elided
	ast.Inspect(f, func(n ast.Node) bool {
		c := commandAtNames(n, names)
		if c == nil && elided[n] {
			c = n
		}
		if c != nil {
			use, ok := useOfWith(c, p.consts)
			if !p.ctorLits[c] {
				add(c.Pos(), use, ok, roots[c])
			}
			if cl, isLit := c.(*ast.CompositeLit); isLit {
				for _, el := range cl.Elts {
					kv, isKV := el.(*ast.KeyValueExpr)
					if !isKV || !isIdent(kv.Key, "Aliases") {
						continue
					}
					if al, isList := kv.Value.(*ast.CompositeLit); isList {
						for _, a := range al.Elts {
							s, ok := stringOf(a, p.consts)
							add(a.Pos(), s, ok, false)
						}
					} else {
						add(kv.Value.Pos(), "", false, false)
					}
				}
			}
			return true
		}
		switch x := n.(type) {
		case *ast.AssignStmt:
			for i, l := range x.Lhs {
				if sel, ok := l.(*ast.SelectorExpr); ok && sel.Sel.Name == "Use" && i < len(x.Rhs) {
					use, ok := stringOf(x.Rhs[i], p.consts)
					add(x.Rhs[i].Pos(), use, ok, false)
				}
			}
		case *ast.CallExpr:
			if id, ok := x.Fun.(*ast.Ident); ok {
				if idx, isCtor := p.ctors[id.Name]; isCtor && idx < len(x.Args) {
					use, ok := stringOf(x.Args[idx], p.consts)
					add(x.Args[idx].Pos(), use, ok, false)
				}
			}
		}
		return true
	})
	return out
}
