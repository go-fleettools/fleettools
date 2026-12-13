package privpath

import (
	"strings"
	"testing"
	"time"
)

// Security review, round 7, head 0284218. Witnesses: each test FAILS at that
// head. Untracked in the reviewer clone, not pushed. All names are synthetic.

// The class round 6 reported fixed (S1): an escape or inline markup INSIDE the
// account stops the account pattern, the fix removes the head only and the
// re-scan certifies a text that still shows the rest of the account. These
// spellings are neither in TestR6FixDoesNotCertifyHalfAnAccount nor in
// TestR6KnownGaps / #576.
func TestSecR7FixCertifiesHalfAnAccount(t *testing.T) {
	for name, c := range map[string]struct{ text, leak string }{
		"emphasis twice in a row":        {"/Users/a*l*icia/thesis.tex", "icia"},
		"emphasis at every letter":       {"/Users/a*l*i*c*i*a/thesis.tex", "ia/"},
		"four stars":                     {"/Users/a****licia/thesis.tex", "licia"},
		"escaped star":                   {`/Users/a\*licia/thesis.tex`, "licia"},
		"escaped punctuation":            {`/Users/a\!licia/thesis.tex`, "licia"},
		"escaped underscore twice":       {`/Users/ali\_\_cia/thesis.tex`, "cia"},
		"escape then emphasis":           {`/Users/al\_*icia*/thesis.tex`, "icia"},
		"legacy reference, no semicolon": {"<p>/Users/ren&eacutee-dupont/thesis.tex</p>", "dupont"},
	} {
		out, rest := fixResidual(c.text)
		if len(rest) == 0 && strings.Contains(out, c.leak) {
			t.Errorf("%s: certified (0 residual findings) with %q still in the output %q", name, c.leak, out)
		}
	}
}

// Whole home paths the gate does not see at all (0 findings, so --fix says
// clean and export exits 0). None is pinned by TestR6KnownGaps or listed in
// #576, #570, #573, #248.
func TestSecR7GateMisses(t *testing.T) {
	for name, text := range map[string]string{
		"dot component (rsync, normalised by every shell)": "/Users/./alicia/thesis.tex",
		"dot component under home":                         "/home/./alicia/thesis.tex",
		"shell brace list":                                 "/Users/{alicia,bob}/thesis.tex",
		"quoted component":                                 `/Users/"alicia"/thesis.tex`,
		"code span closed before the account":              "`/Users/`alicia/thesis.tex",
		"account as a markdown link":                       "/Users/[alicia](https://x.example)/thesis.tex",
		"tab before the account":                           "/Users/\talicia/thesis.tex",
		"cyrillic ghe for r in the root":                   "/Useгs/alicia/thesis.tex",
		"armenian oh for o in the root":                    "/hօme/alicia/thesis.tex",
		"armenian seh for U in the root":                   "/Սsers/alicia/thesis.tex",
		"percent sign encoded five times":                  "%252525252FUsers%252525252Falicia%252525252Fthesis.tex",
	} {
		if got := ScanKnown(text, nil); len(got) == 0 {
			t.Errorf("%s: 0 findings on %q", name, text)
		}
	}
}

// --fix replaces a whole line by its decoded view, so escapes that have nothing
// to do with the path are decoded in the file it writes: escaped markup
// becomes live markup.
func TestSecR7FixKeepsUnrelatedEscapes(t *testing.T) {
	out, _ := fixResidual("&lt;script src=x&gt; see /Users/a&#108;icia/thesis.tex and https://x.example/a%20b")
	if strings.Contains(out, "<script") {
		t.Errorf("escaped markup was decoded into live markup: %q", out)
	}
	if !strings.Contains(out, "a%20b") {
		t.Errorf("an unrelated percent escape was decoded: %q", out)
	}
}

// Cost of the view pass: every line differs from its view.
func TestSecR7ViewPassIsLinear(t *testing.T) {
	shape := func(n int) string {
		return strings.Repeat("see /Users/a&#108;icia/a*l*i*c*i*a/thesis.tex &amp; %2F\n", n)
	}
	cost := func(n int) time.Duration {
		text := shape(n)
		best := time.Duration(1 << 62)
		for i := 0; i < 3; i++ {
			t0 := time.Now()
			fixResidual(text)
			if d := time.Since(t0); d < best {
				best = d
			}
		}
		return best
	}
	a, b := cost(2000), cost(8000)
	ratio := float64(b) / float64(a)
	t.Logf("2000 lines %v, 8000 lines %v, ratio %.1f (linear is 4)", a, b, ratio)
	if ratio > 8 {
		t.Errorf("4x the input costs %.1fx", ratio)
	}
}
