package main

import "testing"

// R6 (opus), probe. isAgentLine's token alphabet allows ':', so a line 1 that
// names the head inside the "model" part parses as gitsafe's identity line and
// stops vetoing (before r5 a Reviewer-agent line naming the head vetoed).
func TestR6OpusAnAgentLineNamingTheHeadStillVetoes(t *testing.T) {
	body := "Reviewer-agent: reviewer (DEFECT:" + headSHA + ")\n"
	if got := verdictOf(body, headSHA); got != blocks {
		t.Errorf("verdictOf = %d, want blocks (%d)", got, blocks)
	}
}

// R6 (opus). The fleet's agent shape with a DEFECT below it vetoes.
func TestR6OpusAnAgentLineWithADefectVetoes(t *testing.T) {
	body := "Reviewer-agent: reviewer (opus)\n" + headSHA + "\nVerdict: DEFECT\n"
	if got := verdictOf(body, headSHA); got != blocks {
		t.Errorf("verdictOf = %d, want blocks (%d)", got, blocks)
	}
}
