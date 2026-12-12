package privpath

import "testing"

// The decoding guards: a reference that does not spell a printable character is
// left as written, so a decoded newline cannot move the lines of the view.
func TestR5DecodeEscapesKeepsWhatIsNotACharacter(t *testing.T) {
	for _, in := range []string{
		"a&#10;b", "a&#x0a;b", "a&#127;b", "a&#x110000;b", "a&#xD800;b",
		"a&#99999999999;b", `a\ud800b`, `a\u000ab`, "a%0ab", "a%00b", "a%7fb",
	} {
		if got := decodeEscapes(in); got != in {
			t.Errorf("decodeEscapes(%q) = %q, want it unchanged", in, got)
		}
	}
	for in, want := range map[string]string{
		"a&#65;b": "aAb", "a&#x41;b": "aAb", `aAb`: "aAb", "a%41b": "aAb",
		"a&sol;b": "a/b", "a%252Fb": "a/b",
	} {
		if got := decodeEscapes(in); got != want {
			t.Errorf("decodeEscapes(%q) = %q, want %q", in, got, want)
		}
	}
}

// wholeWord: a letter or a digit on either side makes the match part of a word.
func TestR5WholeWordEdges(t *testing.T) {
	for _, c := range []struct {
		seg  string
		a, b int
		want bool
	}{
		{"mac", 0, 3, true},
		{"xmac", 1, 4, false},
		{"7mac", 1, 4, false},
		{"mac x", 0, 3, true},
		{"macx", 0, 3, false},
		{"mac7", 0, 3, false},
		{"(mac)", 1, 4, true},
		{"éMac", 2, 5, false},
	} {
		if got := wholeWord(c.seg, c.a, c.b); got != c.want {
			t.Errorf("wholeWord(%q, %d, %d) = %v, want %v", c.seg, c.a, c.b, got, c.want)
		}
	}
}

// A lower-case run that is prose is not a spaced account: no hit takes words.
func TestR5SpacedLowerProseTakesNoWords(t *testing.T) {
	for _, in := range []string{"/Users/jean and the rest", "/Users/jean is here"} {
		for _, h := range homeScanRe(homePath, in) {
			if len(h.words) != 0 {
				t.Errorf("%q: took words %q", in, h.words)
			}
		}
	}
}

// No words found: the account stays its first word and the end stays where the
// account pattern stopped.
func TestR5SpacedWordsNoneFound(t *testing.T) {
	text := "/Users/Jean and the rest"
	l := homePath.FindStringSubmatchIndex(text)
	if l == nil {
		t.Fatal("no home path")
	}
	words, end := spacedWords(text, l)
	if words != nil || end != l[3] {
		t.Errorf("spacedWords = %q, %d; want nil, %d", words, end, l[3])
	}
}
