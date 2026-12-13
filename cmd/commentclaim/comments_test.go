package main

import (
	"fmt"
	"strings"
	"testing"
)

// texts renders blocks as "line:text|line:text;..." for comparison.
func texts(bs []block) string {
	var out []string
	for _, b := range bs {
		var s []string
		for _, g := range b.segs {
			s = append(s, fmt.Sprintf("%d:%s", g.line, g.text))
		}
		out = append(out, strings.Join(s, "|"))
	}
	return strings.Join(out, ";")
}

func TestKindOf(t *testing.T) {
	cases := map[string]string{
		"a/b.go": "c", "x.TS": "js", "a.jsx": "js", "a.cjs": "js", "a.rs": "rust", "a.swift": "swift", "a.kt": "kotlin", "A.java": "java", "ci.yml": "hash", "Makefile": "hash", "d/Dockerfile": "hash",
		"x.sh": "hash", "index.html": "html", "t.gohtml": "html", "README.md": "md", "x.txt": "", "noext": "",
	}
	for in, want := range cases {
		if got := kindOf(in); got != want {
			t.Errorf("kindOf(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestBlocks(t *testing.T) {
	cases := []struct{ name, kind, src, want string }{
		{"line comments group", "c", "// a\n// b\n\n// c\n", "1:a|2:b;4:c"},
		{"trailing comment", "c", "x := 1 // why\n", "1:why"},
		{"slashes in a string", "c", `s := "a // b" // c` + "\n", "1:c"},
		{"escaped quote", "c", `s := "a\" // b" // c` + "\n", "1:c"},
		{"rune literals", "c", `r := '"'; q := '\''; // d` + "\n", "1:d"},
		{"a lone quote is not a rune", "c", "x := 'a // b\n", "1:b"},
		{"raw string spanning lines", "c", "s := `a\n// b\n` // c\n", "3:c"},
		{"raw string on one line", "c", "s := `a // b` // c\n", "1:c"},
		{"block comment", "c", "/* a\n * b\n */\nx\n", "1:a|2:b|3:"},
		{"block comment with a blank line", "c", "/* a\n\n b */\n", "1:a|2:|3:b"},
		{"block closes mid-line", "c", "x /* a */ y // b\n", "1:a b"},
		{"unclosed block", "c", "/* a\nb\n", "1:a|2:b|3:"},
		{"hash line", "hash", "# a\n  # b\nx: 1 # c\n", "1:a|2:b|3:c"},
		{"hash in quotes and expansions", "hash", "echo \"# a\" '# b' $# ${#x} a#b\n", ""},
		{"hash after a quote", "hash", "echo 'x' # c\n", "1:c"},
		{"html comment", "html", "<!-- a -->\n<p>x</p><!-- b -->\n", "1:a|2:b"},
		{"html multi-line", "html", "<!--\n a\n-->\n", "1:|2:a|3:"},
		{"hugo comment", "html", "{{/* a */}}\n{{- /* b */ -}}\n", "1:a|2:b"},
		{"two on one line", "html", "<!-- a --><!-- b -->\n", "1:a b"},
		{"none", "html", "<p>x</p>\n", ""},
		{"an unterminated quote hides nothing", "c", "s := \"abc // d\n", "1:d"},
		{"markdown lines", "md", "a\n\n b \n", "1:a;3:b"},
		{"unknown kind", "", "// a\n", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := texts(blocksOf(c.kind, []byte(c.src))); got != c.want {
				t.Fatalf("got %q, want %q", got, c.want)
			}
		})
	}
}
