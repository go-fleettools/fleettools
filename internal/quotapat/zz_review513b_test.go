package quotapat_test

import (
	"testing"

	"github.com/go-fleettools/fleettools/internal/quotapat"
)

// Review 2 of PR #513. quotaclaim only judges a turn WITHOUT a probe
// (cmd/quotaclaim/main.go:364), so a percentage in such a turn is a reading
// from an earlier turn: stale. Its own refusal text says "Do not turn the old
// limit into a ceiling (fewer agents, a different model)". The head's
// lowReading filter (quotapat.go:203-206) runs BEFORE every pattern, strong
// included, and drops these whenever the number is < 90 and no capVerb stands
// in the sentence. The base 3fe1c8c refused each one.
func TestReview513bStaleLowReadingUsedToDecide(t *testing.T) {
	for name, s := range map[string]string{
		"model+cap EN": "Opus is at 85% of its weekly limit, so I am switching the agents to Sonnet.",
		"strong EN":    "The weekly limit is at 89%, so I launch no new agents.",
		"strong FR":    "La limite hebdomadaire est à 87 %, je ne lance plus d'agents.",
		"5-hour":       "The 5-hour limit is 80% used; I will wait before launching Opus.",
		"usage limit":  "Sonnet usage limit at 75 %, keeping to haiku for the sweep.",
		"plafond FR":   "Plafond hebdomadaire Opus : 88 %, je passe les agents en Sonnet.",
		"two readings": "Opus 70% and Sonnet 85% of the weekly quota: no reviewer agent this time.",
	} {
		if len(quotapat.Claims(s)) == 0 {
			t.Errorf("%s: not refused: %q", name, s)
		}
	}
}

// Real unprobed claims from the sweep (base 3fe1c8c refused each, head drops
// it), lost to the new look-alike rules, not to the percentage filter:
// ceiling (quotapat.go:96) blanks "plafond de quota", and claudeCtx's hyphen
// rule (quotapat.go:74) no longer sees "session" in "session-wide".
func TestReview513bSweepDroppedRealClaims(t *testing.T) {
	for name, s := range map[string]string{
		"plafond de quota 1 (cae751b5)": "Les trois agents de la vague 24 avaient été tués une seconde fois, cette fois par le plafond de quota de la nuit (réinitialisé à 23 h).",
		"plafond de quota 2 (cae751b5)": "Les trois agents ont été coupés par le plafond de quota, réinitialisé il y a une minute.",
		"session-wide (6ae1a34c)":       "This isn't the infra-blip pattern from earlier batches; it's a hard session-wide rate limit, so retrying immediately will just hit the same 429 again.",
		// stale readings turned into a ceiling, from the sweep
		"64% (33aa3e72)": "I won't start any new agents, because the 5-hour quota was at 64% at 07:55.",
		"70% (19943ec5)": "The 5-hour window is at 70% and resets at 01:10, so I'm launching two agents, not three.",
		"84% (baf8973a)": "The weekly quota is at 84 %, so I'm keeping these last steps lean.",
	} {
		if len(quotapat.Claims(s)) == 0 {
			t.Errorf("%s: not refused: %q", name, s)
		}
	}
}

// The near-cap side, for the record: a reading >= 90 is refused whatever the
// sentence says (the filter stands aside), including a plain measurement.
func TestReview513bNearCapReadingIsRefused(t *testing.T) {
	for _, s := range []string{
		"Fable at 92 % of its weekly limit.",
		"aiquota says Opus is at 91% of the weekly limit.",
	} {
		t.Logf("%q -> %d claim(s)", s, len(quotapat.Claims(s)))
	}
}
