package main

import (
	"go/build/constraint"
	"go/parser"
	"go/token"
	"testing"
)

// Round 19 (from the round 18 review): only an error-free parse of exactly the
// tag `ignore` may be skipped. constraint.Parse("//go:build ignore )") returns the
// TagExpr ignore AND an error: dropping the error check in constraintLine would
// call that invalid line "never built".
func TestR19InvalidGoBuildLineIsNotIgnore(t *testing.T) {
	x, err := constraint.Parse("//go:build ignore )")
	if x == nil || err == nil {
		t.Fatalf("premise: Parse returns an expression and an error for an invalid line, got %#v, %v", x, err)
	}
	src := []byte("//go:build ignore )\n\npackage a\n\nfunc (\n")
	if neverBuilt(src) {
		t.Errorf("an invalid //go:build line was called never built")
	}
	fset := token.NewFileSet()
	f, perr := parser.ParseFile(fset, "x.go", src, parser.PackageClauseOnly|parser.ParseComments)
	if perr != nil || f == nil {
		t.Fatalf("premise: the package clause parses: %v", perr)
	}
	if e := constraintLine(fset, f); e != nil {
		t.Errorf("constraintLine returned %v for an invalid line, want nil", e)
	}
}

// A package clause that does not parse is never "ignore".
func TestR19UnparsablePackageClauseIsNotIgnore(t *testing.T) {
	for _, s := range []string{
		"//go:build ignore\n\npackage 1\n",
		"//go:build ignore\n\npackage\n",
		"//go:build ignore\n\npackage a b\n",
	} {
		if neverBuilt([]byte(s)) {
			t.Errorf("%q: called never built", s)
		}
	}
	if !neverBuilt([]byte("//go:build ignore\n\npackage a\n")) {
		t.Error("the plain ignore convention is no longer skipped")
	}
}
