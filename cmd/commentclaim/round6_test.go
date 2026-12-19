package main

import (
	"strings"
	"testing"
)

// Round 6 of #584: each case reads a different comment (or none) when its fix
// is taken out.
func TestR6LexerReadsTheGrammarOfEachLanguage(t *testing.T) {
	for _, c := range []struct{ name, kind, src, want string }{
		// Kotlin: a """ string has no escapes (MultiLineStrText).
		{"kotlin raw string ends on a backslash", "kotlin", "val s = \"\"\"a\\\"\"\" // c1\n", "1:c1"},
		{"swift triple string keeps its escapes", "swift", "let s = \"\"\"a\\\"\"\"b\"\"\" // c1\n", "1:c1"},
		{"java text block keeps its escapes", "java", "String s = \"\"\"a\\\"\"\"b\"\"\"; // c1\n", "1:c1"},
		// Swift extended delimiters.
		{"swift bare triple quote inside #\"\"\"", "swift", "let s = #\"\"\"\nx \"\"\" // inner\n\"\"\"# // c2\n", "3:c2"},
		{"swift ## string", "swift", "let s = ##\"a\"# x\"## // c3\n", "1:c3"},
		{"swift # string ends on a backslash", "swift", "let s = #\"a\\\"# // c4\n", "1:c4"},
		{"swift \\# escapes in a # string", "swift", "let s = #\"a\\#\"# // c6 \"#\n", ""},
		{"swift unclosed # string", "swift", "let s = #\"a // c7\n", "1:c7"},
		{"swift # followed by a word", "swift", "#if DEBUG // c8\n", "1:c8"},
		{"swift regex literal spans lines", "swift", "let r = #/a\n// not\n/# // c9\n", "3:c9"},
		{"swift ## regex needs its ##", "swift", "let r = ##/a/#\n// still\n/## // c10\n", "3:c10"},
		{"swift triple string still closes plainly", "swift", "let s = \"\"\"\nx\n\"\"\" // c11\n", "3:c11"},
		// JavaScript.
		{"js division after postfix ++", "js", "a = i++ / 2 // it's c1\n", "1:it's c1"},
		{"js division after a word at column 0", "js", "a / 2 // it's c1\n", "1:it's c1"},
		{"js regex at column 0", "js", "/it's/.test(s) // c1\n", "1:c1"},
		{"js regex after a space at column 0", "js", " /it's/.test(s) // c1\n", "1:c1"},
		{"js division after postfix --", "js", "a = i-- / 2 // it's c1\n", "1:it's c1"},
		{"js regex after a prefix operator", "js", "a = + /x\\/y/.test(s) // c2\n", "1:c2"},
		{"js backtick in a string in a template", "js", "x = `a${ \"`\" }b` // c3\n", "1:c3"},
		{"js nested template", "js", "x = `a${ `b${1}c` }d` // c4\n", "1:c4"},
		{"js braces in a template expression", "js", "x = `${ {a:1}.a }` // c5\n", "1:c5"},
		{"js escaped backtick in template text", "js", "x = `a\\`b` // c6\n", "1:c6"},
		{"js comment inside a template expression", "js", "x = `a${ 1 /* it's */ }` // c7\n", "1:it's c7"},
		{"js template text may hold slashes", "js", "x = `// no ${1} // no` // c8\n", "1:c8"},
		{"js template closes after the expression", "js", "x = `${1}` + `` // c9\n", "1:c9"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := texts(blocksOf(c.kind, []byte(c.src))); got != c.want {
				t.Fatalf("got %q, want %q", got, c.want)
			}
		})
	}
}

func TestR6TemplateLinesAreStringLines(t *testing.T) {
	got := stringLines("js", []byte("x = `a${1}\nb${\n2}\nc` // d\ny = 1\n"))
	for line, want := range map[int]bool{1: false, 2: true, 3: false, 4: true, 5: false} {
		if got.has(line) != want {
			t.Errorf("line %d: in a string = %v, want %v (%v)", line, got.has(line), want, got)
		}
	}
}

// A file that ends inside a comment, a string or a template was not understood:
// that is a refusal, never a pass.
func TestR6AnUnterminatedFileIsRefused(t *testing.T) {
	for _, c := range []struct{ name, file, src, want string }{
		{"open block comment", "a.kt", "/* always\n", "a block comment"},
		{"open nested comment", "a.rs", "/* a /* b */\n", "a block comment"},
		{"open Go raw string", "a.go", "s := `a\n", "a multi-line string"},
		{"open swift triple string", "a.swift", "let s = \"\"\"\nx\n", "a multi-line string"},
		{"open swift regex", "a.swift", "let r = #/a\n", "a multi-line string"},
		{"open js template", "a.js", "x = `abc\n", "a template literal"},
		{"open js template expression", "a.js", "x = `${\n", "a template literal"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := analyze(whole(c.file, c.src))
			if err == nil || !strings.Contains(err.Error(), "could not lex "+c.file) || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("analyze err = %v, want could not lex %s … %s", err, c.file, c.want)
			}
		})
	}
	for _, c := range []struct{ file, src string }{
		{"a.kt", "/* a */ // b\n"},
		{"a.go", "s := `a\nb`\n"},
		{"a.js", "x = `${1}`\n"},
		{"a.py", "x = '''a\nb'''\n"},
		{"a.sh", "echo `\n"},
		{"a.sh", "# see /* here\n"},
		{"a.py", "# see /* here\n"},
		{"a.md", "a /* b\n"},
		{"a.swift", "let s = #\"\"\"\nx\n\"\"\"#\n"},
	} {
		if _, err := analyze(whole(c.file, c.src)); err != nil {
			t.Errorf("%s: a file that lexes was refused: %v", c.file, err)
		}
	}
}
