package main

import "testing"

// Round 25: a YAML backslash is not an escape outside a quoted scalar, and in flow
// context a quote opens a span only where a node starts.

func TestR25FlowScalarStart(t *testing.T) {
	for _, c := range []struct {
		pre  string
		want bool
	}{
		{"", true},
		{"[", true},
		{"{", true},
		{",", true},
		{":", true},
		{"a:", true},
		{"[ ", true},
		{"a, ", true},
		{"a:\t", true},
		{"? ", true},
		{"&a ", true},
		{"!t ", true},
		{"a", false},
		{"a ", false},
		{"a\t", false},
		{"a b ", false},
		{"b ", false},
		{"?a ", false},
		{"&a", false},
		{"!t", false},
		{"?", false},
		{"a ?", false},
	} {
		if got := flowScalarStart(c.pre); got != c.want {
			t.Errorf("flowScalarStart(%q) = %v, want %v", c.pre, got, c.want)
		}
	}
}

func TestR25FlowScanDepth(t *testing.T) {
	for _, c := range []struct {
		name  string
		lines []string
		flow  int
	}{
		{"quote in a plain flow value", []string{"k: {a: b 'c, d: ["}, 2},
		{"then a close", []string{"k: {a: b 'c, d: [", "  e'],"}, 1},
		{"quote at a flow node start hides", []string{"k: {a: 'b, ['"}, 1},
		{"quote after a comma hides", []string{"k: [a, 'b]', ["}, 2},
	} {
		s := newYamlCont()
		for _, l := range c.lines {
			s.flowScan(l)
		}
		if s.flow != c.flow {
			t.Errorf("%s: flow %d, want %d", c.name, s.flow, c.flow)
		}
	}
}

func TestR25YAMLFailClosed(t *testing.T) {
	q := "  - 'x # " + r19claim + "'\n"
	for _, c := range []struct{ name, src string }{
		{"backslash plain", "k: \\ 'x # " + r19claim + "'\n"},
		{"backslash dash", "- \\ 'x # " + r19claim + "'\n"},
		{"backslash bare", "\\ 'x # " + r19claim + "'\n"},
		{"backslash tab", "k: \\\t'x # " + r19claim + "'\n"},
		{"backslash double", "k: \\ \"x # " + r19claim + "\"\n"},
		{"flow quote in plain", "k: {a: b 'c, d: [\n  e'],\n  f: g\n" + q + "  }\n"},
	} {
		if got := verdict(t, "a.yml", c.src); got != "refuse" {
			t.Errorf("%s: %q = %s, want refuse", c.name, c.src, got)
		}
	}
}
