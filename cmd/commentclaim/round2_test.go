package main

import (
	"errors"
	"regexp"
	"strings"
	"testing"
)

// A stray quote on one line must not hide the claim on the lines after it,
// whether the stray quote is on an added line or on an old one.
func TestR2StrayQuoteDoesNotMaskTheNextLine(t *testing.T) {
	for name, src := range map[string]string{
		"inch":     "// Accepts a 3.5\" floppy image.\n// The parser always refuses a truncated header.\n// Use \"strict\" mode.\n",
		"backtick": "// Run `go test\n// This always fails the build.\n// ./...` first.\n",
	} {
		fs, err := analyze(whole("a.go", src))
		if err != nil || len(fs) == 0 {
			t.Errorf("%s: claim on line 2 masked: %v %v", name, fs, err)
		}
	}
	f := whole("a.go", "// A 3.5\" disk.\n// This always fails the build.\n// See \"x\".\n")
	f.added["a.go"] = lineSetOf(2)
	if fs, err := analyze(f); err != nil || len(fs) != 1 || fs[0].line != 2 {
		t.Errorf("old line's stray quote masks an added claim: %v %v", fs, err)
	}
}

// git appends a TAB to the +++ header of a path that holds a space (measured:
// "+++ b/d d/x.go<TAB>"), and C-quotes a path with a TAB, a quote or a
// backslash. Each must be read, and none may be skipped.
func TestR2PathsGitWritesSpecially(t *testing.T) {
	for _, name := range []string{"my dir/a.go", "my file.go", "tab\tname.go", "q\"uote.go", "back\\slash.go", "é accent.go"} {
		r := newRepo(t)
		r.write(name, "package a\n")
		base := r.commit("base")
		r.write(name, "package a\n// This always fails the build.\n")
		head := r.commit("c")
		fs, err := analyze(gitSource{r.dir, base, head})
		if err != nil || len(fs) != 1 || fs[0].file != name {
			t.Errorf("%q: want one finding in that file, got %v %v", name, fs, err)
		}
	}
}

func TestR2ParseDiffReadsTheTabAfterAName(t *testing.T) {
	const d = "diff --git a/d d/x.go b/d d/x.go\nindex 1..2 100644\n--- a/d d/x.go\t\n+++ b/d d/x.go\t\n@@ -1,0 +2 @@ a\n+b\n"
	got, err := parseDiff([]byte(d))
	if err != nil || !got["d d/x.go"].has(2) || len(got) != 1 {
		t.Fatalf("%v %v", got, err)
	}
}

// A header the parser cannot name is refused, not skipped.
func TestR2ParseDiffRefusesAHeaderItCannotName(t *testing.T) {
	for _, d := range []string{
		"+++ x.go\n@@ -1,0 +1 @@\n+b\n",          // no b/ prefix
		"+++ \"b/x\\q.go\"\n@@ -1,0 +1 @@\n+b\n", // a quote that does not unquote
	} {
		if got, err := parseDiff([]byte(d)); err == nil {
			t.Errorf("%q: read as %v", d, got)
		}
	}
}

// HCL accepts // and /* */ as well as #.
func TestR2HCLComments(t *testing.T) {
	for _, src := range []string{
		"// This always fails the build.\nx = 1\n",
		"/* This always fails the build. */\nx = 1\n",
		"/*\n * This always fails the build.\n */\nx = 1\n",
		"x = 1 // This always fails the build.\n",
		"# This always fails the build.\nx = 1\n",
	} {
		for _, name := range []string{"a.hcl", "a.tf", "a.tfvars"} {
			if fs, err := analyze(whole(name, src)); err != nil || len(fs) == 0 {
				t.Errorf("%s %q: %v %v", name, src, fs, err)
			}
		}
	}
	// A // inside a string is a URL and not a comment.
	if fs, err := analyze(whole("a.tf", "u = \"http://always.example/impossible\"\n")); err != nil || len(fs) != 0 {
		t.Errorf("string read as a comment: %v %v", fs, err)
	}
	if fs, err := analyze(whole("a.yml", "u: a // always\n")); err != nil || len(fs) != 0 {
		t.Errorf("// is not a YAML comment: %v %v", fs, err)
	}
}

// lexHash is linear on a line made of unterminated quotes whose every closer
// is escaped: 64K of them took 2.34 s when each quote rescanned the line.
// The bound is on the bytes the quote scanners read (quoteScans), not on the wall
// clock: a count is exact at any load, and a quadratic lexer reads n*n/2 bytes.
func TestR2HashLexerIsLinearOnEscapedQuotes(t *testing.T) {
	shapes := map[string]func(n int) string{
		"double":  func(n int) string { return "\"" + strings.Repeat("\\\"", n) },
		"single":  func(n int) string { return "'" + strings.Repeat("\\'", n) },
		"mixed":   func(n int) string { return "\"'" + strings.Repeat("\\\"\\'", n/2) },
		"nesting": func(n int) string { return strings.Repeat("\"'", n) },
	}
	scans := func(kind, line string) int {
		quoteScans = 0
		blocksOf(kind, []byte(line+"\n"))
		return quoteScans
	}
	for name, shape := range shapes {
		for _, kind := range []string{"hash", "hcl"} {
			small, big := shape(1<<14), shape(1<<15)
			a, b := scans(kind, small), scans(kind, big)
			if a > 4*len(small) || b > 4*len(big) {
				t.Errorf("%s %s: read %d of %d bytes and %d of %d: more than 4 per byte", kind, name, a, len(small), b, len(big))
			}
			if b > 2*a+64 {
				t.Errorf("%s %s: doubling the line took the scans from %d to %d", kind, name, a, b)
			}
		}
	}
}

// The linear lexer still finds the comment that follows quotes that never close.
func TestR2HashLexerFindsACommentAfterUnclosedQuotes(t *testing.T) {
	for _, l := range []string{"x \"a \\\" b # always\n", "x 'a \\' b # always\n", "\"' \" ' # always\n"} {
		for _, kind := range []string{"hash", "hcl"} {
			if bs := blocksOf(kind, []byte(l)); len(bs) != 1 || !strings.Contains(bs[0].segs[0].text, "always") {
				t.Errorf("%s %q: %v", kind, l, bs)
			}
		}
	}
}

// A declaration inside a block comment declares nothing, so it holds nothing.
func TestR2DeclarationInsideABlockCommentHoldsNothing(t *testing.T) {
	for name, test := range map[string]string{
		"block":    "package a\n\n/*\nfunc TestGhost(t *testing.T) {}\n*/\n",
		"opening":  "package a\n\n/* start\nfunc TestGhost(t *testing.T) {}\nend */\n",
		"one line": "package a\n\n/* func TestGhost(t *testing.T) {} */\n",
	} {
		r := newRepo(t)
		r.write("a.go", "package a\n")
		base := r.commit("base")
		r.write("a.go", "package a\n// This always fails the build, held by TestGhost.\n")
		r.write("a_test.go", test)
		head := r.commit("c")
		fs, err := analyze(gitSource{r.dir, base, head})
		if err != nil || rules(fs) != "absolute,held-by-missing" {
			t.Errorf("%s: a commented-out declaration holds the claim: %q %v", name, rules(fs), err)
		}
	}
	// The same declaration in code still holds.
	r := newRepo(t)
	r.write("a.go", "package a\n")
	base := r.commit("base")
	r.write("a.go", "package a\n// This always fails the build, held by TestReal.\n")
	r.write("a_test.go", "package a\n\n/* note */\nfunc TestReal(t *testing.T) {}\n")
	head := r.commit("c")
	if fs, err := analyze(gitSource{r.dir, base, head}); err != nil || len(fs) != 0 {
		t.Errorf("a declared test does not hold: %v %v", fs, err)
	}
}

func TestR2DeclaredInAnyRefusesWhatItCannotRead(t *testing.T) {
	res := []declRe{{re: regexp.MustCompile(`func TestX\(`)}}
	read := func(f string) ([]byte, error) {
		if f == "bad_test.go" {
			return nil, errors.New("unreadable")
		}
		return []byte("func TestX(t *testing.T) {}\n"), nil
	}
	if ok, err := declaredInAny([]byte("HEAD:a_test.go\x00"), "HEAD:", read, res, "TestX"); err != nil || !ok {
		t.Errorf("a named file declaring the test: %v %v", ok, err)
	}
	if ok, err := declaredInAny([]byte("a_test.go\x00"), "HEAD:", read, res, "TestX"); err == nil || ok || !strings.Contains(err.Error(), "does not start with") {
		t.Errorf("a name without the prefix must be refused: %v %v", ok, err)
	}
	if ok, err := declaredInAny([]byte("HEAD:bad_test.go\x00"), "HEAD:", read, res, "TestX"); err == nil || ok || !strings.Contains(err.Error(), "unreadable") {
		t.Errorf("an unreadable file must be refused: %v %v", ok, err)
	}
}

func TestR2ParseDiffNamesTheUnquoteError(t *testing.T) {
	_, err := parseDiff([]byte("+++ \"b/x\\q.go\"\n"))
	if err == nil || !strings.Contains(err.Error(), "invalid syntax") {
		t.Errorf("the unquote failure must be the reported cause: %v", err)
	}
}

// A name that is not an identifier is no holder, even when, read as a regexp,
// it would match a real declaration.
func TestR2HasTestRefusesANonIdentifierName(t *testing.T) {
	r := newRepo(t)
	r.write("a_test.go", "package a\n\nfunc TestReal(t *testing.T) {}\n")
	head := r.commit("c")
	g := gitSource{r.dir, head, head}
	for _, n := range []string{"Test.*", "TestReal|x", "TestRea."} {
		if ok, err := g.HasTest(n); ok || err != nil {
			t.Errorf("%q: %v %v", n, ok, err)
		}
	}
	if ok, err := g.HasTest("TestReal"); !ok || err != nil {
		t.Errorf("TestReal: %v %v", ok, err)
	}
}
