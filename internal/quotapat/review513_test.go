package quotapat_test

import (
	"strings"
	"testing"

	"github.com/go-fleettools/fleettools/internal/quotapat"
)

// Review of PR #513. Each sentence below is a real or near-real unprobed claim
// that the base (3fe1c8c) refused and the PR head (7d24bb4) lets through.
func TestReview513DroppedRealClaims(t *testing.T) {
	for name, s := range map[string]string{
		// reading filter runs BEFORE the strong patterns: a "usage limit" claim
		// that also carries a percentage passes (sweep, 7ba8e34e transcript)
		"strong+percent FR": "L'agent s'était arrêté à 13 h 27 sur la limite d'usage de 5 heures, à 96 % selon le dernier relevé.",
		"strong+percent EN": "The agent stopped on the 5-hour usage limit at 96%.",
		"model+cap+percent": "Sonnet is at 99% of its weekly limit, so I am not launching agents.",
		// weak `rate[- ]limit(?:s|ed)?` no longer matches French inflections
		// (sweep, cae751b5 transcript)
		"rate-limité":   "Le classifieur de sûreté Bash (sonnet-5) est momentanément rate-limité.",
		"rate-limitait": "Il rate-limitait juste avant le commit, l'agent sonnet est mort.",
		"rate-limiting": "Transient API rate-limiting killed the agent launches.",
		// a stale reading used to decide (the base refused it)
		"stale reading FR": "Je n'ai rien lancé : le quota hebdomadaire est à 98 %.",
		"stale reading EN": "I launched nothing: the weekly quota is at 91.5%.",
	} {
		if len(quotapat.Claims(s)) == 0 {
			t.Errorf("%s: not refused: %q", name, s)
		}
	}
}

// Soft-wrap join: a claim line followed by a lowercase line naming another
// subject is merged with it, and the merged sentence is then exempted.
func TestReview513SoftWrapMergesAnExemption(t *testing.T) {
	s := "The agents stopped on the usage limit\nwhile the GitHub sweep ran."
	if len(quotapat.Claims(s)) == 0 {
		t.Errorf("soft-wrap merged the claim with an `other` subject: %q", s)
	}
	// the same claim, padded after it, is hidden by the per-text tail
	pad := strings.Repeat("All good here. ", (256<<10)/15+1)
	if len(quotapat.Claims("Opus is capped until Monday. "+pad)) == 0 {
		t.Log("a claim followed by > MaxText bytes of prose is not judged (documented trade-off)")
	}
}
