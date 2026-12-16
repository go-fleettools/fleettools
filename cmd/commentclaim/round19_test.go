package main

import (
	"strings"
	"testing"
)

const r19claim = "this guard always refuses, no escape"

// TestR19FailClosed: a lexer that is not a complete tokenizer treats everything
// after the first # that follows a construct it does not model as a comment. Each
// refuse case below hid the comment from the round-18 lexer (reviewer probes).
func TestR19FailClosed(t *testing.T) {
	for _, c := range []struct{ name, file, src, want string }{
		// shell: the #-after-an-operator fallback, with an inner quote that makes the
		// span uncertain, so that the code branch cannot find the # on its own
		{"sh semi, inner quote", "a.sh", "echo \"$(printf \"a'b\")\";# " + r19claim + " 'x'\n", "refuse"},
		{"sh pipe, inner quote", "a.sh", "echo \"$(printf \"a'b\")\"|# " + r19claim + " 'x'\n", "refuse"},
		{"sh paren, inner quote", "a.sh", "(echo \"$(printf \"a'b\")\")# " + r19claim + " 'x'\n", "refuse"},
		{"sh amp, inner quote", "a.sh", "echo \"$(printf \"a'b\")\"&# " + r19claim + " 'x'\n", "refuse"},
		{"sh blank, inner quote", "a.sh", "echo \"$(printf \"a'b\")\" # " + r19claim + " 'x'\n", "refuse"},
		{"sh backquote nested", "a.sh", "echo \"`printf \\\"a'b\\\"`\" # " + r19claim + " 'x'\n", "refuse"},
		{"sh arithmetic", "a.sh", "echo \"$((1))\"'x'\"\" # " + r19claim + "\n", "refuse"},
		// TOML multi-line strings
		{"toml basic multi-line", "a.toml", "a = \"\"\"x\"y\"\"\" # " + r19claim + " \"z\"\n", "refuse"},
		{"toml literal multi-line", "a.toml", "a = '''it's''' # " + r19claim + ", don't\n", "refuse"},
		// Ruby interpolation, globals, block comments
		{"rb interp nested apostrophe", "a.rb", "puts \"#{h[\"it's\"]}\" # " + r19claim + ", don't\n", "refuse"},
		{"rb interp single-quoted dquote", "a.rb", "x = \"#{'\"'}\" # " + r19claim + " \"z\"\n", "refuse"},
		{"rb dollar-apostrophe", "a.rb", "puts $' # " + r19claim + " 'x'\n", "refuse"},
		{"rb dollar-dquote", "a.rb", "puts $\" # " + r19claim + " \"x\"\n", "refuse"},
		{"rb =begin block", "a.rb", "=begin\n" + r19claim + "\n=end\nx = 1\n", "refuse"},
		{"rb =begin with text", "a.rb", "=begin note\n" + r19claim + "\n=end\n", "refuse"},
		// HCL templates
		{"hcl interp #", "a.tf", "x = \"${upper(\"it's\")}\" # " + r19claim + ", don't\n", "refuse"},
		{"hcl interp //", "a.tf", "x = \"${upper(\"it's\")}\" // " + r19claim + ", don't\n", "refuse"},
		{"hcl interp /*", "a.tf", "x = \"${upper(\"it's\")}\" /* " + r19claim + ", don't */\n", "refuse"},
		{"hcl directive", "a.tf", "x = \"%{ if upper(\"it's\") }a%{ endif }\" # " + r19claim + ", don't\n", "refuse"},
		// YAML continuation lines that start with an indicator
		{"yaml dash", "a.yml", "k: a\n  - 'b # " + r19claim + " 'c\n", "refuse"},
		{"yaml bracket", "a.yml", "k: a\n  [ 'b # " + r19claim + " 'c\n", "refuse"},
		{"yaml anchor", "a.yml", "k: a\n  &x 'b # " + r19claim + " 'c\n", "refuse"},
		{"yaml tag", "a.yml", "k: a\n  !t 'b # " + r19claim + " 'c\n", "refuse"},
		{"yaml qmark", "a.yml", "k: a\n  ? 'b # " + r19claim + " 'c\n", "refuse"},
		{"yaml comma", "a.yml", "k: a\n  , 'b # " + r19claim + " 'c\n", "refuse"},
		// controls: what the lexer fully models stays clean
		{"rb plain string", "a.rb", "x = \"a # " + r19claim + "\"\n", "clean"},
		{"rb text after =end", "a.rb", "=begin\nok\n=end\nx = " + r19claim + "\n", "clean"},
		{"toml plain string", "a.toml", "a = \"x # " + r19claim + "\"\n", "clean"},
		{"hcl plain string", "a.tf", "x = \"a # " + r19claim + "\"\n", "clean"},
		{"sh plain string", "a.sh", "echo \"a # " + r19claim + "\"\n", "clean"},
		{"yaml key string", "a.yml", "k: \"a # " + r19claim + "\"\n", "clean"},
		{"yaml in-text dash", "a.yml", "k: a-b 'c # note 'd\n", "clean"},
		{"yaml sibling items", "a.yml", "k:\n  - a\n  - \"b # " + r19claim + "\"\n", "clean"},
		{"yaml item under a key", "a.yml", "k:\n  - \"b # " + r19claim + "\"\n", "clean"},
	} {
		if g := verdict(t, c.file, c.src); g != c.want {
			t.Errorf("%s: got %s, want %s", c.name, g, c.want)
		}
	}
}

// TestR19Helpers pins the small decisions of the fail-closed rules one by one.
func TestR19Helpers(t *testing.T) {
	for s, want := range map[string]bool{
		"": true, "  ": true, "-\t": true, "&a": true, "!t": true, "-\ta": false, "-[": false, "-&a": false, "?[": false, ":,": false, "-!t": false, "?a": false, ":x": false, "- &a": true, "- ": true, "-": true, "? ": true, ": ": true, ", ": true,
		"[": true, "{ [ ": true, "&a ": true, "!t ": true, "- &a !t [ ": true,
		"k: ": false, "-a ": false, "a ": false, "k:": false, "- k: ": false, "&a x ": false,
	} {
		if got := yamlIndicatorsOnly(s); got != want {
			t.Errorf("yamlIndicatorsOnly(%q) = %v, want %v", s, got, want)
		}
	}
	for _, c := range []struct {
		prev, l string
		want    bool
	}{
		{"k: a", "  - x", true}, {"k: a", "- x", false}, {"k:", "  - x", false},
		{"k: 'a'", "  - x", true}, {"k: a # c", "  - x", true}, {"", "  - x", false},
		{"# c", "  - x", false}, {"k: [", "  - x", false}, {"k: a |", "  - x", true},
		{"- a", "  - x", true}, {"k: a,", "  - x", true}, {"k: a?", "  - x", true},
		{"k: a-", "  - x", true}, {"k: >", "  - x", false}, {"k: a>", "  - x", true},
		{"k: a}", "  - x", true}, {"k: a]", "  - x", true}, {"k: {", "  - x", false},
		{"k: \"a\"", "  - x", true}, {" # c", "  - x", false}, {"  ", "  - x", false},
		{"k: a #", "  - x", true}, {"k: |-", "  - x", false}, {"-", "  - x", false},
		{"k: ?", "  - x", false}, {"k: -", "  - x", false}, {"k: [", "  - x", false},
	} {
		st := newYamlCont()
		yamlStep(st, c.prev)
		if got := yamlStep(st, c.l); got != c.want {
			t.Errorf("yamlStep(%q then %q) = %v, want %v", c.prev, c.l, got, c.want)
		}
	}
	hcl := hashOpts{slashes: true, anyHash: true}
	sh := hashOpts{shellOps: true}
	for _, c := range []struct {
		o    hashOpts
		s    string
		want int
	}{
		{sh, "a # b", 2}, {sh, "a // b", -1}, {sh, "ab", -1},
		{hcl, "a # b", 2}, {hcl, "a // b", 2}, {hcl, "a /* b", 2}, {hcl, "a // b # c", 2}, {hcl, "a # b // c", 2},
		{hcl, "a / b", -1},
	} {
		if got := commentStart(c.o, c.s); got != c.want {
			t.Errorf("commentStart(%+v, %q) = %d, want %d", c.o, c.s, got, c.want)
		}
	}
	for s, want := range map[string]bool{
		"=begin": true, "=begin x": true, "=begin\tx": true, "=beginx": false, " =begin": false, "=end": false,
	} {
		if rbBegin(s) != want {
			t.Errorf("rbBegin(%q) = %v, want %v", s, !want, want)
		}
	}
	for s, want := range map[string]bool{"=end": true, "=end x": true, "=endx": false, " =end": false, "=begin": false} {
		if rbEnd(s) != want {
			t.Errorf("rbEnd(%q) = %v, want %v", s, !want, want)
		}
	}
	// a block comment that never ends reads the rest of the file as comment text
	if g := verdict(t, "a.rb", "=begin\n"+strings.Repeat("x\n", 3)+r19claim+"\n"); g != "refuse" {
		t.Errorf("unterminated =begin: %s", g)
	}
}
