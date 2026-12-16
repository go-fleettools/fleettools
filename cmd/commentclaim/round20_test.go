package main

import "testing"

// TestR20FailClosed: round-19 review. A quote that starts a YAML line stays
// refused whatever the line above it; the Ruby backquote is a trigger; the shell
// trigger is $( ${ and the backquote, not any dollar sign.
func TestR20FailClosed(t *testing.T) {
	for _, c := range []struct{ name, file, src, want string }{
		{"yaml same indent", "a.yml", "k: a\n  b\n  'c # " + r19claim + " 'd\n", "refuse"},
		{"yaml after ]", "a.yml", "k: a]\n  'b # " + r19claim + " 'd\n", "refuse"},
		{"yaml after ?", "a.yml", "k: a?\n  'b # " + r19claim + " 'd\n", "refuse"},
		{"yaml after >", "a.yml", "k: a>\n  'b # " + r19claim + " 'd\n", "refuse"},
		{"yaml after quote", "a.yml", "k: 'a'\n  'b # " + r19claim + " 'd\n", "refuse"},
		{"yaml seq", "a.yml", "- a\n  b\n  'c # " + r19claim + " 'd\n", "refuse"},
		{"yaml top level", "a.yml", "a\n'b # " + r19claim + " 'd\n", "refuse"},
		{"yaml dash after a?", "a.yml", "k: a?\n  - 'b # " + r19claim + " 'c\n", "refuse"},
		{"rb backquote", "a.rb", "x = `echo it's` # " + r19claim + " 'z'\n", "refuse"},
		{"rb backquote 2", "a.rb", "x = `a 'b` + 'c' # " + r19claim + " 'd'\n", "refuse"},
		// a plain dollar expansion cannot nest quotes: the comment is seen as text
		{"sh plain dollar", "a.sh", "echo \"## failed for $1 package ##\"\n", "clean"},
		{"sh plain dollar then claim", "a.sh", "echo \"a $1 b\" # " + r19claim + "\n", "refuse"},
	} {
		if g := verdict(t, c.file, c.src); g != c.want {
			t.Errorf("%s: got %s, want %s", c.name, g, c.want)
		}
	}
}

// TestR20ShellDollarTrigger pins the narrowing of the shell trigger at the unit.
func TestR20ShellDollarTrigger(t *testing.T) {
	sh := hashOpts{shellOps: true}
	for s, want := range map[string]bool{
		`"a $1 b"`: false, `"a $x b"`: false, `"a $(b) c"`: true, `"a ${b} c"`: true, "\"a `b` c\"": true,
	} {
		if got := uncertainSpan(sh, s, 0, len(s), false); got != want {
			t.Errorf("uncertainSpan(%q) = %v, want %v", s, got, want)
		}
	}
}
