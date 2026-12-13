package main

import (
	"os"
	"strings"
	"testing"
)

// Every item of the closed list has a probe that vetoes, so --help, the README
// and the code stay in step.
var r11Probes = []string{
	"verdict", "defect", "blocked", "rejected", "refused", "do not merge", "don't merge",
	"hold off merging", "holding off", "NACK", "not approved", "not yet sound", "not ready",
	"not yet ok", "unsound", "needs fix", "need a change", "needs work", "changes requested",
	"requested changes", "request changes", "no-go", "nogo", "failed", "fails", "broken", "unsafe",
}

func TestR11EveryListedWordVetoes(t *testing.T) {
	for _, p := range r11Probes {
		body := "Reviewer-agent: opus — MERGE-OK on " + r11Head + "\nlooks " + p + " to me\n"
		if got := verdictOf(body, r11Head); got != blocks {
			t.Errorf("%q: got %d, want blocks", p, got)
		}
	}
}

func TestR11FoldedSpellingsVeto(t *testing.T) {
	for _, line := range []string{
		"Don’t merge",
		"Don‘t merge",
		"Donʼt merge",
		"Do **not** merge",
		"Do __not__ merge",
		"do ~~not~~ merge",
		"do `not` merge",
		"hold off merging " + r11Head,
		"Holding off",
		"Nack",
		"NACK on " + r11Head,
		"> Ver*dict*: CHANGES",
		"Ver_dict_: CHANGES",
	} {
		if !negativeVeto(line + "\n") {
			t.Errorf("%q does not veto", line)
		}
		body := "Reviewer-agent: opus — MERGE-OK on " + r11Head + "\n" + line + "\n"
		if got := verdictOf(body, r11Head); got != blocks {
			t.Errorf("%q beside an approval: got %d, want blocks", line, got)
		}
	}
}

func TestR11HarmlessMarkupStillApproves(t *testing.T) {
	body := "Reviewer-agent: opus — MERGE-OK on " + r11Head + "\nVerdict: MERGE-OK\nChecked **all** the snake_case names and ~~nothing~~ else.\n"
	if got := verdictOf(body, r11Head); got != approves {
		t.Errorf("got %d, want approves", got)
	}
}

// The --help text and the README name the closed list and carry no round-7 claim.
func TestR11DocsPinnedToTheRule(t *testing.T) {
	readme, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	stale := []string{
		"quoted older round", "7 or more hex digits", "Nothing after line 1 is read",
		"nothing else in such a body is read", "any upper-case word", "is no veto",
	}
	for name, doc := range map[string]string{"--help": mergeLongHelp, "README": string(readme)} {
		if !strings.Contains(doc, negativeListText) {
			t.Errorf("%s does not name the list: %q", name, negativeListText)
		}
		for _, s := range stale {
			if strings.Contains(doc, s) {
				t.Errorf("%s still says %q", name, s)
			}
		}
	}
}
