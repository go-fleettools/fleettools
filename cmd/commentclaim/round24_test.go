package main

import "testing"

// Round 24: a quote opens a span in block context only where a scalar starts, and
// only "---" or "..." followed by a blank or the end of the line is a document marker.

func TestR24QuoteInPlainKeyFailClosed(t *testing.T) {
	q := "  &y 'x # " + r19claim + "'\n"
	body := "   c: d,\n     e\n"
	for _, c := range []struct{ name, src string }{
		{"bracket", "a 'b: [\n" + body + q + "]\n"},
		{"brace", "a 'b: {\n" + body + q + "}\n"},
		{"dash entry", "- a 'b: [\n" + body + q + "]\n"},
		{"double quote", "a \"b: [\n" + body + q + "]\n"},
		{"comma", "a,'b: [\n" + body + q + "]\n"},
		{"plain value", "k: a 'b: [\n" + body + q + "]\n"},
		{"marker lookalike", "[\n---x\n" + q + "]\n"},
		{"dots lookalike", "[\n...x\n" + q + "]\n"},
		{"key and lookalike", "k: [\n---x\n" + q + "  ]\n"},
	} {
		if got := verdict(t, "a.yml", c.src); got != "refuse" {
			t.Errorf("%s: %q = %s, want refuse", c.name, c.src, got)
		}
	}
}

func TestR24BlockScalarStart(t *testing.T) {
	for _, c := range []struct {
		pre  string
		want bool
	}{
		{"", true},
		{"  ", true},
		{"- ", true},
		{"- - ", true},
		{"? ", true},
		{"k: ", true},
		{"- k: ", true},
		{"&a ", true},
		{"k: !!str ", true},
		{"a ", false},
		{"k: a ", false},
		{"a", false},
		{"k:", false},
		{"a,", false},
		{"-", false},
		{"a-", false},
		{"a\t", false},
		{"k:\t", true},
	} {
		if got := blockScalarStart(c.pre); got != c.want {
			t.Errorf("blockScalarStart(%q) = %v, want %v", c.pre, got, c.want)
		}
	}
}

func TestR24FlowScanQuoteRules(t *testing.T) {
	for _, c := range []struct {
		name  string
		lines []string
		flow  int
		q     byte
	}{
		{"quote in a plain key", []string{"a 'b: ["}, 1, 0},
		{"quote at a value start hides", []string{"k: '[' ["}, 1, 0},
		{"quote after dash hides", []string{"- '[' ["}, 1, 0},
		{"quote after anchor hides", []string{"k: &a '[' ["}, 1, 0},
		{"quote in a plain value counts", []string{"k: a '["}, 1, 0},
		{"marker lookalike keeps the depth", []string{"k: [", "---x"}, 1, 0},
		{"marker with a blank resets", []string{"k: [", "--- x"}, 0, 0},
		{"dots marker resets", []string{"k: [", "..."}, 0, 0},
		{"dots lookalike keeps the depth", []string{"k: [", "...x"}, 1, 0},
	} {
		s := newYamlCont()
		for _, l := range c.lines {
			s.flowScan(l)
		}
		if s.flow != c.flow || s.q != c.q {
			t.Errorf("%s: flow %d q %q, want %d %q", c.name, s.flow, s.q, c.flow, c.q)
		}
	}
}
