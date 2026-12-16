package main

import (
	"strings"
	"testing"
)

// Round 13: the probes of the round-12 review (a quote that opens inside a
// YAML plain or block scalar, a property named if, a shell ' after a word).
// Every "refuse" is a comment the lexer must not let a quote hide.
func TestR13ReviewProbes(t *testing.T) {
	const claim = "this guard always refuses, no escape"
	for _, c := range []struct{ name, file, src, want string }{
		{"yaml plain echo colon", "a.yml", "run: echo \"Usage:\" # " + claim + " \"x\"\n", "refuse"},
		{"yaml block scalar shell comma", "a.yml", "run: |\n  echo \"a, b,\" # " + claim + " \"x\"\n", "refuse"},
		{"yaml block scalar dash", "a.yml", "run: |\n  ls \"--\" # " + claim + " \"x\"\n", "refuse"},
		{"yaml block scalar bracket", "a.yml", "run: |\n  echo \"[\" # " + claim + " \"x\"\n", "refuse"},
		{"yaml folded block scalar", "a.yml", "run: >-\n  echo \"x:\" # " + claim + " \"x\"\n", "refuse"},
		{"yaml list block scalar", "a.yml", "- |\n  echo \"x:\" # " + claim + " \"x\"\n", "refuse"},
		{"yaml block scalar after a blank line", "a.yml", "run: |\n\n  echo \"x:\" # " + claim + " \"x\"\n", "refuse"},
		{"yaml plain colon no space", "a.yml", "k: url:\"b # " + claim + " \"c\"\n", "refuse"},
		{"yaml plain comma", "a.yml", "k: a, \"b # " + claim + " \"c\"\n", "refuse"},
		{"yaml plain after flow", "a.yml", "k: [a, b\"c # " + claim + " \"d\"]\n", "refuse"},
		{"yaml block shell apostrophe comment", "a.yml", "run: |\n  echo \"x:\" # " + claim + ", it doesn't fail open\n", "refuse"},
		{"yaml list item quoted", "a.yml", "- \"a # b\" # " + claim + "\n", "refuse"},
		{"yaml key quoted", "a.yml", "\"k\": v # " + claim + "\n", "refuse"},
		{"yaml flow seq", "a.yml", "k: [\"a\", \"b\"] # " + claim + " \"c\"\n", "refuse"},
		{"yaml single doubled", "a.yml", "k: 'it''s' # " + claim + " 'x'\n", "refuse"},
		{"yaml dq escape", "a.yml", "k: \"a\\\" b\" # " + claim + " \"x\"\n", "refuse"},
		{"yaml quoted scalar after a block scalar ends", "a.yml", "a: |\n  x\nb: \"y # z\" # " + claim + "\n", "refuse"},
		{"yaml tag quoted", "a.yml", "k: !!str \"a # " + claim + "\"\n", "clean"},
		{"yaml anchor quoted", "a.yml", "k: &x \"a # " + claim + "\"\n", "clean"},
		{"yaml quoted scalar hides a hash", "a.yml", "k: \"a # " + claim + "\"\n", "clean"},
		{"yaml block scalar header comment", "a.yml", "k: | # " + claim + "\n  x\n", "refuse"},
		{"sh cut -d space then apostrophe", "a.sh", "cut -d' ' -f1 # " + claim + ", it doesn't fail open\n", "refuse"},
		{"sh -F comma", "a.sh", "awk -F', ' '{print}' # " + claim + "\n", "refuse"},
		{"sh concat single", "a.sh", "echo a'x ' # " + claim + " 'y'\n", "refuse"},
		{"bash cut", "a.bash", "x=$(cut -d' ' -f2) # " + claim + " 'q'\n", "refuse"},
		{"sh single quote hides a hash", "a.sh", "echo 'a # " + claim + "'\n", "clean"},
		{"toml", "a.toml", "k = \"a:\" # " + claim + " \"x\"\n", "refuse"},
		{"ts property named if then division", "a.ts", "const r = o.if(a) / 2; // " + claim + " 'x'\n", "refuse"},
		{"ts property named while then division", "a.ts", "const r = o.while(a) / 2; // " + claim + " 'x'\n", "refuse"},
		{"ts optional-chain property named for", "a.ts", "const r = o?.for(a) / 2; // " + claim + " 'x'\n", "refuse"},
		{"ts if then call then division", "a.ts", "if (a) b = c(d) / 2; // " + claim + " 'x'\n", "refuse"},
		{"ts unbalanced close", "a.ts", ")) a = b / 2; // " + claim + " 'x'\n", "refuse"},
		{"ts while header multi line", "a.ts", "while (a &&\n  b) /x'/.test(s); // " + claim + "\n", "refuse"},
		{"ts paren in string", "a.ts", "if (\")\") a = b / 2; // " + claim + " 'x'\n", "refuse"},
		{"ts for of in nested call", "a.ts", "for (const x of f(of / 2)) {} // " + claim + " 'x'\n", "refuse"},
		{"js regex in if then code", "a.js", "if (x) /a'/.test(s) // " + claim + "\n", "refuse"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := verdict(t, c.file, c.src); got != c.want {
				t.Errorf("got %s, want %s", got, c.want)
			}
		})
	}
}

func TestR13ParenDepth(t *testing.T) {
	// The bound is on the lexer's work (clexSteps, parenScans), not on the wall clock.
	work := func(n int) (steps, paren, size int) {
		src := strings.Repeat("if (", n) + "\n" + "a = b / 2; // this guard always refuses, no escape 'x'\n"
		clexSteps, parenScans = 0, 0
		verdict(t, "a.ts", src)
		return clexSteps, parenScans, len(src)
	}
	s1, p1, n1 := work(1 << 14)
	s2, p2, n2 := work(1 << 15)
	if s1 > 2*n1 || s2 > 2*n2 || p1 > 4*n1 || p2 > 4*n2 {
		t.Errorf("deep parens: %d steps and %d scans over %d bytes, %d and %d over %d", s1, p1, n1, s2, p2, n2)
	}
	if s2 > 2*s1+64 || p2 > 2*p1+64 {
		t.Errorf("deep parens: doubling the input took the work from %d/%d to %d/%d", s1, p1, s2, p2)
	}
}

// feed passes every character of l to a yamlState, as lexHashLike does, and
// reports whether one of them started a block scalar header.
func feed(s *yamlState, l string) (header bool) {
	for i := range l {
		if s.step(l, i) {
			header = true
		}
	}
	return header
}

func TestR13YAMLStateCountsFlowBrackets(t *testing.T) {
	// A ] with no [ open does not count below zero: the [ after it is the
	// first one, and a comma inside it ends a plain scalar.
	var s yamlState
	feed(&s, "] ")
	if s.flow != 0 {
		t.Fatalf("flow after a stray ]: %d, want 0", s.flow)
	}
	feed(&s, "[")
	if s.flow != 1 {
		t.Errorf("flow after [: %d, want 1", s.flow)
	}
	// A | inside a flow collection is no block scalar header.
	var f yamlState
	if feed(&f, "[a, |") {
		t.Error("a | inside [ ] was read as a block scalar header")
	}
	var b yamlState
	if !feed(&b, "k: |") {
		t.Error("k: | was not read as a block scalar header")
	}
}

func TestR13AMarkOpensANodeOnlyWhereTheGrammarSaysSo(t *testing.T) {
	for _, c := range []struct {
		src   string
		opens bool
	}{
		{", ", false},     // block context: a comma starts a plain scalar
		{"[a, ", true},    // flow context: a comma separates two nodes
		{"[, ", true},     // the same, with nothing before it
		{"k: ", true},     // the value of a key
		{"a, b ", false},  // inside a plain scalar
		{"[a] ", true},    // a ] ends the plain scalar a and the collection
		{"[a] , ", false}, // so this comma is back in block context
	} {
		var s yamlState
		feed(&s, c.src)
		if got := s.opens(); got != c.opens {
			t.Errorf("after %q a quote opens = %v, want %v", c.src, got, c.opens)
		}
	}
}
