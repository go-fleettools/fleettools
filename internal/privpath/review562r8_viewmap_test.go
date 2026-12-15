package privpath

import (
	"regexp"
	"strings"
	"testing"
)

// subst with no match hands back the mapped text it was given, not a copy: the
// view of a long line without any markup costs nothing.
func TestR8SubstWithoutMatchSharesTheRanges(t *testing.T) {
	m := newMapped("plain text, no markup")
	r := m.subst(regexp.MustCompile(`#+`), func(string) string { return "x" })
	if r.s != m.s || &r.lo[0] != &m.lo[0] || &r.hi[0] != &m.hi[0] {
		t.Errorf("subst without a match copied the ranges: %q", r.s)
	}
	// A match does rebuild them, and the ranges follow the token.
	m = newMapped("a##b")
	r = m.subst(regexp.MustCompile(`#+`), func(string) string { return "-" })
	if r.s != "a-b" || r.lo[1] != 1 || r.hi[1] != 3 {
		t.Errorf("subst with a match: %q lo=%v hi=%v", r.s, r.lo, r.hi)
	}
}

// nfkc of a text that is already normal hands back the mapped text it was given.
func TestR8NFKCOfANormalTextSharesTheRanges(t *testing.T) {
	m := newMapped("already normal, ASCII and é")
	r := m.nfkc()
	if r.s != m.s || &r.lo[0] != &m.lo[0] || &r.hi[0] != &m.hi[0] {
		t.Errorf("nfkc of a normal text copied the ranges: %q", r.s)
	}
	// A compatibility form is rewritten, as one token standing for its raw bytes.
	m = newMapped("xﬁy")
	r = m.nfkc()
	if r.s != "xfiy" {
		t.Errorf("nfkc(%q) = %q", m.s, r.s)
	}
}

// A name given in a compatibility spelling is hunted as the reader sees it: the
// fuzz oracle found "0" rewritten for a full-width 0 (the text has no private
// reading in its raw bytes, only in its view).
func TestR8NameInCompatibilitySpellingIsHuntedInTheView(t *testing.T) {
	for _, c := range []struct{ text, name string }{
		{"0", "０"},
		{"signed alicia today", "ａｌｉｃｉａ"},
	} {
		res := Rewrite(c.text, []string{c.name}, Env{})
		if res.Text == c.text {
			t.Errorf("Rewrite(%q, %q) left the text as it was", c.text, c.name)
		}
	}
}

// A view whose lower-cased form has other offsets is one span, whole: the
// offsets of lv would otherwise be applied to v.
func TestR8ViewSpansOfALengthChangingLowerCaseIsOneSpan(t *testing.T) {
	v := "İ /Users/alicia/x"
	if len(strings.ToLower(v)) == len(v) {
		t.Fatalf("the lower case of %q keeps its length: the case does not exercise the guard", v)
	}
	got := viewSpans(v, nil)
	if len(got) != 1 || got[0] != (span{0, len(v)}) {
		t.Errorf("viewSpans(%q) = %v, want the whole view", v, got)
	}
	if got := viewSpans("/Users/alicia/x", nil); len(got) == 1 && got[0] == (span{0, len("/Users/alicia/x")}) {
		t.Errorf("an ordinary view is not one whole span: %v", got)
	}
}
