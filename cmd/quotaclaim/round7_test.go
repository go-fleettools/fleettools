package main

import (
	"fmt"
	"testing"

	"github.com/go-fleettools/fleettools/internal/quotapat"
)

// Round 7 of the review of #492: the claim test is lexical, per sentence. A
// model word and a cap word in one sentence is a claim; no clause split, no
// window, no subject filter when a model is named.

func TestRound7ModelAndCapInOneSentence(t *testing.T) {
	mustRefuseClaims(t, []string{
		"The implementer (Sonnet) hit its weekly limit during the GitHub merge.",
		"Sonnet, as expected, hit its weekly limit during the GitHub merge.",
		"Sonnet: weekly limit reached on the runner.",
		"Sonnet stopped and the weekly limit hit during the GitHub merge.",
		"Claude hit its weekly limit during the GitHub merge.",
		"Sonnet 4.5 hit its weekly limit during the GitHub merge.",
		"Opus 4.5 is at its weekly limit on the runner.",
		"The Sonnet implementer that I launched this morning for the long parser port stopped on its weekly limit during the GitHub merge.",
		"Sonnet a atteint sa limite hebdomadaire pendant le merge GitHub.",
		"Opus est à sa limite hebdomadaire sur le runner.",
		"Sonnet a atteint sa limite hebdomadaire avant le retry.",
		// a model word and a limit word: refused, a false refusal costs one probe
		"Use Opus for the review: its context limit is larger.",
		"The Opus reviewer kept to the 350-word limit",
		"Haiku's output limit is 8k",
	})
}

func TestRound7ModelLessKeepsOtherSubjects(t *testing.T) {
	mustRefuseClaims(t, []string{
		"You've hit your weekly limit.",
		"La limite hebdomadaire est atteinte.",
		"The agent stopped on the usage limit.",
	})
	for _, s := range []string{
		"The GitHub rate limit resets in 60 s.",
		"The release hit the weekly limit of the registry.",
		"Merged the release.",
	} {
		if cs := quotapat.Claims(s); len(cs) != 0 {
			t.Errorf("FALSE refusal: %q (%s)", s, cs[0].Pattern)
		}
	}
}

// TestRound7Fuzz: every model x cap spelling x frame is a claim.
func TestRound7Fuzz(t *testing.T) {
	models := []string{"Sonnet", "sonnet", "SONNET", "Opus", "opus", "Haiku", "Fable", "Claude", "Claude Sonnet", "claude-opus-4-5", "Sonnet 4.5"}
	caps := []string{
		"hit its weekly limit", "is at its weekly limit", "hit the rate limit", "is rate limited", "hit its usage limit",
		"is out of quota", "has no quota left", "returned a 429", "got 429", "hit its 5-hour limit", "is capped for the week",
		"hit its weekly cap", "a atteint sa limite hebdomadaire", "a atteint son plafond", "est épuisé",
		"a épuisé son quota", "est au plafond hebdomadaire", "est en limite de débit", "a renvoyé une 429",
	}
	frames := []string{"%s %s.", "%s %s during the GitHub merge.", "%s %s on the runner.", "%s %s before the retry.",
		"The implementer (%s) %s.", "As expected, %s %s.", "Bad news: %s %s.", "Hier, %s %s.", "%s %s pendant le merge GitHub."}
	n := 0
	for _, m := range models {
		for _, c := range caps {
			for _, f := range frames {
				s := fmt.Sprintf(f, m, c)
				n++
				if len(quotapat.Claims(s)) == 0 {
					t.Errorf("a real claim PASSED: %q", s)
				}
			}
		}
	}
	if n != 1881 {
		t.Errorf("fuzz size %d, want 1881", n)
	}
}
