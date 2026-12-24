// Copyright (c) the go-fleettools authors.
// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"testing"
)

// skipBefore is scanFile's node filter as it stood before it asked cmdExpr
// once: two early returns (not an expression; a unary expression) ahead of
// the identity check. It is kept here, not in scan.go, as the reference the
// current filter must agree with.
func skipBefore(n ast.Node) bool {
	e, isExpr := n.(ast.Expr)
	if !isExpr {
		return true
	}
	if _, isUnary := e.(*ast.UnaryExpr); isUnary {
		return true
	}
	c := cmdExpr(e)
	return c == nil || c != n
}

// skipNow is scanFile's node filter as it is: the function scanFile calls.
func skipNow(n ast.Node) bool {
	return commandAt(n) == nil
}

// equivSource holds every shape cmdExpr looks through or recognises (paren,
// &, composite literal, cli.New / hcli.New call), the unary operators it does
// not look through, and statements, declarations and a file node, which are
// not expressions.
const equivSource = `package p

import (
	"github.com/spf13/cobra"
	cli "x/hcli"
	hcli "x/hcli"
)

var a = &cobra.Command{Use: "a b"}
var b = (&cobra.Command{Use: "c d"})
var c = cobra.Command{Use: "e"}
var d = ((cobra.Command{Use: "f"}))
var e = cli.New("g h")
var f = hcli.New("i")
var g = &(cobra.Command{Use: "j"})
var h = -1
var i = !true
var j = <-ch
var k = ^0
var l = *ptr
var m = &x
var n = &other.Command{}
var o = cli.New()
var p = other.New("k")
var q = &[]int{1}

func RootCmd() *cobra.Command {
	r := &cobra.Command{Use: "root"}
	for range 1 {
		if true {
			return r
		}
	}
	return cli.New("z")
}
`

// TestScanFileFilterIsEquivalentToTheGuardedOne asserts on every node of a
// file that covers each case cmdExpr distinguishes that the filter scanFile
// uses now skips exactly the nodes the filter with the two removed guards
// skipped: the guards were not refusals of their own, only cases the
// identity check already answers.
func TestScanFileFilterIsEquivalentToTheGuardedOne(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "p.go", equivSource, 0)
	if err != nil {
		t.Fatal(err)
	}
	var nodes, kept, unary, nonExpr int
	ast.Inspect(f, func(n ast.Node) bool {
		if n == nil {
			return true
		}
		nodes++
		if _, ok := n.(*ast.UnaryExpr); ok {
			unary++
		}
		if _, ok := n.(ast.Expr); !ok {
			nonExpr++
		}
		before, now := skipBefore(n), skipNow(n)
		if before != now {
			t.Errorf("%s: %T: skipped before=%v now=%v", fset.Position(n.Pos()), n, before, now)
		}
		if !now {
			kept++
		}
		return true
	})
	// Witnesses that the file exercised both removed branches and the kept
	// path: a file that reached none of them would agree vacuously.
	if unary < 8 || nonExpr < 10 {
		t.Fatalf("file too thin: %d unary, %d non-expression nodes", unary, nonExpr)
	}
	// a, b, c, d, e, f, g, the root literal and its cli.New: 9 commands.
	if kept != 9 {
		t.Fatalf("kept %d of %d nodes, want 9", kept, nodes)
	}
}

// TestCmdExprNeverAnswersItsOwnUnaryOrNil states the property the equivalence
// rests on directly: cmdExpr answers nil for no expression, and never answers
// a unary expression with that expression itself, whatever it wraps.
func TestCmdExprNeverAnswersItsOwnUnaryOrNil(t *testing.T) {
	if got := cmdExpr(nil); got != nil {
		t.Fatalf("cmdExpr(nil) = %T, want nil", got)
	}
	lit := &ast.CompositeLit{Type: &ast.SelectorExpr{X: ast.NewIdent("cobra"), Sel: ast.NewIdent("Command")}}
	for _, op := range []token.Token{token.AND, token.SUB, token.NOT, token.XOR, token.ARROW, token.ADD, token.TILDE} {
		u := &ast.UnaryExpr{Op: op, X: lit}
		if got := cmdExpr(u); got == ast.Node(u) {
			t.Errorf("cmdExpr(%s lit) answered the unary itself", op)
		}
	}
}
