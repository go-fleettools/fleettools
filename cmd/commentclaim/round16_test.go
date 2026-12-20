package main

import (
	"strings"
	"testing"
)

// A single quote has no escape (POSIX 2.2.2): the closing line `b\'` ends the
// string, so line 3 is code again and its quoted # is no comment. A double
// quote has the backslash (2.2.3): `b\"` does not end it, so line 3 is still
// inside the string and is read for a #.
func TestR16CloseRules(t *testing.T) {
	for _, c := range []struct{ name, src, want string }{
		{"single quote closes at a backslash", "echo 'a\nb\\'\necho '# c'\n", ""},
		{"double quote honours the backslash", "echo \"a\nb\\\"\necho \"# c\"\n", "3:c\""},
	} {
		var out []string
		for _, b := range blocksOf("hash", []byte(c.src)) {
			for _, s := range b.segs {
				out = append(out, itoa(s.line)+":"+s.text)
			}
		}
		if g := strings.Join(out, "|"); g != c.want {
			t.Errorf("%s: segments %q, want %q", c.name, g, c.want)
		}
	}
}

// Review round 16. The lexer fails CLOSED: text it cannot classify is scanned
// for claims, nothing is skipped or withdrawn on a guess about a quote (POSIX
// Shell Command Language 2.2.2-2.2.3 and 2.3, YAML 1.2.2 7.3.2-7.3.3, GNU make
// 3.1 "What Makefiles Contain"). Each probe is beside a control.
func TestR16FailClosed(t *testing.T) {
	const claim = "this guard always refuses, no escape"
	for _, c := range []struct{ name, file, src, want string }{
		{"control: sh comment after a closed string", "a.sh", "echo 'a' # " + claim + "\necho 'b'\n", "refuse"},
		{"control: clean sh", "a.sh", "echo 'a'\necho 'b'\n", "clean"},
		{"sh here-document apostrophe, claim after, later quote", "a.sh",
			"cat <<EOF\nsee 'tis here\nEOF\n# " + claim + "\necho 'x'\n", "refuse"},
		{"sh dollar-quote with escaped quote, claim on the line, later quote", "a.sh",
			"echo $'a\\' (b)' # " + claim + "\necho 'x'\n", "refuse"},
		{"sh double-quoted string over lines with an apostrophe", "a.sh",
			"echo \"a\n 'tis\" # " + claim + "\necho 'x'\n", "refuse"},
		{"ruby regex holding a quote, claim, later quote", "a.rb",
			"x = /a 'b/ # " + claim + "\ny = 'z'\n", "refuse"},
		{"toml triple string with an apostrophe, claim, later literal", "a.toml",
			"k = \"\"\"\n 'a\n\"\"\" # " + claim + "\nj = 'x'\n", "refuse"},
		{"yaml plain continuation starting with a quote, own comment, later quoted", "a.yaml",
			"k: a\n  'b # " + claim + "\nj: 'x'\n", "refuse"},
		// MEDIUM: a # at a token start.
		{"sh hash after a semicolon", "a.sh", "a;# " + claim + "\n", "refuse"},
		{"sh hash after an open paren", "a.sh", "(# " + claim + "\n)\n", "refuse"},
		{"toml hash with no space", "a.toml", "k = 1# " + claim + "\n", "refuse"},
		{"ruby hash with no space", "a.rb", "x = 1# " + claim + "\n", "refuse"},
		{"control: sh a#b is no comment", "a.sh", "echo a#" + claim + "\n", "clean"},
		// MEDIUM: make continues a comment on a trailing backslash.
		{"make comment continued by a backslash", "Makefile", "# first \\\n" + claim + "\nall:\n", "refuse"},
		{"control: make backslash escaped by another", "Makefile", "# first \\\\\n" + claim + "\nall:\n", "clean"},
		// MEDIUM: the closing line of a double-quoted string over lines.
		{"sh closing line of a double-quoted string has a quote in the claim", "a.sh",
			"echo \"a\nb\" # " + claim + " \"x\"\n", "refuse"},
	} {
		if g := verdict(t, c.file, c.src); g != c.want {
			t.Errorf("%s: got %s, want %s", c.name, g, c.want)
		}
	}
}
