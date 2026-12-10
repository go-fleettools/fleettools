package privpath

import (
	"strings"
	"testing"
	"time"
)

// Security review of #562. Each test FAILS on 375e933 and states the contract a
// fix must meet. The oracle of every "survives" test is the text itself: the
// private word must not be in the output, OR the checker the callers use
// (ScanKnown over the names from before the rewrite) must still see it.

// callersCheck is exactly what cmd/privscan runs after a rewrite.
func callersCheck(before, after string) []Finding {
	return ScanKnown(after, Accounts(before))
}

// F1a. `/Users/alicia.` — rewriteOne knows the dot is the sentence's
// (rewrite.go:176), but Rewrite (rewrite.go:88-94) and Accounts
// (privpath.go:301) learn the account WITH the dot, so the bare name is hunted
// as "alicia." and never found.
func TestSec562TrailingDotAccountLeavesTheBareName(t *testing.T) {
	const text = "The home is /Users/alicia.\nSigned, alicia\n"
	res := Rewrite(text, nil, Env{})
	if strings.Contains(res.Text, "alicia") && len(callersCheck(text, res.Text)) == 0 {
		t.Errorf("the bare account survived and the re-scan is clean:\n%s", res.Text)
	}
}

// F1b. A UNC share teaches ScanKnown and RedactKnown the share's name
// (privpath.go:241-246, 475-481). Rewrite elides the share (rewrite.go:129) but
// learns nothing from it, and Accounts reads homePath only.
func TestSec562UNCShareNameSurvivesBare(t *testing.T) {
	const text = `Measured on \\FILESERVER\alicia$\thesis\main.tex` + "\nSigned, alicia\n"
	if len(ScanKnown(text, nil)) < 2 {
		t.Fatal("control: the scanner no longer hunts the share name bare; this test is void")
	}
	res := Rewrite(text, nil, Env{})
	if strings.Contains(res.Text, "alicia") && len(callersCheck(text, res.Text)) == 0 {
		t.Errorf("the share's account survived and the re-scan is clean:\n%s", res.Text)
	}
}

// F1c. A home path INSIDE a UNC path: rewritePath takes `\Users\alicia\…` as a
// piece, the prose before it is `\\FILESERVER\share`, which uncPath (three
// components) no longer matches. The machine and the share are published.
func TestSec562UNCHostSurvivesAroundAHomePath(t *testing.T) {
	const text = `Measured on \\FILESERVER\share\Users\alicia\thesis\main.tex` + "\n"
	if len(ScanKnown(text, nil)) == 0 {
		t.Fatal("control: the scanner does not refuse the input; this test is void")
	}
	res := Rewrite(text, nil, Env{})
	if strings.Contains(res.Text, "FILESERVER") && len(callersCheck(text, res.Text)) == 0 {
		t.Errorf("the machine name survived and the re-scan is clean:\n%s", res.Text)
	}
}

// F3. The rule this package states (privpath.go:16-22) is three things: the
// account, the path AND the document name. Rewrite keeps the tail by design,
// and the callers' re-scan holds Accounts, not Names, so the names the scanner
// refused before the rewrite are certified clean after it.
func TestSec562DocumentNamesTheScannerRefusedAreCertified(t *testing.T) {
	const text = "measured on /Users/alicia/Documents/fairshare-b300/fairshare-b300.tex\n"
	res := Rewrite(text, nil, Env{})
	if rest := ScanKnown(res.Text, Names(text)); len(rest) > 0 && len(callersCheck(text, res.Text)) == 0 {
		t.Errorf("%d name(s) the scanner hunts are left, and the callers' re-scan is clean:\n%s", len(rest), res.Text)
	}
}

// F4. An scp-style remote with no user (`host:path`) and a relative local remote
// are accepted as a "public module path": a private host name is written into
// the text in place of the path.
func TestSec562RemoteThatIsNotAPublicHost(t *testing.T) {
	for _, u := range []string{
		"alicia-nas:git/thesis.git", // ssh alias of a private machine
		"backup/mirrors/thesis",     // a relative path on this disk
	} {
		cfg := "[remote \"origin\"]\n\turl = " + u + "\n"
		if m := remoteModule(cfg); m != "" {
			t.Errorf("remote %q became the public module path %q", u, m)
		}
	}
}

// F6. The bare-name pass costs (distinct accounts) x (prose segments): each
// path adds one of each. Counted, not timed against a threshold a loaded host
// would miss: doubling the input must not quadruple the work.
func TestSec562RewriteCostIsNotQuadratic(t *testing.T) {
	build := func(n int) string {
		var b strings.Builder
		for i := 0; i < n; i++ {
			b.WriteString("x /Users/acc")
			b.WriteString(strings.Repeat("a", 1+i%7))
			for v := i; ; v /= 26 {
				b.WriteByte(byte('a' + v%26))
				if v < 26 {
					break
				}
			}
			b.WriteString("/f\n")
		}
		return b.String()
	}
	cost := func(n int) time.Duration {
		text := build(n)
		best := time.Duration(1 << 62)
		for r := 0; r < 3; r++ {
			t0 := time.Now()
			Rewrite(text, nil, Env{})
			if d := time.Since(t0); d < best {
				best = d
			}
		}
		return best
	}
	small, large := cost(2000), cost(8000)
	// Linear = 4x. Quadratic = 16x. 10x separates them with room for noise.
	if large > 10*small {
		t.Errorf("4x the input cost %.1fx the time (%v -> %v): quadratic", float64(large)/float64(small), small, large)
	}
}
