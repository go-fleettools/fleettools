package textprose

import (
	"strings"
	"testing"
)

func TestProseStripsCodeAndQuotes(t *testing.T) {
	in := "keep this\n```\nfenced\n```\nuse `inline` here\n> quoted line\nsay «guillemets» and “curly” and \"straight\" ok"
	got := Prose(in)
	for _, bad := range []string{"fenced", "inline", "quoted line", "guillemets", "curly", "straight"} {
		if strings.Contains(got, bad) {
			t.Errorf("%q survived: %q", bad, got)
		}
	}
	for _, good := range []string{"keep this", "here", "ok"} {
		if !strings.Contains(got, good) {
			t.Errorf("%q lost: %q", good, got)
		}
	}
}

func TestSentences(t *testing.T) {
	got := Sentences("One. Two? Three!\nFour")
	if len(got) < 3 {
		t.Fatalf("%q", got)
	}
}

func FuzzProse(f *testing.F) {
	f.Add("```a`b«c\"")
	f.Fuzz(func(t *testing.T, s string) { _ = Sentences(Prose(s)) })
}

func TestSentencesStrictSplits(t *testing.T) {
	cases := []struct {
		in   string
		want int
	}{
		{"Launched it. **Next**: the quota.", 2},
		{"Done.** Next one.", 2},
		{"Done. _Then_ more.", 2},
		{"Spawned a checker. ghget hit it.", 2},
		{"See e.g. the docs.", 1},
		{"In the U.S. is it.", 1},
		{"Foo etc. and bar.", 1},
		{"A. is a letter.", 1},
		{"Version 1.2. and later.", 1},
		{"It wraps\nonto the next line.", 1},
		{"It wraps  \n  onto the next line.", 1},
		{"It ends.\nonto the next line.", 2},
		{"It wraps\nOnto a new one.", 2},
		{"- item one\n- item two", 2},
		{"# Title\nbody text", 2},
		{"para one\n\npara two", 2},
		{"Wait... what", 1},
		{"Really?! yes", 2},
		{"The end.", 1},
		{"x.\n", 1},
	}
	for _, c := range cases {
		if got := SentencesStrict(c.in); len(got) != c.want {
			t.Errorf("%q: %d sentences %q, want %d", c.in, len(got), got, c.want)
		}
	}
}

func TestProseKeepsTextAfterAnInchMark(t *testing.T) {
	got := Prose("A 27\" screen. Opus is capped. Fine \"x\" ok.")
	if !strings.Contains(got, "Opus is capped") || strings.Contains(got, "\"x\"") {
		t.Errorf("%q", got)
	}
	if got := Prose("say «qz» then “jx” and \"kq\" end"); strings.ContainsAny(got, "qzjxk") {
		t.Errorf("a quotation survived: %q", got)
	}
	if got := Prose("\"first\" and \"second\""); strings.Contains(got, "first") || strings.Contains(got, "second") {
		t.Errorf("%q", got)
	}
}

func TestSentencesStrictLineJoins(t *testing.T) {
	for in, want := range map[string]int{
		"\nlower case here":       1,
		"**Opus**:\nfoo bar":      2,
		"first;\nsecond line":     2,
		"| a | b |\nlower cell":   2,
		"Done. + more text":       1,
		"Done. (the end) and now": 2,
	} {
		if got := SentencesStrict(in); len(got) != want {
			t.Errorf("%q: %d sentences %q, want %d", in, len(got), got, want)
		}
	}
}

func TestDotEnds(t *testing.T) {
	for _, c := range []struct {
		in   string
		i    int
		want bool
	}{
		{"a.", 1, true},
		{"a.**", 1, true},
		{"a.   ", 1, true},
		{"a. \n  b", 1, true},
		{"a. B", 1, true},
		{"a. 3", 1, true},
		{"ab. b", 2, true},
		{"a.b", 1, false},
		{"a. +", 1, false},
		{"e.g. b", 3, false},
		{"etc. b", 3, false},
		{"x. b", 1, false},
		{". b", 0, false},
	} {
		if got := dotEnds([]rune(c.in), c.i); got != c.want {
			t.Errorf("dotEnds(%q, %d) = %v, want %v", c.in, c.i, got, c.want)
		}
	}
}
