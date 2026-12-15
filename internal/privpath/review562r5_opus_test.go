package privpath

import (
	"strings"
	"testing"
)

// r5Clean rewrites text and asserts the output holds none of the private
// strings (compared lower-cased) and that the residual scan, fed with the
// identities of the INPUT, reports nothing.
func r5Clean(t *testing.T, name, text string, private ...string) {
	t.Helper()
	res := Rewrite(text, nil, Env{})
	low := strings.ToLower(res.Text)
	for _, p := range private {
		if strings.Contains(low, strings.ToLower(p)) {
			t.Errorf("%s: output still holds %q: %q", name, p, res.Text)
		}
	}
	if gate := ScanKnown(res.Text, Identities(text)); len(gate) != 0 {
		t.Errorf("%s: residual scan reports %v on %q", name, gate, res.Text)
	}
}

func TestR5DottedCapitalIFoldsWithItsAccount(t *testing.T) {
	r5Clean(t, "turkish", "/Users/ilknur/x\nSigned İlknur, ILKNUR", "lknur")
}

func TestR5LongAndSlashUNCAreRewritten(t *testing.T) {
	r5Clean(t, "long-UNC", `see \\?\UNC\fileserver\alicia$\thesis\main.tex here`, "fileserver", "alicia")
	r5Clean(t, "slash-UNC", `see //fileserver/alicia$/thesis/main.tex here`, "fileserver", "alicia")
}

func TestR5ShortAccountsAreNotFoundInPlaceholders(t *testing.T) {
	r5Clean(t, "eli", "/Users/eli/x and Eli wrote it", "eli wrote")
	r5Clean(t, "pat", "/Users/pat/x and \\\\srv01\\proj\\a\\b", "srv01")
}

func TestR5AccountInsideAKeptFileNameIsElided(t *testing.T) {
	r5Clean(t, "cv", "/Users/alicia/notes/alicia-cv.pdf", "alicia")
}

func TestR5NormViewFastPathAndDecoding(t *testing.T) {
	if got := normView("plain text"); got != "plain text" {
		t.Errorf("ASCII without escapes must be returned as is, got %q", got)
	}
	if got := normView(`alicia\_dupont`); got != `alicia_dupont` {
		t.Errorf("a markdown-escaped underscore must be unescaped, got %q", got)
	}
	if got := normView("al​icia"); got != "alicia" {
		t.Errorf("a zero-width space must be dropped, got %q", got)
	}
	if got := normView("a%20b"); got != "a b" {
		t.Errorf("percent escapes must decode, got %q", got)
	}
}

func TestR5IsASCII(t *testing.T) {
	if !isASCII("abc \x7f") || isASCII("é") || isASCII("a\x80") {
		t.Error("isASCII misjudges the 7-bit boundary")
	}
}

func TestR5MergeSpansKeepsOrderAndTheFirstListOnATie(t *testing.T) {
	got := mergeSpans([][2]int{{0, 2}, {5, 9}}, [][2]int{{0, 7}, {3, 4}, {8, 9}})
	want := [][2]int{{0, 2}, {0, 7}, {3, 4}, {5, 9}, {8, 9}}
	if len(got) != len(want) {
		t.Fatalf("mergeSpans = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("mergeSpans = %v, want %v", got, want)
		}
	}
}

func TestR5MergeHitsKeepsOrderAndTheFirstListOnATie(t *testing.T) {
	a := []nameHit{{start: 0, end: 1}, {start: 4, end: 5}}
	b := []nameHit{{start: 0, end: 9}, {start: 2, end: 3}}
	got := mergeHits(a, b)
	starts := []int{0, 0, 2, 4}
	ends := []int{1, 9, 3, 5}
	if len(got) != 4 {
		t.Fatalf("mergeHits = %v", got)
	}
	for i := range got {
		if got[i].start != starts[i] || got[i].end != ends[i] {
			t.Fatalf("mergeHits[%d] = %v, want %d..%d", i, got[i], starts[i], ends[i])
		}
	}
}

func TestR5MergeFindingsKeepsLineColumnOrder(t *testing.T) {
	a := []Finding{{Line: 1, Col: 5}, {Line: 3, Col: 1}}
	b := []Finding{{Line: 1, Col: 2}, {Line: 1, Col: 5}, {Line: 2, Col: 9}}
	got := mergeFindings(a, b)
	want := [][2]int{{1, 2}, {1, 5}, {1, 5}, {2, 9}, {3, 1}}
	if len(got) != len(want) {
		t.Fatalf("mergeFindings = %v", got)
	}
	for i := range want {
		if got[i].Line != want[i][0] || got[i].Col != want[i][1] {
			t.Fatalf("mergeFindings[%d] = %d:%d, want %v", i, got[i].Line, got[i].Col, want[i])
		}
	}
	if got := mergeFindings(nil, b); len(got) != 3 {
		t.Errorf("mergeFindings(nil, b) lost findings: %v", got)
	}
	if got := mergeFindings(a, nil); len(got) != 2 {
		t.Errorf("mergeFindings(a, nil) lost findings: %v", got)
	}
}

// The two guards the old code carried survive the rewrite: a generic account's
// home path is kept by RedactKnown, and ScanKnown orders by line, then column.
func TestR5RedactKnownKeepsAGenericAccountPath(t *testing.T) {
	text := "see /Users/runner/work/x and /Users/zoelle/y"
	got, n := RedactKnown(text, nil)
	if !strings.Contains(got, "/Users/runner/work/x") {
		t.Errorf("a generic account was redacted: %q", got)
	}
	if strings.Contains(got, "zoelle") || n != 1 {
		t.Errorf("RedactKnown = %q, %d; want the personal path redacted once", got, n)
	}
}

func TestR5ScanKnownOrdersByLineThenColumn(t *testing.T) {
	text := "x /Users/zoelle/a\nzoelle-more /Users/zoelle/b /Users/maelle/c\n/Users/zoelle/d"
	fs := ScanKnown(text, []string{"zoelle", "maelle"})
	if len(fs) < 3 {
		t.Fatalf("ScanKnown found %d: %v", len(fs), fs)
	}
	for i := 1; i < len(fs); i++ {
		p, q := fs[i-1], fs[i]
		if q.Line < p.Line || (q.Line == p.Line && q.Col < p.Col) {
			t.Errorf("finding %d (%d:%d) precedes %d (%d:%d)", i, q.Line, q.Col, i-1, p.Line, p.Col)
		}
	}
}

// A capital look-alike folds to the CAPITAL Latin letter: the spaced-name
// rule keys on a capital first letter, so a lower-cased fold would hide it.
func TestR5ConfusableCapitalKeepsItsCase(t *testing.T) {
	for in, want := range map[string]string{
		"Аlice": "Alice", // Cyrillic capital A
		"аlice": "alice", // Cyrillic small a
		"Еmma":  "Emma",  // Cyrillic capital Ie
	} {
		if got := normView(in); got != want {
			t.Errorf("normView(%q) = %q, want %q", in, got, want)
		}
	}
}

// spacedWords answers (nil, end of the account) when no word follows, and the
// words with the new end when one does.
func TestR5SpacedWordsBothSidesOfTheMatch(t *testing.T) {
	var w []string
	var end int
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Errorf("unmatched: spacedWords panicked: %v", r)
			}
		}()
		// A lower-case word that is a plain word of prose is not a surname.
		w, end = spacedWords(`/Users/Jean and/x`, []int{0, 11, 7, 11})
	}()
	if w != nil || end != 11 {
		t.Errorf("unmatched: words %v end %d, want nil 11", w, end)
	}
	w, end = spacedWords(`C:\Users\Jean Dupont\x`, []int{0, 13, 9, 13})
	if len(w) != 1 || w[0] != "Dupont" || end != 20 {
		t.Errorf("matched: words %v end %d, want [Dupont] 20", w, end)
	}
}

func TestR5Occurrences(t *testing.T) {
	got := occurrences("aXXXXb", "XX")
	if len(got) != 2 || got[0] != [2]int{1, 3} || got[1] != [2]int{3, 5} {
		t.Errorf("occurrences = %v, want two non-overlapping spans", got)
	}
	if got := occurrences("abc", "z"); len(got) != 0 {
		t.Errorf("occurrences of an absent string = %v", got)
	}
}

func TestR5TailWithoutEscapes(t *testing.T) {
	kept, accts := tailWithoutEscapes([]string{"a", "..", "b"})
	if len(accts) != 0 || len(kept) != 3 {
		t.Errorf("a `..` staying inside the home is left as written, got %v %v", kept, accts)
	}
	kept, accts = tailWithoutEscapes([]string{"..", "roberto", "x"})
	if len(accts) != 1 || accts[0] != "roberto" || len(kept) != 1 || kept[0] != "x" {
		t.Errorf("an escape names the next account, got %v %v", kept, accts)
	}
	kept, accts = tailWithoutEscapes([]string{".", "a"})
	if len(accts) != 0 || len(kept) != 2 {
		t.Errorf("`.` alone is not an escape, got %v %v", kept, accts)
	}
}

func TestR5NamePieces(t *testing.T) {
	got := namePieces("alicia.dupont-x_ab")
	if len(got) != 2 || got[0] != "alicia" || got[1] != "dupont" {
		t.Errorf("namePieces = %v, want [alicia dupont]", got)
	}
	if got := namePieces("1234.root"); len(got) != 0 {
		t.Errorf("digits and generic names are not pieces, got %v", got)
	}
}

func TestR5MergeFindingsShortcutsDoNotAllocate(t *testing.T) {
	a := []Finding{{Line: 1, Col: 1}}
	if n := testing.AllocsPerRun(10, func() { mergeFindings(a, nil) }); n != 0 {
		t.Errorf("mergeFindings(a, nil) allocates %v times", n)
	}
	if n := testing.AllocsPerRun(10, func() { mergeFindings(nil, a) }); n != 0 {
		t.Errorf("mergeFindings(nil, b) allocates %v times", n)
	}
}

func TestR5UNCLeadIsJudged(t *testing.T) {
	const path = "fileserver/share/dir/file.txt"
	// An odd run of backslashes is judged one byte later (round 5, O1): the
	// share is still found, the first backslash is the lead's own.
	if got := uncAll(`x\\\fileserver\share\dir\file.txt`); len(got) != 1 || got[0].host() != "fileserver" {
		t.Errorf("an odd backslash run still holds the share: %v", got)
	}
	if got := uncAll(`x\\fileserver\share\dir\file.txt`); len(got) != 0 && got[0].start != 1 {
		t.Errorf("unexpected start %v", got)
	}
	// A forward-slash lead needs a clean character before it.
	for _, before := range []string{":", ".", "_", "-", "a", "7", "é"} {
		if got := uncAll(before + "//" + path); len(got) != 0 {
			t.Errorf("%q before // must refuse the share, got %v", before, got)
		}
	}
	if got := uncAll(" //" + path); len(got) != 1 {
		t.Errorf("a space before // leaves a share, got %v", got)
	}
	if got := uncAll(" ///" + path); len(got) != 0 {
		t.Errorf("three slashes are not a share, got %v", got)
	}
	if got := uncAll(" //usr/lib/dir/file.txt"); len(got) != 0 {
		t.Errorf("//usr is a Unix directory, not a server, got %v", got)
	}
	if got := uncAll(" //USR/lib/dir/file.txt"); len(got) != 0 {
		t.Errorf("the Unix directory test is case-insensitive, got %v", got)
	}
}

func TestR5OddBackslashRunBeforeAShareIsRefused(t *testing.T) {
	if got := uncAll(` \\\fileserver\share\dir\file.txt`); len(got) != 1 || got[0].host() != "fileserver" {
		t.Errorf("an odd backslash run holds the share one byte later: %v", got)
	}
	if got := uncAll(` \\fileserver\share\dir\file.txt`); len(got) != 1 {
		t.Errorf("an even run is a share: %v", got)
	}
}

func TestR5LowerCaseUsersBeginsAPathOnly(t *testing.T) {
	for _, before := range []string{"x", "7", ".", "_", "-", ":", "%", "é"} {
		if got := homeAll(before + "/users/alicia/dir/file.txt"); len(got) != 0 {
			t.Errorf("%q before /users/ continues a URL, got %v", before, got)
		}
	}
	for _, before := range []string{"", " ", "(", `"`} {
		if got := homeAll(before + "/users/alicia/dir/file.txt"); len(got) != 1 {
			t.Errorf("%q before /users/ begins a path, got %v", before, got)
		}
	}
}

func TestR5SpacedWordsNeverExtendAGenericAccount(t *testing.T) {
	text := `C:\Users\root Documents\x.docx`
	l := homeAll(text)
	if len(l) != 1 {
		t.Fatalf("homeAll = %v", l)
	}
	if words, end := spacedWords(text, l[0]); len(words) != 0 || end != l[0][3] {
		t.Errorf("a generic account is never extended, got %v %d", words, end)
	}
	text = `C:\Users\alicia Dupont\x.docx`
	l = homeAll(text)
	if words, _ := spacedWords(text, l[0]); len(words) != 1 || words[0] != "Dupont" {
		t.Errorf("a spaced account is extended, got %v", words)
	}
}
