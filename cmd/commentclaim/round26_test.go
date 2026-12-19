package main

import "testing"

// Round 26: a colon glued to a word, and an anchor or a tag inside a plain scalar,
// do not start a node; a " #" inside a quoted span is not a comment.

func TestR26FlowScalarStart(t *testing.T) {
	for _, c := range []struct {
		pre  string
		adj  bool
		want bool
	}{
		{"a:", false, false},
		{"a:", true, true},
		{":", false, true},
		{"[:", false, true},
		{"{:", false, true},
		{",:", false, true},
		{"a :", false, true},
		{"a\t:", false, true},
		{"b &x ", false, false},
		{"b !t ", false, false},
		{"b ? ", false, false},
		{"[&x ", false, true},
		{"[ &x !t ", false, true},
		{"a: &x ", false, true},
		{"a:b &x ", false, false},
	} {
		if got := flowScalarStart(c.pre, c.adj); got != c.want {
			t.Errorf("flowScalarStart(%q, %v) = %v, want %v", c.pre, c.adj, got, c.want)
		}
	}
}

func TestR26BlockScalarStartProperty(t *testing.T) {
	for _, c := range []struct {
		pre  string
		want bool
	}{
		{"a &x ", false},
		{"a !t ", false},
		{"a - ", false},
		{"a ? ", false},
		{"&a &b ", true},
		{"- &a ", true},
		{"k: ? ", true},
	} {
		if got := blockScalarStart(c.pre); got != c.want {
			t.Errorf("blockScalarStart(%q) = %v, want %v", c.pre, got, c.want)
		}
	}
}

func TestR26YAMLCommentCut(t *testing.T) {
	for _, c := range []struct {
		l    string
		want int
	}{
		{"a #b", 1},
		{"a#b", -1},
		{"\"a: #\": b", -1},
		{"'a: #': b", -1},
		{"k: \"a\" #c", 6},
		{"k: \"a #", -1},
		{"k: b 'c #d", 7},
		{"k: a#", -1},
		{"k: a ", -1},
		{"k: 'a' 'b' #c", 10},
	} {
		if got := yamlCommentCut(c.l); got != c.want {
			t.Errorf("yamlCommentCut(%q) = %d, want %d", c.l, got, c.want)
		}
	}
}

func TestR26FlowScanGluedColon(t *testing.T) {
	for _, c := range []struct {
		name  string
		lines []string
		flow  int
	}{
		{"glued colon quote is text", []string{"k: {a:'b, c: ["}, 2},
		{"quoted key then colon quote hides", []string{"k: {\"a\":'b, ["}, 1},
		{"carried close then colon quote hides", []string{"k: {\"a", "b\":'c, ["}, 1},
		{"property in plain is text", []string{"k: {a: b &x 'c, d: ["}, 2},
		{"property at a start hides", []string{"k: {a: &x 'c, d: ["}, 1},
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
