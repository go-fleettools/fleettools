package main

import "testing"

// Round 23: a flow collection that spans lines. Indentation means nothing inside
// [ ] or { } (YAML 1.2.2 7.3.3), so a shallower line holding a quoted span is a
// continuation of the scalar before it, and its " #" starts a comment.
func TestR23FlowFailClosed(t *testing.T) {
	q := "'x # " + r19claim + "'\n"
	for _, c := range []struct{ name, src string }{
		{"brace anchor", "k: {\n   c: d,\n     e\n  &y " + q + "}\n"},
		{"brace key", "k: {\n   c: d,\n     e\n  ? " + q + "}\n"},
		{"brace dash", "k: {\n   c: d,\n     e\n  - " + q + "}\n"},
		{"bracket anchor", "k: [\n   c: d,\n     e\n  &y " + q + "]\n"},
		{"bracket tag", "k: [\n   c: d,\n     e\n  !t " + q + "]\n"},
		{"dash bracket anchor", "- [\n   c: d,\n     e\n  &y " + q + "  ]\n"},
		{"bracket plain", "k: [\n    a,\n  b\n  &y " + q + "  ]\n"},
		{"carried quote", "k: [\"a\n    ] b\",\n  &y " + q + "]\n"},
	} {
		if got := verdict(t, "a.yml", c.src); got != "refuse" {
			t.Errorf("%s: %q = %s, want refuse", c.name, c.src, got)
		}
	}
	// A closed collection is block context again: the quote starts a line after it.
	if got := verdict(t, "a.yml", "k: [a]\nj:\n  - 'x # "+r19claim+"'\n"); got != "clean" {
		t.Errorf("closed flow collection: %s, want clean", got)
	}
}

func TestR23FlowScan(t *testing.T) {
	for _, c := range []struct {
		name  string
		lines []string
		flow  int
		q     byte
	}{
		{"opener", []string{"k: ["}, 1, 0},
		{"balanced", []string{"k: {a: [b]}"}, 0, 0},
		{"closer below zero", []string{"]", "}"}, 0, 0},
		{"doubled quote hides the bracket", []string{"k: ['a'']', "}, 1, 0},
		{"escaped quote hides the bracket", []string{`k: ["a\"]", `}, 1, 0},
		{"apostrophe in a word", []string{"k: [it's ]"}, 0, 0},
		{"comment hides the bracket", []string{"k: [ # ]"}, 1, 0},
		{"glued hash is text", []string{"k: [a#]"}, 0, 0},
		{"quote carried", []string{"k: [\"a", "still"}, 1, '"'},
		{"quote carried then closed", []string{"k: [\"a", "] b\" ]"}, 0, 0},
		{"unclosed quote outside flow", []string{"k: 'a ["}, 0, 0},
		{"document start resets", []string{"k: [", "---"}, 0, 0},
		{"document end resets", []string{"k: [\"a", "..."}, 0, 0},
	} {
		s := newYamlCont()
		func() {
			// A panic is a failed assertion here, not a luckily red suite.
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("%s: flowScan panicked: %v", c.name, r)
				}
			}()
			for _, l := range c.lines {
				s.flowScan(l)
			}
		}()
		if s.flow != c.flow || s.q != c.q {
			t.Errorf("%s: flow=%d q=%q, want flow=%d q=%q", c.name, s.flow, s.q, c.flow, c.q)
		}
	}
}
