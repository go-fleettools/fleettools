package quotapat_test

import (
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/go-fleettools/fleettools/internal/quotapat"
)

func TestRound9FalseNegativesAreRefused(t *testing.T) {
	for _, s := range []string{
		"Opus is limited until 21:00.",
		"Sonnet is rate‑limited until 21:00.",
		"Sonnet is rate–limited until 21:00.",
		"Opus4.5 is capped until 21:00.",
		"The sonnets are capped until 21:00.",
		"Sonnet hit its “weekly limit” at 18:00.",
		"Sonnet hit its \"weekly limit\" at 18:00.",
		"Sonnet est « plafonné » jusqu'à lundi.",
		"Sonnet maxed out its allowance until 21:00.",
		"Sonnet alcanzó su límite semanal.",
		"The 27\" monitor is fine. Opus is capped. Fine \"x\".",
		"Sonnet hit\nits limit.",
		"Opus is\n  capped until Monday.",
		"Spawned a haiku checker. ghget is fine. Opus is capped until Monday.",
	} {
		if len(quotapat.Claims(s)) == 0 {
			t.Errorf("not refused: %q", s)
		}
	}
}

// A percentage is no longer an exemption (review 2): a reading WITHOUT a probe
// in the turn is the unprobed claim the gate exists for, and quotaclaim clears
// a turn that holds a probe before the patterns run.
func TestRound9ReadingWithoutProbeIsRefused(t *testing.T) {
	for _, s := range []string{
		"Fable at 9% of its weekly limit.",
		"Opus is at 42 % of the weekly limit.",
	} {
		if len(quotapat.Claims(s)) == 0 {
			t.Errorf("not refused: %q", s)
		}
	}
}

func TestRound9FalsePositivesPass(t *testing.T) {
	for _, s := range []string{
		"J'ai lancé le correctif de rate-limiting par hôte en arrière-plan ; je te préviendrai quand il aura terminé.",
		"3 agents sonnet travaillent pour lui, et sa session principale en opus se limite à coordonner.",
		"Ils resteront indisponibles tant que vous ne les aurez pas autorisés depuis claude.ai.",
		"Trois tours de revue Opus ont trouvé un plafond de workers trop bas.",
		"Les workers Opus plafonnent à cinq.",
		"Launched the opus reviewer. **Next**: the disk quota is full.",
		"The sonnet implementer is done. `ghget` now retries on a GitHub 429.",
		"Spawned a haiku checker. ghget hit the GitHub secondary rate limit.",
		"An agent is adding per-host rate limiting to the crawler.",
	} {
		if cs := quotapat.Claims(s); len(cs) != 0 {
			t.Errorf("refused: %q -> %q", s, cs[0].Sentence)
		}
	}
	// a reading that states a cap is still a claim
	if len(quotapat.Claims("Opus hit 100% of its weekly limit.")) == 0 {
		t.Error("a cap reached at 100% passed")
	}
}

// The judgement is bounded: a 64 MiB text is cut to its first and last MaxText bytes.
func TestRound9LargeTextIsBounded(t *testing.T) {
	// Wall time moves 20x between a laptop and a loaded CI runner (measured:
	// 0.3 s against 6 s), so the bound is a RATIO to the cost of a text of
	// exactly MaxText bytes of the same shape, which is what a cut text costs.
	measure := func(s string) (time.Duration, uint64) {
		best, alloc := time.Duration(1<<62), uint64(0)
		for i := 0; i < 2; i++ {
			var m0, m1 runtime.MemStats
			runtime.GC()
			runtime.ReadMemStats(&m0)
			t0 := time.Now()
			quotapat.Claims(s)
			d := time.Since(t0)
			runtime.ReadMemStats(&m1)
			if d < best {
				best, alloc = d, m1.TotalAlloc-m0.TotalAlloc
			}
		}
		return best, alloc
	}
	for name, unit := range map[string]string{
		"sentences": "The build is green and the tests pass. ",
		"one":       "the build is green and the tests pass and ",
		"quotes":    "Opus « a ",
	} {
		small := strings.Repeat(unit, 2*quotapat.MaxText/len(unit))
		big := strings.Repeat(unit, (64<<20)/len(unit))
		ds, as := measure(small)
		db, ab := measure(big)
		t.Logf("%s: small %v +%d KB, big (%d MB) %v +%d KB", name, ds, as>>10, len(big)>>20, db, ab>>10)
		if db > 4*ds+50*time.Millisecond || ab > 2*as+(8<<20) {
			t.Errorf("%s: a %d MB text costs %v and %d KB, a MaxText one %v and %d KB: the bound does not hold",
				name, len(big)>>20, db, ab>>10, ds, as>>10)
		}
	}
	// the claim at the END of a large text is still found
	s := strings.Repeat("All good here. ", 1<<20) + "Opus is capped until Monday."
	if len(quotapat.Claims(s)) == 0 {
		t.Error("the claim at the end of a large text was missed")
	}
}

func TestMaxTextCutsTheMiddle(t *testing.T) {
	claim := "Opus is capped until Monday. "
	pad := strings.Repeat("x", quotapat.MaxText-len(claim))
	// a text of exactly 2*MaxText bytes is judged whole: a claim in the middle
	// is found
	whole := pad + " " + claim + strings.Repeat("x", quotapat.MaxText-len(claim)-1)
	if len(whole) > 2*quotapat.MaxText || len(quotapat.Claims(whole)) == 0 {
		t.Errorf("a text of %d bytes lost its middle", len(whole))
	}
	// the claim at the HEAD of a long text and at its TAIL are both found
	long := strings.Repeat("All good here. ", 1<<20)
	if len(quotapat.Claims(claim+long)) == 0 {
		t.Error("the claim at the head of a long text was lost")
	}
	if len(quotapat.Claims(long+claim)) == 0 {
		t.Error("the claim at the tail of a long text was lost")
	}
	// a claim in the middle of a text longer than 2*MaxText is not judged
	if cs := quotapat.Claims(long + claim + long); len(cs) != 0 {
		t.Errorf("the middle of a long text was judged: %q", cs[0].Sentence)
	}
	// a cut through a multi-byte rune is moved to the rune's end
	s := strings.Repeat("é", quotapat.MaxText) + " Opus is capped until Monday."
	if len(quotapat.Claims(s)) == 0 {
		t.Error("the claim after a multi-byte tail cut was lost")
	}
}
