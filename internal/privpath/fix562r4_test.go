package privpath

import (
	"strings"
	"testing"
)

// Round 4 of #562: the gate is a substring search for an identity, the fix
// replaces at sub-token boundaries.

func TestR4FixReplacesAtSubTokenBoundaries(t *testing.T) {
	in := "built in /Users/alicia/x/y.tex\n" +
		"Alicias-MacBook-Pro id_rsa_alicia.pub alicia_dev alicia2 aliciaHome myAlicia alicia\n" +
		"Alicias\n"
	got := Rewrite(in, nil, Env{}).Text
	if strings.Contains(strings.ToLower(got), "alicia") {
		t.Errorf("account left in the fix output:\n%s", got)
	}
	for _, keep := range []string{"-MacBook-Pro", ".pub"} {
		if !strings.Contains(got, keep) {
			t.Errorf("public text %q was rewritten:\n%s", keep, got)
		}
	}
}

func TestR4FixKeepsAccountInsideAnotherWord(t *testing.T) {
	got := Rewrite("in /Users/alicia/x.go\nAliciana and Malicia\n", nil, Env{}).Text
	if !strings.Contains(got, "Aliciana and Malicia") {
		t.Errorf("a word that merely contains the account was rewritten:\n%s", got)
	}
}

// What the fix leaves, the gate still refuses.
func TestR4GateRefusesAccountInsideAWord(t *testing.T) {
	text := "in /Users/alicia/x.go\nAliciana\n"
	res := Rewrite(text, nil, Env{})
	left := ScanKnown(res.Text, Identities(text))
	if len(left) != 1 || left[0].Line != 2 || left[0].Match != "alicia" {
		t.Errorf("want one finding on line 2, got %+v", left)
	}
}

func TestR4GateIsSubstringForAnAccountAndAWordForADocument(t *testing.T) {
	// ann is an account: Annual is a finding (fail closed).
	if f := ScanKnown("Annual\n", []string{"ann"}); len(f) != 1 {
		t.Errorf("account inside a word: want 1 finding, got %+v", f)
	}
	// thesisproject is a document name learnt from a path: whole token only.
	f := ScanKnown("see /Users/bob/thesisproject/x.tex\nthesisprojects are fine\n", nil)
	for _, x := range f {
		if x.Line == 2 {
			t.Errorf("a document name inside a longer word is a finding: %+v", x)
		}
	}
	// A UNC host is an identity: substring.
	f = ScanKnown("\\\\fileserver\\alicia$\\a\\b.tex\nfileserverfoo\n", nil)
	found := false
	for _, x := range f {
		found = found || x.Line == 2
	}
	if !found {
		t.Errorf("a UNC host inside a word is not a finding: %+v", f)
	}
}

func TestR4GateKeepsRoleAccountsAndGenericSharesExempt(t *testing.T) {
	text := "/home/git/hooks/x and \\\\nas01\\share\\thesis\\main.tex\n" +
		"github.com/go-gitsafe/gitsafe, gitlab, postgres, www-data, shared shares\n"
	for _, f := range ScanKnown(text, []string{"git", "gitlab", "postgres", "www-data"}) {
		if f.Line == 2 {
			t.Errorf("an exempt name is a finding: %+v", f)
		}
	}
}

func TestR4TokenBoundary(t *testing.T) {
	cases := []struct {
		p, q, po, qo rune
		want         bool
	}{
		{' ', 'a', ' ', 'a', true},
		{'a', ' ', 'a', ' ', true},
		{'a', '_', 'a', '_', true},
		{'_', 'a', '_', 'a', true},
		{'a', '2', 'a', '2', true},
		{'2', 'a', '2', 'a', true},
		{'1', '2', '1', '2', false},
		{'a', 'h', 'a', 'H', true},
		{'a', 'h', 'A', 'H', false},
		{'a', 'h', 'a', 'h', false},
		{'a', '田', 'a', '田', true},
		{'田', 'a', '田', 'a', true},
		{'田', '中', '田', '中', false},
		{'a', 0x0301, 'a', 0x0301, false},
		{'2', 0x0301, '2', 0x0301, false}, // a digit does not shed its mark
	}
	for _, c := range cases {
		if got := tokenBoundary(c.p, c.q, c.po, c.qo); got != c.want {
			t.Errorf("tokenBoundary(%q,%q,%q,%q) = %v, want %v", c.p, c.q, c.po, c.qo, got, c.want)
		}
	}
}

func TestR4UnspacedScriptIsASubstring(t *testing.T) {
	for _, r := range "田中ひカタ๑ກខမཀ" {
		if !isUnspaced(r) {
			t.Errorf("%q is not unspaced", r)
		}
	}
	if isUnspaced('a') {
		t.Error("a spaced script is unspaced")
	}
	// Round 5: Hangul is spaced but agglutinative (`한글은` = 한글 + particle), and
	// UAX #29 gives no word break inside a syllable run, so a name is matched
	// inside a run like an unspaced script's.
	if !isUnspaced('한') {
		t.Error("a Hangul name glued to its particle must be found")
	}
	s := newNameSet([]string{"田中太郎"})
	for _, text := range []string{"田中太郎さんの報告", "abc田中太郎", "さん田中太郎"} {
		if h := s.findTokens(text); len(h) != 1 {
			t.Errorf("%q: want 1 hit, got %v", text, h)
		}
	}
	if h := newNameSet([]string{"alicia"}).findTokens("alicia様の報告"); len(h) != 1 {
		t.Errorf("a Latin name before a CJK run: %v", h)
	}
	// An unspaced name is found even where a spaced one in the same set is not.
	mixed := newNameSet([]string{"田中太郎", "alicia"})
	if h := mixed.findTokens("xalicia 田中太郎さん"); len(h) != 1 || h[0].name != 0 {
		t.Errorf("mixed set: %v", h)
	}
}

func TestR4OverlappingNamesMergeInTheFix(t *testing.T) {
	s := newNameSet([]string{"jean-marc", "marc-antoine"})
	text := "x jean-marc-antoine y"
	h := s.findTokens(text)
	if len(h) != 1 || text[h[0].start:h[0].end] != "jean-marc-antoine" {
		t.Errorf("overlapping names: %v", h)
	}
	if h := s.find(text); len(h) != 1 || text[h[0].start:h[0].end] != "jean-marc" {
		t.Errorf("find must keep its non-overlapping selection: %v", h)
	}
	// A name nested in the longer one adds nothing.
	n := newNameSet([]string{"jean-marc-antoine", "marc"})
	if h := n.findTokens("jean-marc-antoine"); len(h) != 1 || h[0].end != len("jean-marc-antoine") {
		t.Errorf("nested name: %v", h)
	}
}

// A name that itself begins with a combining mark is still found at the very
// start of a text: the text edge is a boundary, whatever follows it.
func TestR4NameBeginningWithAMarkAtTheTextStart(t *testing.T) {
	s := newNameSet([]string{"́xy"})
	if h := s.findTokens("́xy rest"); len(h) != 1 {
		t.Errorf("mark-initial name at text start: %v", h)
	}
}

func TestR4UNCDoubledBackslashesAreRewrittenAndRedacted(t *testing.T) {
	text := `{"f": "\\\\fileserver\\alicia$\\thesis\\main.tex"}`
	res := Rewrite(text, nil, Env{})
	if strings.Contains(res.Text, "fileserver") || strings.Contains(res.Text, "alicia") {
		t.Errorf("escaped UNC left: %s", res.Text)
	}
	if !strings.Contains(res.Text, `\\thesis\\main.tex`) {
		t.Errorf("the document path was not kept: %s", res.Text)
	}
	got, n := RedactKnown(text, nil)
	if n == 0 || strings.Contains(got, "fileserver") {
		t.Errorf("Redact left it: %d %s", n, got)
	}
	if f := Scan(text); len(f) != 1 || f[0].Kind != "unc path" {
		t.Errorf("Scan: %+v", f)
	}
	if ids := Identities(text); len(ids) != 2 {
		t.Errorf("Identities: %v", ids)
	}
	if u := uncAll(`\\hbox\scriptstyle \\\\hbox\\scriptstyle`); len(u) != 0 {
		t.Errorf("TeX is a share: %v", u)
	}
	both := uncAll(`\\fileserver\alicia$\a\b.tex and \\\\otherhost\\bob$\\c\\d.tex`)
	if len(both) != 2 || both[0].host() != "fileserver" || both[1].share() != "bob$" || both[1].tail() != `\\c\\d.tex` {
		t.Errorf("both spellings: %+v", both)
	}
}

func TestR4DecomposedAccountIsOneName(t *testing.T) {
	text := "/Users/joséphine/x.go"
	if a := Accounts(text); len(a) != 1 || a[0] != "joséphine" {
		t.Errorf("Accounts: %q", a)
	}
	got := Rewrite(text+"\nby joséphine\n", nil, Env{}).Text
	if strings.Contains(got, "phine") {
		t.Errorf("left: %q", got)
	}
}

func TestR4Unspaced(t *testing.T) {
	if !hasUnspaced("a田") || hasUnspaced("abc") {
		t.Error("hasUnspaced")
	}
}
