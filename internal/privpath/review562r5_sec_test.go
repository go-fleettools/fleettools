package privpath

import (
	"strings"
	"testing"
)

// Security review r5 of #562 at 8821726. All names are synthetic.

// r5 runs the export pipeline and reports: output, residual findings, and the
// gate's verdict on the ORIGINAL text.
func r5(t *testing.T, text string, private ...string) {
	t.Helper()
	gate := len(Scan(text))
	res := Rewrite(text, nil, Env{})
	left := len(ScanKnown(res.Text, Identities(text)))
	t.Logf("gate=%d OUT=%q residual=%d ids=%q", gate, res.Text, left, Identities(text))
	low := strings.ToLower(res.Text)
	for _, p := range private {
		if strings.Contains(low, strings.ToLower(p)) && left == 0 {
			t.Errorf("certified (0 residual) while the output holds %q (gate on the original: %d finding(s))", p, gate)
		}
	}
}

func TestSecR5Leaks(t *testing.T) {
	cases := []struct {
		name, text string
		private    []string
	}{
		{"markdown-escaped underscore", "built in /Users/alicia\\_dupont/thesis/main.tex\n", []string{"dupont"}},
		{"dotdot to another account", "see /Users/alicia/../roberto/Documents/x.tex\n", []string{"roberto"}},
		{"dotdot windows", "see C:\\Users\\alicia\\..\\roberto\\Documents\\x.tex\n", []string{"roberto"}},
		{"unc doubled tail separator", "see \\\\fileserver\\alicia$\\\\thesis\\main.tex\n", []string{"fileserver", "alicia"}},
		{"unc doubled share separator", "see \\\\fileserver\\\\alicia$\\\\thesis\\\\main.tex\n", []string{"fileserver", "alicia"}},
		{"unc forward tail", "see \\\\fileserver\\alicia$/thesis/main.tex\n", []string{"fileserver", "alicia"}},
		{"unc forward slashes", "see //fileserver/alicia$/thesis/main.tex\n", []string{"fileserver", "alicia"}},
		{"unc long form", "see \\\\?\\UNC\\fileserver\\alicia$\\thesis\\main.tex\n", []string{"fileserver", "alicia"}},
		{"unc spaced share", "see \\\\fileserver\\Alicia Dupont\\thesis\\main.tex\n", []string{"fileserver", "dupont"}},
		{"unc spaced dir", "see \\\\fileserver\\alicia$\\My Thesis\\main.tex\n", []string{"fileserver", "alicia"}},
		{"unc two-letter host", "see \\\\pc\\alicia$\\thesis\\main.tex\n", []string{"alicia"}},
		{"unc triple-escaped", "see \\\\\\\\\\\\\\\\fileserver\\\\\\\\alicia$\\\\\\\\thesis\\\\\\\\main.tex\n", []string{"fileserver", "alicia"}},
		{"spaced windows account, no trailing separator", "cd C:\\Users\\Jean Dupont\n", []string{"dupont"}},
		{"spaced windows account quoted", "cd \"C:\\Users\\Jean Dupont\"\n", []string{"dupont"}},
		{"spaced unix account", "in /Users/Jean Dupont/Documents/x.tex\n", []string{"dupont"}},
		{"spaced short word", "in C:\\Users\\Jo Li\\x.tex\n", []string{"Li\\"}},
		{"apostrophe account", "in C:\\Users\\O'Brien\\Documents\\x.tex\n", []string{"brien"}},
		{"short account in share", "see \\\\fileserver\\data\\Users\\al\\x.tex\n", []string{"\\al\\"}},
		{"home then share", "see /home/al\\\\fileserver\\secret$\\dir\\x\n", []string{"/al"}},
		{"account in tail", "see /Users/alicia/Documents/alicia-cv.pdf\n", []string{"alicia"}},
		{"turkish dotted I", "in /Users/\u0130lker/x.tex\nsigned ilker\n", []string{"ilker"}},
		{"sharp s", "in /home/stra\u00dfer/x.tex\nsigned STRASSER\n", []string{"strasser"}},
		{"final sigma", "in /home/\u039d\u0399\u039a\u039f\u03a3/x.tex\nsigned \u03bd\u03b9\u03ba\u03bf\u03c2\n", []string{"\u03bd\u03b9\u03ba\u03bf\u03c2"}},
		{"soft hyphen", "in /Users/alicia/x.tex\nsigned ali\u00adcia\n", []string{"ali\u00adcia"}},
		{"zero width joiner", "in /Users/alicia/x.tex\nsigned ali\u200bcia\n", []string{"ali\u200bcia"}},
		{"fullwidth", "in /Users/alicia/x.tex\nsigned \uff41\uff4c\uff49\uff43\uff49\uff41\n", []string{"\uff41\uff4c\uff49\uff43\uff49\uff41"}},
		{"ligature", "in /Users/\ufb01ona/x.tex\nsigned fiona\n", []string{"fiona"}},
		{"cyrillic homoglyph path", "in /Users/alicia/x.tex and /U\u0455ers/roberto/y.tex\n", []string{"roberto"}},
		{"lowercase users", "in /users/roberto/y.tex\n", []string{"roberto"}},
		{"percent-encoded", "in file:///Users/alicia%5Fdupont/x.tex\n", []string{"dupont"}},
		{"percent-encoded space", "in file:///Users/alicia%20dupont/x.tex\n", []string{"dupont"}},
		{"mark then name", "in /Users/alicia/x.tex\nsigned alicia\u0301\n", []string{"alicia"}},
		{"nfc prose for nfd path", "in /Users/jose\u0301/x.tex\nsigned jos\u00e9 JOS\u00c9\n", []string{"jos\u00e9"}},
		{"hangul", "in /home/\ud55c\uae00/x.tex\nsigned \ud55c\uae00\uc740\n", []string{"\ud55c\uae00"}},
		{"account dot part", "in /home/alicia.dupont/x.tex\nsigned Dupont\n", []string{"dupont"}},
		{"account at mark boundary", "in /home/alicia/x.tex\nxalicia Xalicia ALICIA aLiCiA alicia's\n", []string{" alicia", "aLiCiA"}},
		{"8.3 short name", "in C:\\Users\\ALICIA~1\\AppData\\x\n", []string{"alicia"}},
		{"tilde user", "in ~alicia/Documents and /Users/alicia/x\n", []string{"alicia"}},
		{"var home", "in /var/home/alicia/x and /export/home/alicia/y\n", []string{"alicia"}},
		{"backslash unix", "in \\home\\roberto\\x\n", []string{"roberto"}},
		{"tripled separators", "in C:\\\\\\Users\\\\\\roberto\\\\\\x and /Users//roberto2//x\n", []string{"roberto"}},
		{"html entity", "in &#47;Users&#47;roberto&#47;x and /Users/alicia&#95;dupont/x\n", []string{"roberto", "dupont"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { r5(t, c.text, c.private...) })
	}
}

// Cost: a home path is tested against EVERY share (overlapsUNC, rewrite.go).
func TestSecR5QuadraticOverlap(t *testing.T) {
	build := func(n int) string {
		return strings.Repeat("\\\\abc\\de\\f ", n) + strings.Repeat("/home/abc ", n)
	}
	small, large := build(10000), build(40000)
	ts := minDuration(func() { Rewrite(small, nil, Env{}) })
	tl := minDuration(func() { Rewrite(large, nil, Env{}) })
	ratio := float64(tl) / float64(ts)
	t.Logf("input x4, time x%.1f", ratio)
	// Linear is x4; quadratic is x16. The limit leaves room for a loaded host.
	if ratio > 11 {
		t.Errorf("time x%.1f for input x4: the share-overlap test is quadratic", ratio)
	}
}

// Cost: the dictionary chain is walked at every sub-token boundary where every
// name fails at its END (rewrite: findTokens).
func TestSecR5QuadraticChain(t *testing.T) {
	build := func(n int) string {
		var b strings.Builder
		for k := 1; k <= n; k++ {
			b.WriteString("/home/")
			b.WriteString(strings.Repeat("BBa", k))
			b.WriteString("B\n")
		}
		b.WriteString("x")
		b.WriteString(strings.Repeat("aBB", b.Len()/3))
		b.WriteString("Bq\n")
		return b.String()
	}
	small, large := build(100), build(200)
	for name, f := range map[string]func(string){
		"Rewrite":   func(s string) { Rewrite(s, nil, Env{}) },
		"ScanKnown": func(s string) { ScanKnown(s, nil) },
	} {
		ts := minDuration(func() { f(small) })
		tl := minDuration(func() { f(large) })
		ratio := float64(tl) / float64(ts)
		t.Logf("%s: input x%.1f, time x%.1f", name, float64(len(large))/float64(len(small)), ratio)
		// The input grows x4 (names and haystack); linear is x4, a chain walked at
		// every boundary x16.
		if ratio > 11 {
			t.Errorf("%s: time x%.1f for input x%.1f: the name chain is walked in full at every boundary", name, ratio, float64(len(large))/float64(len(small)))
		}
	}
}
