package main

import (
	"strings"
	"testing"
)

// Round 7 of #584: each case reads a different comment (or none) when its fix
// is taken out.
func TestR7LexerReadsWhatTheReviewerHid(t *testing.T) {
	for _, c := range []struct{ name, kind, src, want string }{
		// JSX: the / of </x> is not a regular expression.
		{"jsx closing tag then a comment", "js", "const a = <b>x</b>; // it's c1\n", "1:it's c1"},
		{"jsx closing tag then a child comment", "js", "const a = <a>x</a>{/* c2 */}\n", "1:c2"},
		// A / after a keyword that expects an operand starts a regex.
		{"regex after return", "js", "f = () => { return /'/.test(s) } // it's c3\n", "1:it's c3"},
		{"regex after typeof", "js", "x = typeof /'/ // it's c4\n", "1:it's c4"},
		{"regex after case", "js", "case /'/.test(s): // it's c5\n", "1:it's c5"},
		{"regex after yield", "js", "yield /'/.test(s) // it's c6\n", "1:it's c6"},
		{"division after a property named like a keyword", "js", "a = o.return / 2 // it's c7\n", "1:it's c7"},
		{"division after a word ending in a keyword", "js", "a = bin / 2 // it's c8\n", "1:it's c8"},
		{"division after a word starting with a keyword", "js", "a = inner / 2 // it's c9\n", "1:it's c9"},
		{"division after a $ word", "js", "a = $in / 2 // it's c10\n", "1:it's c10"},
		// Python string prefixes.
		{"python r prefix", "py", "x = r'a ' # it's c1\n", "1:it's c1"},
		{"python b prefix", "py", "x = b'a ' # it's c2\n", "1:it's c2"},
		{"python rb prefix", "py", "x = rb'a ' # it's c3\n", "1:it's c3"},
		{"python BR prefix", "py", "x = BR'a ' # it's c4\n", "1:it's c4"},
		{"python f prefix", "py", "x = f'a ' # it's c5\n", "1:it's c5"},
		{"python an identifier is not a prefix", "py", "x = bar'a ' # c6\n", "1:c6"},
		// Shell: \' outside quotes is a character.
		{"shell escaped quote", "hash", "echo \\' # it's c1\n", "1:it's c1"},
		{"shell escaped hash is no comment", "hash", "echo \\# c2\n", ""},
		{"shell quote after an escaped backslash", "hash", "echo \\\\'a' # c3\n", "1:c3"},
		// Kotlin: the quotes before the closing """ are content.
		{"kotlin closing four quotes", "kotlin", "val s = \"\"\"a\"\"\"\" // it's \"c1\" end\n", "1:it's \"c1\" end"},
		{"kotlin closing five quotes", "kotlin", "val s = \"\"\"a\"\"\"\"\" // it's \"c2\" end\n", "1:it's \"c2\" end"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := texts(blocksOf(c.kind, []byte(c.src))); got != c.want {
				t.Fatalf("got %q, want %q", got, c.want)
			}
		})
	}
}

// A Python file that ends inside a triple-quoted string, or holds a string that
// does not close on its line, was not understood.
func TestR7APythonDesyncIsRefused(t *testing.T) {
	for _, c := range []struct{ name, src, want string }{
		{"open triple string", "x = '''a\n", "multi-line string"},
		{"open triple docstring", "def f():\n    \"\"\"a\n    b\n", "multi-line string"},
		{"open single string", "x = 'abc\n", "line 1 has a string"},
		{"open prefixed string", "y = 1\nx = rb'abc\n", "line 2 has a string"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := analyze(whole("a.py", c.src))
			if err == nil || !strings.Contains(err.Error(), "could not lex a.py") || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("analyze err = %v, want could not lex a.py … %s", err, c.want)
			}
		})
	}
	for _, c := range []string{
		"# it's\n",
		"x = \"it's\"\n",
		"s = r'a\\'b'\n",
		"print(f\"{x}\")\n",
		"\"\"\"doc\"\"\"\n",
		"x = 'abc\\\ny'\n",
		"x = '''a\nb'''\n",
		"x = rb'a' # it's\n",
	} {
		if _, err := analyze(whole("a.py", c)); err != nil {
			t.Errorf("%q: a file that lexes was refused: %v", c, err)
		}
	}
}
