package main

import (
	"go/ast"
	"go/token"
	"testing"
)

// stringOf reads a string literal and nothing else of kind BasicLit: a char
// literal unquotes to a string too, so only the kind check refuses it.
func TestUseOfReadsOnlyStringLiterals(t *testing.T) {
	for _, lit := range []*ast.BasicLit{
		{Kind: token.CHAR, Value: `'a'`},
		{Kind: token.INT, Value: `1`},
	} {
		n := &ast.CompositeLit{Elts: []ast.Expr{&ast.KeyValueExpr{Key: ast.NewIdent("Use"), Value: lit}}}
		if s, ok := useOf(n); ok {
			t.Fatalf("%v literal %s read as the string %q", lit.Kind, lit.Value, s)
		}
	}
	bad := &ast.CompositeLit{Elts: []ast.Expr{&ast.KeyValueExpr{Key: ast.NewIdent("Use"), Value: &ast.BasicLit{Kind: token.STRING, Value: `"unterminated`}}}}
	if s, ok := useOf(bad); ok {
		t.Fatalf("unquotable literal read as %q", s)
	}
}

func TestStringOfReadsOnlyStringLiterals(t *testing.T) {
	if s, ok := stringOf(&ast.BasicLit{Kind: token.STRING, Value: `"a-b"`}, nil); !ok || s != "a-b" {
		t.Fatalf("string literal: got %q, %v", s, ok)
	}
	for _, lit := range []*ast.BasicLit{
		{Kind: token.CHAR, Value: `'a'`},
		{Kind: token.INT, Value: `1`},
		{Kind: token.STRING, Value: `"unterminated`},
	} {
		if s, ok := stringOf(lit, nil); ok {
			t.Fatalf("%v literal %s read as the string %q", lit.Kind, lit.Value, s)
		}
	}
}
