package main

import (
	"regexp"
	"strings"
	"testing"
)

// Survivors of the first mutsweep of #584's fixes: each case differs in the
// comments the lexer returns when its guard is removed.
func TestR5LexerGuardsChangeWhatIsRead(t *testing.T) {
	for _, c := range []struct{ name, kind, src, want string }{
		{"go raw string ends on a backslash", "c", "s := `a\\` // c1\n", "1:c1"},
		{"rust byte string is not a raw string", "rust", "let s = b\"a\\\" // x\"; // c2\n", "1:c2"},
		{"rust empty byte string is not a raw string", "rust", "let s = b\"\"; // c6\n", "1:c6"},
		{"rust b at the end of a line", "rust", "let x = b\n", ""},
		{"rust r at the end of a line", "rust", "let x = r\n", ""},
		{"rust escaped quote character", "rust", "let c = '\\\"'; // c3 \"q\"\n", "1:c3 \"q\""},
		{"rust apostrophe at the end of a line", "rust", "x = '\n", ""},
		{"rust apostrophes then a quote character", "rust", "'''\"' // c5 \"q\"\n", "1:c5 \"q\""},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := texts(blocksOf(c.kind, []byte(c.src))); got != c.want {
				t.Fatalf("got %q, want %q", got, c.want)
			}
		})
	}
}

func TestR5BuildIgnoredFilesDeclareNothing(t *testing.T) {
	res := []declRe{{re: regexp.MustCompile(`func TestX\(`)}}
	for _, c := range []struct {
		name, file, src string
		want            bool
	}{
		{"plain", "a_test.go", "package a\nfunc TestX(t *T) {}\n", true},
		{"go:build ignore", "a_test.go", "//go:build ignore\n\npackage a\nfunc TestX(t *T) {}\n", false},
		{"+build ignore", "a_test.go", "// +build ignore\n\npackage a\nfunc TestX(t *T) {}\n", false},
		{"ignore after a comment block", "a_test.go", "// Copyright.\n\n//go:build ignore\n\npackage a\nfunc TestX(t *T) {}\n", false},
		{"a directive after the package clause is no constraint", "a_test.go", "package a\n//go:build ignore\nfunc TestX(t *T) {}\n", true},
		{"another tag", "a_test.go", "//go:build linux\n\npackage a\nfunc TestX(t *T) {}\n", true},
		{"not ignore", "a_test.go", "//go:build !ignore\n\npackage a\nfunc TestX(t *T) {}\n", true},
		{"a malformed constraint", "a_test.go", "//go:build (\n\npackage a\nfunc TestX(t *T) {}\n", true},
		{"only Go files read the constraint", "a_test.py", "//go:build ignore\nfunc TestX(t *T) {}\n", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := declaredInCode(c.file, []byte(c.src), res, "TestX"); got != c.want {
				t.Fatalf("declaredInCode = %v, want %v", got, c.want)
			}
		})
	}
}

func TestR5TooManyCandidateFilesIsRefused(t *testing.T) {
	read := func(string) ([]byte, error) { return nil, nil }
	res := []declRe{{re: regexp.MustCompile(`func TestX\(`)}}
	out := []byte(strings.Repeat("h:a.go\x00", maxCandidates+1))
	if _, err := declaredInAny(out, "h:", read, res, "TestX"); err == nil {
		t.Fatal("more than maxCandidates files were read")
	}
	out = []byte(strings.Repeat("h:a.go\x00", maxCandidates))
	if found, err := declaredInAny(out, "h:", read, res, "TestX"); err != nil || found {
		t.Fatalf("exactly maxCandidates files: found %v, err %v", found, err)
	}
}
