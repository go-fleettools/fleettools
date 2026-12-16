package main

import "testing"

// Review round 18. The # after a span the lexer cannot be sure is a string is a
// comment whatever precedes it (POSIX 2.3: also after ; | & ( )), the shell
// forms that nest quotes (POSIX 2.2.3 command substitution and parameter
// expansion, 2.2.4 dollar-single-quote) are uncertain, and so is any Ruby line
// that may hold a regexp, a %-literal or a ?x literal (Ruby syntax, literals).
func TestR18FailClosed(t *testing.T) {
	const claim = "this guard always refuses, no escape"
	for _, c := range []struct{ name, file, src, want string }{
		{"sh hash after a semicolon after a substitution", "a.sh",
			"echo \"$(printf a)\";# " + claim + "\n", "refuse"},
		{"sh hash after a pipe after a substitution", "a.sh",
			"echo \"$(printf a)\"|# " + claim + "\n", "refuse"},
		{"sh hash after a paren after a substitution", "a.sh",
			"(echo \"$(printf a)\")# " + claim + "\n", "refuse"},
		{"sh dollar-single-quote with an escaped quote", "a.sh",
			"echo $'a\\'b' # " + claim + " 'x'\n", "refuse"},
		{"sh nested quotes in a parameter expansion", "a.sh",
			"echo \"${x#*\"'\"}\" # " + claim + " 'x'\n", "refuse"},
		{"sh backquote span, claim after", "a.sh",
			"echo `printf a` # " + claim + "\n", "refuse"},
		{"control: sh single quote holding a substitution", "a.sh",
			"echo '$(x) # " + claim + "'\n", "clean"},
		{"control: sh plain double quote holding a hash", "a.sh",
			"echo \"a # " + claim + "\"\n", "clean"},
		{"ruby regexp holding a single quote", "a.rb",
			"x = /a'b/ # " + claim + " 'y'\n", "refuse"},
		{"ruby regexp holding a double quote", "a.rb",
			"x = /a\"b/ # " + claim + " \"y\"\n", "refuse"},
		{"ruby percent-q literal", "a.rb",
			"x = %q(it's) # " + claim + " 'y'\n", "refuse"},
		{"ruby percent-w literal", "a.rb",
			"x = %w[don't] # " + claim + " 'y'\n", "refuse"},
		{"ruby question-mark literal on a line with a quote", "a.rb",
			"c = ?' # " + claim + " 'x'\n", "refuse"},
		{"control: ruby string holding a hash, no literal", "a.rb",
			"x = \"a # " + claim + "\"\n", "clean"},
		// A language the rule does not cover keeps its quotes.
		{"control: hcl string holding a slash and a hash", "a.tf",
			"x = \"a/b # " + claim + "\"\n", "clean"},
		{"control: python string holding a slash and a hash", "a.py",
			"x = \"a/b # " + claim + "\"\n", "clean"},
	} {
		if g := verdict(t, c.file, c.src); g != c.want {
			t.Errorf("%s: got %s, want %s", c.name, g, c.want)
		}
	}
}

// A hash that two scans reach is one segment: the text of the first runs to the
// end of the line and holds the rest.
func TestR18OneSegmentPerLine(t *testing.T) {
	for _, c := range []struct{ name, kind, src string }{
		{"code hash after an uncertain span", "hash", "echo \"$(printf a)\" # note\n"},
		{"hash line inside a string that closes", "hash", "echo 'a\nb # c' \"$(x)\" # d\n"},
	} {
		per := map[int]int{}
		for _, b := range blocksOf(c.kind, []byte(c.src)) {
			for _, s := range b.segs {
				per[s.line]++
			}
		}
		for ln, n := range per {
			if n != 1 {
				t.Errorf("%s: line %d has %d segments, want 1", c.name, ln, n)
			}
		}
		if len(per) == 0 {
			t.Errorf("%s: no segment at all", c.name)
		}
	}
}

// TestR18HashAddedOnce counts the segments the lexer itself adds, before any
// reader merges them: a # that the code branch and the uncertain-span fallback
// both reach is added once (exact counts, not bounds).
func TestR18HashAddedOnce(t *testing.T) {
	for _, c := range []struct {
		name, src string
		want      int
	}{
		{"code hash after an uncertain span", "echo \"$(printf a)\" # note\n", 1},
		{"two lines, one hash each", "echo \"$(a)\" # n\necho \"$(b)\" # m\n", 2},
		{"no hash", "echo \"$(a)\"\n", 0},
	} {
		sl := &segList{}
		lexHashLike(linesOf([]byte(c.src)), hashOpts{shellOps: true}, sl)
		if sl.n != c.want {
			t.Errorf("%s: %d segments, want %d", c.name, sl.n, c.want)
		}
	}
}
