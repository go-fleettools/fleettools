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

func TestRound9FalsePositivesPass(t *testing.T) {
	for _, s := range []string{
		"J'ai lancé le correctif de rate-limiting par hôte en arrière-plan ; je te préviendrai quand il aura terminé.",
		"3 agents sonnet travaillent pour lui, et sa session principale en opus se limite à coordonner.",
		"Ils resteront indisponibles tant que vous ne les aurez pas autorisés depuis claude.ai.",
		"Trois tours de revue Opus ont trouvé un plafond de workers trop bas.",
		"Les workers Opus plafonnent à cinq.",
		"Fable at 9% of its weekly limit.",
		"Opus is at 42 % of the weekly limit.",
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

// The judgement is bounded: a 64 MiB turn is cut to its last MaxText bytes.
func TestRound9LargeTextIsBounded(t *testing.T) {
	for name, s := range map[string]string{
		"sentences": strings.Repeat("The build is green and the tests pass. ", 1<<20),
		"one":       strings.Repeat("the build is green and the tests pass and ", 1<<20),
		"quotes":    strings.Repeat("Opus « a ", 4<<20),
	} {
		var m0, m1 runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&m0)
		t0 := time.Now()
		quotapat.Claims(s)
		d := time.Since(t0)
		runtime.ReadMemStats(&m1)
		alloc := (m1.TotalAlloc - m0.TotalAlloc) >> 20
		t.Logf("%s: %d MB in, %v, +%d MB", name, len(s)>>20, d, alloc)
		if d > 5*time.Second || alloc > 512 {
			t.Errorf("%s: %v and %d MB for MaxText=%d", name, d, alloc, quotapat.MaxText)
		}
	}
	// the claim at the END of a large text is still found
	s := strings.Repeat("All good here. ", 1<<20) + "Opus is capped until Monday."
	if len(quotapat.Claims(s)) == 0 {
		t.Error("the claim at the end of a large text was missed")
	}
}

func TestMaxTextCutsAtTheTail(t *testing.T) {
	claim := "Opus is capped until Monday. "
	// exactly MaxText bytes of text: nothing is cut
	if len(quotapat.Claims(claim+strings.Repeat("x", quotapat.MaxText-len(claim)))) == 0 {
		t.Error("a text of MaxText bytes lost its head")
	}
	// one byte more: the head is cut
	if cs := quotapat.Claims(claim + strings.Repeat("x", quotapat.MaxText-len(claim)+len(claim))); len(cs) != 0 {
		t.Errorf("the head of a long text was judged: %q", cs[0].Sentence)
	}
	// a cut through a multi-byte rune is moved to the rune's end
	s := strings.Repeat("é", quotapat.MaxText) + " Opus is capped until Monday."
	if len(quotapat.Claims(s)) == 0 {
		t.Error("the claim after a multi-byte tail cut was lost")
	}
}
