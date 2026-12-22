package privpath

import (
	"strings"
	"testing"
)

func TestFoldKeepsTheLengthAndLowersCase(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", ""},
		{"already lower", "already lower"},
		{"Alicia", "alicia"},
		{"ÉMILIE", "émilie"},
		{"İstanbul", "İstanbul"}, // U+0130 lowers to another length: kept
		{"a\xffB", "a\xffb"},     // not UTF-8: the byte is kept
	}
	for _, c := range cases {
		got := fold(c.in)
		if got != c.want {
			t.Errorf("fold(%q) = %q, want %q", c.in, got, c.want)
		}
		if len(got) != len(c.in) {
			t.Errorf("fold(%q) changed the length: %d -> %d", c.in, len(c.in), len(got))
		}
	}
}

// The ASCII fast path costs nothing for a lowercase line, which is most of
// them: the string comes back itself, and a capital costs one copy.
func TestFoldASCIIAllocations(t *testing.T) {
	lower := "already lower, long enough to be a line of prose"
	if n := testing.AllocsPerRun(50, func() { _ = fold(lower) }); n != 0 {
		t.Errorf("fold of a lowercase ASCII line allocates %v times, want 0", n)
	}
	mixed := "Already Lower, long enough to be a line of prose"
	if n := testing.AllocsPerRun(50, func() { _ = fold(mixed) }); n != 1 {
		t.Errorf("fold of a capitalised ASCII line allocates %v times, want 1", n)
	}
}

func TestNameSetIgnoresCaseAndReportsTextOffsets(t *testing.T) {
	text := "x ÉMILIE and Émilie, ALICIA"
	s := newNameSet([]string{"alicia", "émilie"})
	hits := s.find(text)
	if len(hits) != 3 {
		t.Fatalf("hits = %v, want 3", hits)
	}
	for _, h := range hits {
		got := text[h.start:h.end]
		if !strings.EqualFold(got, s.names[h.name]) {
			t.Errorf("hit %v covers %q, not %q", h, got, s.names[h.name])
		}
	}
}

func TestScanKnownFindsAnotherCase(t *testing.T) {
	fs := ScanKnown("Signed, Alicia\n", []string{"alicia"})
	if len(fs) != 1 || fs[0].Col != 9 {
		t.Errorf("findings = %+v, want one at column 9", fs)
	}
}

// A hunted name that is a prefix or a suffix of another, in several
// siblings, exercises the child lists and the failure links.
func TestNameSetSiblingsAndFailureLinks(t *testing.T) {
	names := []string{"abc", "bcd", "cde", "xbc", "bcx", "abd"}
	s := newNameSet(names)
	text := "abcde xbcx abd bcd"
	var got []string
	for _, h := range s.find(text) {
		got = append(got, text[h.start:h.end])
	}
	want := "abc,xbc,abd,bcd" // cde overlaps abc and is skipped
	if strings.Join(got, ",") != want {
		t.Fatalf("selection = %v, want %s", got, want)
	}
}
