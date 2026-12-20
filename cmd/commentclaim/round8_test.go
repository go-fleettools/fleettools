package main

import (
	"strings"
	"testing"
)

// Round 8 of #584: each case reads a different comment (or none), or refuses a
// file it should read, when its fix is taken out.
func TestR8LexerReadsWhatTheReviewerHid(t *testing.T) {
	for _, c := range []struct{ name, kind, src, want string }{
		// JSX: the / of a self-closing tag is not a regular expression.
		{"jsx self-closing after an attribute", "js", "const a = <C v={x} /> // it's c1\n", "1:it's c1"},
		{"jsx self-closing after a spread", "js", "const a = <F {...p} /> // it's c2\n", "1:it's c2"},
		{"jsx self-closing after a string attribute", "js", "const a = <C v=\"a\" /> // it's c3\n", "1:it's c3"},
		{"a regex that starts with > is still one", "js", "x = s.split(/>'/) // it's c4\n", "1:it's c4"},
		// Rust: an ordinary string spans lines.
		{"rust string spans lines", "rust", "let s = \"a // not\nb\"; // it's c1\n", "2:it's c1"},
		{"rust string continued by a backslash", "rust", "let s = \"a \\\n // not\";\n// c2\n", "3:c2"},
		{"rust string spans lines, CRLF", "rust", "let s = \"a // not\r\nb\"; // it's c3\r\n", "2:it's c3"},
		// C++ raw strings.
		{"c++ raw string on one line", "cc", "auto s = R\"x(a // not \" b)x\"; // it's c1\n", "1:it's c1"},
		{"c++ raw string spans lines", "cc", "auto s = R\"(\nhello // not\n)\";\n// c2\n", "4:c2"},
		{"c++ u8R raw string", "cc", "auto s = u8R\"d(a // not)d\"; // c3\n", "1:c3"},
		{"an identifier ending in R is no raw string", "cc", "f(FOOR\"a\"); // c4 (\n", "1:c4 ("},
		{"an ordinary string with a paren is no raw string", "cc", "x = \"a(b\" // it's c5\n", "1:it's c5"},
		{"a string at column 0 with a paren is no raw string", "cc", "\"a(b\" // c6\n", "1:c6"},
		{"an L string with a paren is no raw string", "cc", "x = L\"a(b\" // c7\n", "1:c7"},
		{"a 16 character delimiter is a raw string", "cc", "x = R\"1234567890123456(a // not)1234567890123456\"; // c8\n", "1:c8"},
		{"a 17 character delimiter is no raw string", "cc", "x = R\"12345678901234567(x\" // it's c9\n", "1:it's c9"},
		// A backslash at the end of a line continues a string in JavaScript.
		{"js string continued by a backslash", "js", "s = \"abc \\\n // not\n\"; // it's c1\n", "3:it's c1"},
		{"js string continued, CRLF", "js", "s = \"abc \\\r\n // not\r\n\"; // c2\r\n", "3:c2"},
		{"js single-quoted string continued", "js", "s = 'abc \\\n // not\n'; // c3\n", "3:c3"},
		{"js stray quote with no backslash stays a character", "js", "a = \"b // c4\n", "1:c4"},
		// Python: a string continued by a backslash.
		{"python continued string hides a #", "py", "x = 'abc \\\n# not a comment'\n# real\n", "3:real"},
		{"python continued string, CRLF", "py", "x = 'abc \\\r\n# not'\r\n# real\r\n", "3:real"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := texts(blocksOf(c.kind, []byte(c.src))); got != c.want {
				t.Fatalf("got %q, want %q", got, c.want)
			}
		})
	}
}

// A Rust file that ends inside a string was not understood.
func TestR8ARustStringOpenAtTheEndIsRefused(t *testing.T) {
	_, err := analyze(whole("a.rs", "let s = \"a\n"))
	if err == nil || !strings.Contains(err.Error(), "could not lex a.rs") {
		t.Fatalf("analyze err = %v, want could not lex a.rs", err)
	}
}

// Valid Python is never refused.
func TestR8ValidPythonIsNotRefused(t *testing.T) {
	for _, c := range []string{
		"x = 'abc \\\n', 1\n",                   // the next line's quote follows punctuation
		"x = 'abc \\\r\ndef'\r\n",               // a CRLF file
		"x = 'abc \\\r\n', 1\r\n",               // both
		"x = 'a' \\\r\n    'b'\r\n",             // an implicit concatenation, CRLF
		"x = f'{d['a']}'\n",                     // PEP 701: the outer quote reused in {…}
		"x = f\"{d[\"a\"]}\" + 'it' + f'{y}'\n", // PEP 701 mixed
		"x = rf\"{d[\"k\"]['z']}\"\n",
	} {
		if _, err := analyze(whole("a.py", c)); err != nil {
			t.Errorf("%q: valid code was refused: %v", c, err)
		}
	}
	// The line that ends a continued string must not close early or late.
	for _, c := range []struct{ src, want string }{
		{"x = 'a \\\n b \\\n c' # c1\n", "3:c1"},
	} {
		if got := texts(blocksOf("py", []byte(c.src))); got != c.want {
			t.Errorf("%q: got %q, want %q", c.src, got, c.want)
		}
	}
	// A continuation that never closes is still refused.
	_, err := analyze(whole("a.py", "x = 'a \\\nb\ny = 1\n"))
	if err == nil || !strings.Contains(err.Error(), "could not lex a.py") {
		t.Errorf("analyze err = %v, want could not lex a.py", err)
	}
}
