package textprose

import (
	"reflect"
	"strings"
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

// delimiterAt follows CommonMark 0.31.2: left- and right-flanking runs with
// the punctuation and Unicode whitespace clauses, and the intraword rule of _.
func TestDelimiterAt(t *testing.T) {
	for _, c := range []struct {
		s                string
		i                int // the index of the second marker of the run
		open, close, run bool
	}{
		// an alphanumeric on both sides: both-flanking, so * opens and closes
		{"2**20", 2, true, true, true},
		{"Voir**Opus", 5, true, true, true},
		{"é**é", 2, true, true, true},
		// ... and _ loses both inside a word
		{"snake__case", 6, false, false, true},
		{"foo__bar", 4, false, false, true},
		{"a **b** c", 3, true, false, true},
		{"a **b** c", 6, false, true, true},
		{"**b", 1, true, false, true},
		{"b**", 2, false, true, true},
		{"b** c", 2, false, true, true},
		{"b **c", 3, true, false, true},
		{"x***y", 2, true, true, true},
		{"x***y", 3, false, false, false}, // the third marker is not the second of its run
		{"a ***b", 3, true, false, true},
		{"a ***b", 4, false, false, false},
		{"a*b", 1, false, false, false}, // a single marker is no run of two
		{"**", 1, false, false, true},   // whitespace on both sides: neither
		{"ab", 1, false, false, false},
		{"a_b", 1, false, false, false},
		// whitespace on both sides, Unicode included: neither
		{"a ** b", 3, false, false, true},
		{"n ** 2", 3, false, false, true},
		{"a ** b", 3, false, false, true},
		{"a ** b", 3, false, false, true},
		{"a **b", 3, true, false, true},
		// punctuation clauses
		{"é**.", 2, false, true, true},
		{"1**", 2, false, true, true},
		{"f(**kwargs)", 3, true, false, true},
		{"[**docs]", 2, true, false, true},
		{"$**x", 2, true, false, true},
		{"x.** y", 3, false, true, true},
		{"a **(b", 3, true, false, true},
		{"(**)", 2, true, true, true},
		{"a __b__ c", 3, true, false, true},
		// a backslash makes the first marker a literal character
		{`\**x`, 2, false, false, false},
		{`\\**x`, 3, true, false, true},
		{`a \**x`, 4, false, false, false},
	} {
		open, closes, run := delimiterAt([]rune(c.s), c.i)
		if open != c.open || closes != c.close || run != c.run {
			t.Errorf("delimiterAt(%q, %d) = %v %v %v, want %v %v %v", c.s, c.i, open, closes, run, c.open, c.close, c.run)
		}
	}
}

// The first character of the text is never the second marker of a run. A
// panic is reported as a failure, not left to crash the binary.
func TestDelimiterAtFirstCharacter(t *testing.T) {
	for _, s := range []string{"**", "__x", "*"} {
		func() {
			defer func() {
				if p := recover(); p != nil {
					t.Errorf("delimiterAt(%q, 0) panicked: %v", s, p)
				}
			}()
			if _, _, ok := delimiterAt([]rune(s), 0); ok {
				t.Errorf("delimiterAt(%q, 0) is a run", s)
			}
		}()
	}
}

// A span that was closed is closed: a later "**" before a quote is not read
// as the close of an open span, so the dot ends the sentence. The same for
// "__", and for a run before a quote that follows a spaced, inert "**".
func TestClosedSpanStaysClosed(t *testing.T) {
	for _, c := range []struct {
		s    string
		want int
	}{
		{"**Sonnet** is fine.**\" Next one.", 2},
		{"__Sonnet__ is fine.__\" Next one.", 2},
		{"A ** b.**\" Next one.", 2},
		{"A ** b.** Next one.", 1},
		{"**Sonnet** is fine.** Next one.", 1},
		{"__Sonnet__ is fine.__ Next one.", 1},
		{"Done.** Next one.", 2},
	} {
		if got := SentencesStrict(c.s); len(got) != c.want {
			t.Errorf("%q: %d sentences %q, want %d", c.s, len(got), got, c.want)
		}
	}
}

// A stray earlier marker (a ** that opens, or one that is escaped, spaced or
// in code) must not hide the claim of a later bold span: a reading of the
// union carries the merged sentence.
func TestStrayMarkersKeepTheMerge(t *testing.T) {
	claims := []struct{ s, a, b string }{
		{"**Budget Claude à 73 %.** À ce rythme, épuisé avant lundi.", "73 %.**", "épuisé"},
		{"**Opus is at 95 %.** Capped until Monday.", "95 %.**", "Capped"},
		{"Voir**Opus is at 95 %.** Capped until Monday.", "95 %.**", "Capped"},
		{"Budget**Claude à 73 %.** À ce rythme, épuisé avant lundi.", "73 %.**", "épuisé"},
	}
	prefixes := []string{
		"", "Call f(**kwargs) here. ", "Cost is n ** 2 here. ", `Write \** literally. `,
		"See [**docs] now. ", "Voir**Opus est cité. ", "It holds 2**20 rows. ", "Run `x **y` now. ",
		"A **stray opener. ", "Odd ** ** ** here. ",
	}
	for _, c := range claims {
		for _, p := range prefixes {
			in := p + c.s
			found := false
			for _, r := range Readings(in) {
				for _, s := range r {
					if strings.Contains(s, c.a) && strings.Contains(s, c.b) {
						found = true
					}
				}
			}
			if !found {
				t.Errorf("no reading joins %q and %q in %q", c.a, c.b, in)
			}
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
