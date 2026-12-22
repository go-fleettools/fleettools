// Copyright (c) the go-fleettools authors.
// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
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

// Scan parses every non-test Go file under dir (no build, no type check) and
// returns the cobra commands it declares. Whatever could not be read is
// returned in unread: a file that does not parse is never counted as clean.
func Scan(dir string) (cmds []Command, unread []string) {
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
		cmds = append(cmds, scanFile(fset, f, filepath.ToSlash(rel))...)
		return nil
	})
	if werr != nil {
		unread = append(unread, dir+": "+werr.Error())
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
func cmdExpr(e ast.Expr) ast.Node {
	switch x := e.(type) {
	case *ast.ParenExpr:
		return cmdExpr(x.X)
	case *ast.UnaryExpr:
		if x.Op == token.AND {
			return cmdExpr(x.X)
		}
	case *ast.CompositeLit:
		if sel, ok := x.Type.(*ast.SelectorExpr); ok && sel.Sel.Name == "Command" && isIdent(sel.X, "cobra") {
			return x
		}
	case *ast.CallExpr:
		if sel, ok := x.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "New" &&
			(isIdent(sel.X, "cli") || isIdent(sel.X, "hcli")) && len(x.Args) > 0 {
			return x
		}
	}
	return nil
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
						if c := cmdExpr(vs.Values[i]); c != nil {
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
				if r, ok := n.(*ast.ReturnStmt); ok {
					for _, e := range r.Results {
						if id, ok := e.(*ast.Ident); ok {
							returned[id.Name] = true
						} else if c := cmdExpr(e); c != nil {
							root[c] = true
						}
					}
				}
				return true
			})
			ast.Inspect(d.Body, func(n ast.Node) bool {
				switch s := n.(type) {
				case *ast.AssignStmt:
					for i, l := range s.Lhs {
						if id, ok := l.(*ast.Ident); ok && i < len(s.Rhs) && returned[id.Name] {
							if c := cmdExpr(s.Rhs[i]); c != nil {
								root[c] = true
							}
						}
					}
				case *ast.ValueSpec:
					for i, id := range s.Names {
						if i < len(s.Values) && returned[id.Name] {
							if c := cmdExpr(s.Values[i]); c != nil {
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
	lit, isLit := e.(*ast.BasicLit)
	if !isLit || lit.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(lit.Value)
	if err != nil {
		return "", false
	}
	return s, true
}

// commandAt answers the command node n is, or nil. A node that only wraps a
// command (&, parentheses) answers nil: the literal under it is visited on its
// own, so each command is counted once. A statement or a file is not an
// expression and cmdExpr(nil) is nil; cmdExpr never answers a unary with
// itself. TestScanFileFilterIsEquivalentToTheGuardedOne holds this filter
// equal to the one with explicit "not an expression" and "unary" guards.
func commandAt(n ast.Node) ast.Node {
	e, _ := n.(ast.Expr)
	c := cmdExpr(e)
	if c == nil || c != n {
		return nil
	}
	return c
}

func scanFile(fset *token.FileSet, f *ast.File, rel string) []Command {
	roots := markRoots(f)
	var out []Command
	ast.Inspect(f, func(n ast.Node) bool {
		c := commandAt(n)
		if c == nil {
			return true
		}
		use, ok := useOf(c)
		out = append(out, Command{
			File:    rel,
			Line:    fset.Position(c.Pos()).Line,
			Use:     use,
			Word:    UseWord(use),
			Root:    roots[c],
			Dynamic: !ok,
		})
		return true
	})
	return out
}
