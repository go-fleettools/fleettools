package main

import (
	"strings"
	"testing"
)

// A declaration inside a multi-line string is text. The Go specification
// ("String literals") lets a raw string span lines; Python's lexical analysis
// ("Triple-quoted strings") does the same.
func TestR3DeclarationInsideAMultiLineStringHoldsNothing(t *testing.T) {
	for name, c := range map[string]struct{ file, body string }{
		"go raw":         {"a_test.go", "package a\n\nvar s = `\nfunc TestGhost(t *testing.T) {}\n`\n"},
		"go raw opening": {"a_test.go", "package a\n\nvar s = `x\nfunc TestGhost(t *testing.T) {}\n`\n"},
		"py double":      {"test_a.py", "s = \"\"\"\ndef TestGhost():\n    pass\n\"\"\"\n"},
		"py single":      {"test_a.py", "s = '''x\ndef TestGhost():\n    pass\n'''\n"},
	} {
		r := newRepo(t)
		r.write("a.go", "package a\n")
		base := r.commit("base")
		r.write("a.go", "package a\n// This always fails the build, held by TestGhost.\n")
		r.write(c.file, c.body)
		head := r.commit("c")
		fs, err := analyze(gitSource{r.dir, base, head})
		if err != nil || rules(fs) != "absolute,held-by-missing" {
			t.Errorf("%s: a declaration in a string holds the claim: %q %v", name, rules(fs), err)
		}
	}
	// Code after the string closes still holds.
	r := newRepo(t)
	r.write("a.go", "package a\n")
	base := r.commit("base")
	r.write("a.go", "package a\n// This always fails the build, held by TestReal.\n")
	r.write("a_test.go", "package a\n\nvar s = `x\ny`\n\nfunc TestReal(t *testing.T) {}\n")
	head := r.commit("c")
	if fs, err := analyze(gitSource{r.dir, base, head}); err != nil || len(fs) != 0 {
		t.Errorf("a declared test after a raw string does not hold: %v %v", fs, err)
	}
}

func TestR3StringLines(t *testing.T) {
	for _, c := range []struct {
		kind, src string
		want      string
	}{
		{"c", "a := `x\ny\nz` + `q`\nb\n", "2,3"},
		{"c", "a := \"`\"\nb\n", ""},
		{"py", "s = \"\"\"x\ny\n\"\"\" # c\nz\n", "2,3"},
		{"py", "s = '''x\\''''\ny\n", ""},
		{"py", "s = \"\"\"a\"\"\"\nb\n", ""},
		{"py", "s = '''\n\"\"\"\nstill\n'''\nout\n", "2,3,4"},
		{"hash", "a\nb\n", ""},
	} {
		got := stringLines(c.kind, []byte(c.src))
		var ls []string
		for n := 1; n <= 10; n++ {
			if got.has(n) {
				ls = append(ls, string(rune('0'+n)))
			}
		}
		if g := strings.Join(ls, ","); g != c.want {
			t.Errorf("%s %q: string lines %q, want %q", c.kind, c.src, g, c.want)
		}
	}
}

// An unpaired quote leaves the line unmasked, so a claim on it is found.
func TestR3UnpairedQuoteHidesNoClaim(t *testing.T) {
	for _, c := range []struct {
		text string
		want string
	}{
		{`a 3.5" disk, this always fails "x"`, "always"},
		{"a ` tick, this always fails `x`", "always"},
		{`this always fails "x" and "y"`, "always"},
		{`he said "this always fails" here`, ""},
		{"a `this always fails` here", ""},
		{`3.5" disk, no escape from the "x"`, "no escape"},
	} {
		w, _ := claimsOf(c.text)
		if !strings.EqualFold(w, c.want) {
			t.Errorf("%q: claim %q, want %q", c.text, w, c.want)
		}
	}
}

// HCL and Python start a comment at a # outside a string wherever it stands;
// the HCL native syntax specification ("Comments") and Python's lexical
// analysis ("Comments") say so. A # inside a string is not one.
func TestR3HashAfterANonBlank(t *testing.T) {
	for _, c := range []struct{ kind, src, want string }{
		{"hcl", "x = 1# always fails\n", "1:always fails"},
		{"hcl", "x = f(1)# always\n", "1:always"},
		{"hcl", "x = \"a#b\"\n", ""},
		{"py", "x = 1# always fails\n", "1:always fails"},
		{"py", "x = 'a#b'\n", ""},
		{"py", "s = \"\"\"a # b\nc # d\n\"\"\" # e\n", "3:e"},
		{"hash", "x: a#b\n", ""},
		{"hash", "echo $# ${#x}\n", ""},
	} {
		var out []string
		for _, b := range blocksOf(c.kind, []byte(c.src)) {
			for _, s := range b.segs {
				out = append(out, itoa(s.line)+":"+s.text)
			}
		}
		if g := strings.Join(out, "|"); g != c.want {
			t.Errorf("%s %q: segments %q, want %q", c.kind, c.src, g, c.want)
		}
	}
	if kindOf("a.py") != "py" {
		t.Error("a .py file is the py kind")
	}
}

func itoa(n int) string {
	if n < 10 {
		return string(rune('0' + n))
	}
	return itoa(n/10) + string(rune('0'+n%10))
}
