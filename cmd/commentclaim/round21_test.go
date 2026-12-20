package main

import "testing"

// TestR21FailClosed: round-20 review. A word that merely starts with | or > is
// plain text, not a block scalar header; a lone indicator word inside a plain
// scalar is text; a plain scalar is judged from the line that opened it.
func TestR21FailClosed(t *testing.T) {
	item := "  - 'b # " + r19claim + " 'c\n"
	for _, c := range []struct{ name, file, src, want string }{
		{"word >y", "a.yml", "k: x >y\n" + item, "refuse"},
		{"word |y", "a.yml", "k: x |y\n" + item, "refuse"},
		{"seq word >y", "a.yml", "- x >y\n" + item, "refuse"},
		{"word >2", "a.yml", "k: a >2\n" + item, "refuse"},
		{"word >y then ?", "a.yml", "k: x >y\n  ? 'b # " + r19claim + " 'c\n", "refuse"},
		{"inner |", "a.yml", "k: a |\n" + item, "refuse"},
		{"inner >", "a.yml", "k: a >\n" + item, "refuse"},
		{"inner -", "a.yml", "k: a -\n" + item, "refuse"},
		{"inner ?", "a.yml", "k: a ?\n" + item, "refuse"},
		{"inner [", "a.yml", "k: a [\n" + item, "refuse"},
		{"inner {", "a.yml", "k: a {\n" + item, "refuse"},
		{"inner >-", "a.yml", "k: a >-\n" + item, "refuse"},
		{"opening line same indent", "a.yml", "k: a\n  b\n" + item, "refuse"},
		{"opening line deeper", "a.yml", "k: a\n    b\n" + item, "refuse"},
		{"opening line anchor", "a.yml", "k: a\n  b\n  &x 'c # " + r19claim + " 'd\n", "refuse"},
		{"opening line top level", "a.yml", "a\n- 'b # " + r19claim + " 'c\n", "refuse"},
		// round-21 review: a bare scalar continues below the enclosing node's indent
		{"bare scalar under key", "a.yml", "k:\n  foo\n - 'x # " + r19claim + "'\n", "refuse"},
		{"bare scalar under dash key", "a.yml", "- k:\n    foo\n   - 'x # " + r19claim + "'\n", "refuse"},
		{"bare scalar indented top level", "a.yml", "  a\n- a\n- 'x # " + r19claim + "'\n", "refuse"},
		{"bare scalar then anchor", "a.yml", "k:\n    foo\n   &y 'x # " + r19claim + "'\n", "refuse"},
		{"wide dash then block then bare scalar", "a.yml", "-   run: |\n      x\n    s: foo\n     'y # " + r19claim + "'\n", "refuse"},
		{"glued hash after header", "a.yml", "k: |#" + r19claim + "\n", "refuse"},
		{"glued hash after header digit", "a.yml", "k: |1#" + r19claim + "\n", "refuse"},
		{"glued hash after quote", "a.yml", "k: ''#" + r19claim + "\n", "refuse"},
		{"glued hash after bare CR", "a.yml", "a\r#" + r19claim + "\n", "refuse"},
		{"quote on continuation line", "a.yml", "0\n* ' #" + r19claim + "'\n", "refuse"},
		// real headers open no plain scalar: the next lines are block text or items
		{"header >2- then items", "a.yml", "k: >2-\n  a\nj:\n  - a\n  - \"b # " + r19claim + "\"\n", "clean"},
		{"sibling items", "a.yml", "k:\n  - a\n  - \"b # " + r19claim + "\"\n", "clean"},
	} {
		if g := verdict(t, c.file, c.src); g != c.want {
			t.Errorf("%s: got %s, want %s", c.name, g, c.want)
		}
	}
}

// TestR21BlockHeader pins the YAML 1.2.2 8.1.1 header grammar.
func TestR21BlockHeader(t *testing.T) {
	for s, want := range map[string]bool{
		"|": true, ">": true, "|-": true, ">+": true, "|2": true, ">2-": true, ">-2": true, "|+9": true,
		"": false, ">y": false, "|y": false, ">0": false, ">22": false, ">--": false, "x": false, "->": false, ">2x": false,
	} {
		if got := blockHeader(s); got != want {
			t.Errorf("blockHeader(%q) = %v, want %v", s, got, want)
		}
	}
	for s, want := range map[string]bool{
		"k:": false, "k: |": false, "k: a |": true, "- |": false, "- a -": true, "k: >2-": false, "k: x >y": true,
	} {
		if got := yamlOpensPlain(s); got != want {
			t.Errorf("yamlOpensPlain(%q) = %v, want %v", s, got, want)
		}
	}
}
