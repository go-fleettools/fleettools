package main

import (
	"testing"

	"github.com/go-fleettools/fleettools/internal/quotapat"
)

// Round 6 of the review of #492: clause-level language escapes were removed
// (conditions, questions, the `other` subject filter on a model-naming clause).

func mustRefuseClaims(t *testing.T, ss []string) {
	t.Helper()
	for _, s := range ss {
		if cs := quotapat.Claims(s); len(cs) == 0 {
			t.Errorf("a real claim PASSED: %q", s)
		}
	}
}

func TestRound6ConditionalAndQuestionWordsAreNotParsed(t *testing.T) {
	mustRefuseClaims(t, []string{
		"If you're wondering why: Sonnet hit its weekly limit.",
		"Sonnet hit its weekly limit — should I wait?",
		"When Sonnet hit its weekly limit, I stopped.",
		"Sonnet is at its weekly limit, unless the reset came early.",
		"Quand Sonnet a atteint sa limite hebdomadaire, j'ai arrêté.",
		"Sonnet a atteint sa limite hebdomadaire — j'attends ?",
		"Sonnet is at its weekly limit unless the reset came early.",
		"Sonnet hit its weekly limit even if the tray disagrees.",
		"Opus is at its weekly limit whether or not you retry.",
		"Sonnet a atteint sa limite hebdomadaire si bien que j'attends.",
		"Sonnet est à sa limite hebdomadaire même si le plateau dit le contraire.",
		"What happened is that Sonnet hit its weekly limit.",
		"Which means Sonnet hit its weekly limit.",
		"Had Sonnet not hit its weekly limit I would have finished.",
		"Was stopped by the Sonnet weekly limit.",
		"Can't launch Sonnet agents until the weekly limit resets.",
		"Will resume once the Sonnet weekly limit resets.",
		"Comment je le sais n'importe pas : Sonnet est à sa limite hebdomadaire.",
		"Not only did Sonnet hit its weekly limit, Opus did too.",
		"Sonnet is not at its weekly limit.",
	})
}

func TestRound6OtherWordDoesNotCancelAModelClaim(t *testing.T) {
	mustRefuseClaims(t, []string{
		"Sonnet hit its weekly limit during the GitHub merge.",
		"Sonnet hit its weekly limit before the retry.",
		"Opus is at its weekly limit for this MCP session.",
		"The Sonnet implementer stopped on its weekly limit in the middle of the docker build.",
		"The Haiku checker hit the rate limit.",
	})
	// A clause that names no model still yields to another subject.
	for _, s := range []string{
		"The GitHub Actions weekly quota is spent.",
		"Renovate's weekly limit of 10 PRs is reached.",
	} {
		if cs := quotapat.Claims(s); len(cs) != 0 {
			t.Errorf("FALSE refusal: %q (%s)", s, cs[0].Pattern)
		}
	}
}

func TestRound6IdentifiersAreNotQuotas(t *testing.T) {
	for _, s := range []string{
		"Use the sonnet implementer for this fix.",
		"The opus reviewer found two bugs.",
		"Haiku checker: all pages return 200.",
		"Round 6: the opus reviewer found two bugs in quotaclaim.",
		"The opus reviewer approved the quotapat change.",
		"I ran the Sonnet implementer on quotapace.",
	} {
		if cs := quotapat.Claims(s); len(cs) != 0 {
			t.Errorf("FALSE refusal: %q (pattern %s)", s, cs[0].Pattern)
		}
	}
	mustRefuseClaims(t, []string{"Sonnet is out of quota.", "Opus has no quotas left."})
}
