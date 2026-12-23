// Copyright (c) the go-fleettools authors.
// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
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
		fset := token.NewFileSet()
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

// elidedCommands answers the literals whose type is left out because the
// enclosing slice, array or map says it: []*cobra.Command{{Use: "x"}}.
func elidedCommands(f *ast.File, names importNames) map[ast.Node]bool {
	out := map[ast.Node]bool{}
	isCmdType := func(e ast.Expr) bool {
		if s, ok := e.(*ast.StarExpr); ok {
			e = s.X
		}
		sel, ok := e.(*ast.SelectorExpr)
		return ok && sel.Sel.Name == "Command" && inSet(sel.X, names.cobra)
	}
	// A type declared in this file under a name, at any scope, stands for
	// what it is declared as. Two declarations of one name are both kept.
	named := map[string][]ast.Expr{}
	ast.Inspect(f, func(n ast.Node) bool {
		if ts, ok := n.(*ast.TypeSpec); ok {
			named[ts.Name.Name] = append(named[ts.Name.Name], ts.Type)
		}
		return true
	})
	// resolve answers the types e can stand for once pointers and names
	// declared in this file are followed; a visited set ends a cycle of names.
	resolve := func(e ast.Expr) []ast.Expr {
		var res []ast.Expr
		seen := map[string]bool{}
		var walk func(e ast.Expr)
		walk = func(e ast.Expr) {
			for {
				if s, isStar := e.(*ast.StarExpr); isStar {
					e = s.X
				} else if p, isParen := e.(*ast.ParenExpr); isParen {
					e = p.X
				} else {
					break
				}
			}
			id, isID := e.(*ast.Ident)
			if !isID {
				res = append(res, e)
				return
			}
			if seen[id.Name] {
				return
			}
			seen[id.Name] = true
			for _, d := range named[id.Name] {
				walk(d)
			}
		}
		walk(e)
		return res
	}
	isCmdElem := func(e ast.Expr) bool {
		for _, r := range resolve(e) {
			if isCmdType(r) {
				return true
			}
		}
		return false
	}
	// mark walks one container literal whose type is t: each type-less
	// element is a command when t's element type is cobra.Command, and a
	// container of the next level (a slice of slices, a map of slices)
	// otherwise.
	var mark func(cl *ast.CompositeLit, t ast.Expr)
	mark = func(cl *ast.CompositeLit, t ast.Expr) {
		for _, rt := range resolve(t) {
			var elem, key ast.Expr
			switch tt := rt.(type) {
			case *ast.ArrayType:
				elem = tt.Elt
			case *ast.MapType:
				elem, key = tt.Value, tt.Key
			default:
				continue
			}
			// one reads a type-less literal standing for a value of type typ.
			one := func(e ast.Expr, typ ast.Expr) {
				lit, isLit := e.(*ast.CompositeLit)
				if !isLit || lit.Type != nil {
					return
				}
				if isCmdElem(typ) {
					out[lit] = true
				} else {
					mark(lit, typ)
				}
			}
			for _, el := range cl.Elts {
				if kv, isKV := el.(*ast.KeyValueExpr); isKV {
					if key != nil {
						one(kv.Key, key)
					}
					el = kv.Value
				}
				one(el, elem)
			}
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		if cl, ok := n.(*ast.CompositeLit); ok && cl.Type != nil {
			mark(cl, cl.Type)
		}
		return true
	})
	return out
}

func scanFile(fset *token.FileSet, f *ast.File, rel string) []Command {
	return scanFileWith(fset, f, rel, collectPkg([]*ast.File{f}))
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
	elided := elidedCommands(f, names)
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
