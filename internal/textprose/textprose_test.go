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
