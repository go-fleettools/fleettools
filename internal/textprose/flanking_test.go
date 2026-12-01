package textprose

import (
	"reflect"
	"testing"
)

// A stray "**" earlier on the line must not invert the pairing of the later
// spans: the closing dot of a later span is read as one, and the merge holds.
func TestReview518StrayStarsInvertParity(t *testing.T) {
	in := "It holds 2**20 rows. **Budget Claude à 73 %.** À ce rythme, épuisé."
	got := SentencesStrict(in)
	want := []string{"It holds 2**20 rows.", "**Budget Claude à 73 %.** À ce rythme, épuisé."}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

// delimiterAt follows CommonMark's flanking rule: a run with an alphanumeric
// character on both sides is no delimiter.
func TestDelimiterAt(t *testing.T) {
	for _, c := range []struct {
		s    string
		i    int // the index of the second marker of the run
		want bool
	}{
		{"2**20", 2, false},
		{"snake__case", 6, false},
		{"a **b** c", 3, true},
		{"a **b** c", 6, true},
		{"**b", 1, true},
		{"b**", 2, true},
		{"b** c", 2, true},
		{"b **c", 3, true},
		{"x***y", 2, false},
		{"x***y", 3, false}, // the third marker is not the second of its run
		{"a ***b", 3, true},
		{"a ***b", 4, false},
		{"a*b", 1, false},
		{"**", 0, false},
		{"a ** b", 3, true},
		{"é**é", 2, false},
		{"é**.", 2, true},
		{"1**", 2, true},
	} {
		if got := delimiterAt([]rune(c.s), c.i); got != c.want {
			t.Errorf("delimiterAt(%q, %d) = %v, want %v", c.s, c.i, got, c.want)
		}
	}
}

// Without a ** or __ the flat readings repeat the first two and are not made.
func TestReadingsSkipTheFlatOnesWithoutBold(t *testing.T) {
	if n := len(Readings("Opus is capped. Sonnet is not.\nok")); n != 2 {
		t.Errorf("no marker: %d readings, want 2", n)
	}
	for _, s := range []string{"**Opus is capped.** x", "a __b__ c", "2**20"} {
		if n := len(Readings(s)); n != 4 {
			t.Errorf("%q: %d readings, want 4", s, n)
		}
	}
}
