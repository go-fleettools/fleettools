package privpath

import (
	"runtime"
	"strings"
	"testing"
)

// Security re-review of #562 at 3e919d9. Each test states a contract and FAILS
// on that head. All names are synthetic.

// r2check is exactly what cmd/privscan runs after a rewrite at 3e919d9
// (export.go:252, main.go:361).
func r2check(before, after string) []Finding {
	return ScanKnown(after, Identities(before))
}

// R1. Identities documents "accounts, UNC hosts and UNC share names"
// (privpath.go:317-319), but uncPath (privpath.go:113) has no capture group for
// the host: m[1] is the share and m[2] begins with a backslash, so
// strings.Split(m[2], `\`)[0] is always "". The host is never learned, never
// hunted bare, and the callers' re-scan cannot see it once the path is gone.
func TestSecR2IdentitiesHoldsTheUNCHost(t *testing.T) {
	const text = `copied from \\FILESERVER\share\thesis\main.tex` + "\n"
	for _, id := range Identities(text) {
		if id == "FILESERVER" {
			return
		}
	}
	t.Errorf("Identities = %q: the host of the share is not among them", Identities(text))
}

func TestSecR2UNCHostSurvivesBareAndIsCertified(t *testing.T) {
	const text = `copied from \\FILESERVER\share\thesis\main.tex` + "\n" +
		"FILESERVER was rebooted twice during the run\n"
	res := Rewrite(text, nil, Env{})
	if strings.Contains(res.Text, "FILESERVER") && len(r2check(text, res.Text)) == 0 {
		t.Errorf("the machine name survived and the callers' re-scan is clean:\n%s", res.Text)
	}
}

// R2. The account class is ASCII with no space (rewrite.go:15,
// privpath.go:96). A Windows profile directory is commonly "First Last": the
// match stops at the space, the first word is replaced by ~ and the rest of the
// person's name is published, with a clean re-scan. A non-ASCII first letter is
// not matched at all.
func TestSecR2AccountWithASpaceOrANonASCIILetter(t *testing.T) {
	for name, c := range map[string]struct{ text, private string }{
		"space":      {`log at C:\Users\Jeanne Dupontel\Documents\run.log` + "\n", "Dupontel"},
		"accent mid": {"log at /Users/renée/Documents/run.log\n", "/Documents/run.log"},
		"accent 1st": {"log at /Users/Émilie/Documents/run.log\n", "Émilie"},
	} {
		t.Run(name, func(t *testing.T) {
			res := Rewrite(c.text, nil, Env{})
			if name == "accent mid" {
				// The tail must be kept, but the account must be gone whole: `~ée/…`
				// publishes the end of the name.
				if strings.Contains(res.Text, "ée") && len(r2check(c.text, res.Text)) == 0 {
					t.Errorf("half of the account survived and the re-scan is clean:\n%s", res.Text)
				}
				return
			}
			if strings.Contains(res.Text, c.private) && len(r2check(c.text, res.Text)) == 0 {
				t.Errorf("%q survived and the callers' re-scan is clean:\n%s", c.private, res.Text)
			}
		})
	}
}

// R3. Windows and macOS account names are case-insensitive, and a signature
// capitalises a name. The bare hunt is byte-exact.
func TestSecR2AccountInAnotherCaseSurvives(t *testing.T) {
	const text = "measured on /Users/alicia/thesis/main.tex\nSigned, Alicia\n"
	res := Rewrite(text, nil, Env{})
	if strings.Contains(res.Text, "Alicia") && len(r2check(text, res.Text)) == 0 {
		t.Errorf("the account survived in another case and the re-scan is clean:\n%s", res.Text)
	}
}

// R4. Resource bound, memory. newNameSet (names.go:76-82) allocates one
// map[byte]int32 per trie node, i.e. per BYTE of every hunted name, and an
// account has no length limit. Allocation is exact under load; the bound is
// stated as a multiple of the input. cmd/privscan accepts 64 MiB.
func TestSecR2RewriteMemoryIsBoundedByTheInput(t *testing.T) {
	const size = 256 << 10
	text := "x /Users/" + strings.Repeat("a", size) + "/f\n"
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	Rewrite(text, nil, Env{})
	runtime.ReadMemStats(&after)
	got := after.TotalAlloc - before.TotalAlloc
	const factor = 32
	if got > factor*uint64(len(text)) {
		t.Errorf("Rewrite allocated %d bytes for a %d-byte input (%.0fx, bound %dx): at the 64 MiB the command accepts that is %.1f GiB",
			got, len(text), float64(got)/float64(len(text)), factor, float64(got)/float64(len(text))*64/1024)
	}
}

// R5. Resource bound, the re-scan. inPath (privpath.go:449-458) re-runs both
// path regexes over the WHOLE line for every occurrence of every name, so one
// line with k paths costs k x k. Counted in allocations (exact under load), not
// timed: 4x the input must not cost 16x.
func TestSecR2ScanKnownIsNotQuadraticInOneLine(t *testing.T) {
	cost := func(k int) float64 {
		line := strings.Repeat("/Users/alicia/f ", k)
		return testing.AllocsPerRun(2, func() { ScanKnown(line, nil) })
	}
	small, large := cost(100), cost(400)
	if large > 8*small {
		t.Errorf("4x the paths on one line cost %.1fx the allocations (%.0f -> %.0f): quadratic", large/small, small, large)
	}
}
