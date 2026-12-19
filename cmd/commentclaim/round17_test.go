package main

import "testing"

// Review round 17. A quote the lexer cannot be sure opens a string must not hide
// the comment after it: POSIX 2.2.3 (a command substitution inside double quotes
// is parsed on its own, so its inner quotes are not the close), YAML 1.2.2 7.3.3
// (s-ns-plain-next-line starts with a plain character, a quote among them), Ruby
// syntax/literals (a regexp /.../ and a character literal ?x are no strings).
// Each probe is beside a control.
func TestR17FailClosed(t *testing.T) {
	const claim = "this guard always refuses, no escape"
	for _, c := range []struct{ name, file, src, want string }{
		{"sh quote nested in a command substitution", "a.sh",
			"echo \"$(printf \"a'b\")\" # " + claim + " 'x'\n", "refuse"},
		{"sh backquote with nested quote", "a.sh",
			"echo \"`printf \"a'b\"`\" # " + claim + " 'x'\n", "refuse"},
		{"control: sh substitution, plain comment", "a.sh",
			"echo \"$(printf a)\" # note\n", "clean"},
		{"yaml plain continuation with a single quote", "a.yaml",
			"k: a\n  'b # " + claim + " 'c\n", "refuse"},
		{"yaml plain continuation with a double quote", "a.yaml",
			"k: a\n  \"b # " + claim + " \"c\n", "refuse"},
		{"control: yaml quoted scalar, plain comment", "a.yaml",
			"k: 'a' # note\n", "clean"},
		{"ruby regexp holding a quote", "a.rb",
			"s.gsub(/'/, \"\") # " + claim + ", don't\n", "refuse"},
		{"ruby character literal ?'", "a.rb",
			"c = ?' # " + claim + " 'x'\n", "refuse"},
		{"control: ruby string, plain comment", "a.rb", "x = 'a' # note\n", "clean"},
		// Each character of the token-start set ";|&()" is pinned.
		{"sh hash after a semicolon", "a.sh", "echo a;# " + claim + "\n", "refuse"},
		{"sh hash after a pipe", "a.sh", "echo a |# " + claim + "\n", "refuse"},
		{"sh hash after an ampersand", "a.sh", "echo a &# " + claim + "\n", "refuse"},
		{"sh hash after a close paren", "a.sh", "(echo a)# " + claim + "\n", "refuse"},
		{"sh hash after an open paren", "a.sh", "(# " + claim + "\n)\n", "refuse"},
		// A make comment is continued over several lines.
		{"make comment continued over three lines", "Makefile",
			"# a \\\nb \\\n" + claim + "\nall:\n", "refuse"},
		{"control: make continuation ends on line two", "Makefile",
			"# a \\\nb\n" + claim + "\nall:\n", "clean"},
	} {
		if g := verdict(t, c.file, c.src); g != c.want {
			t.Errorf("%s: got %s, want %s", c.name, g, c.want)
		}
	}
}
