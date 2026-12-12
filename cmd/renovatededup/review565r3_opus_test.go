package main

import "testing"

// Round-3 adversarial review of PR 565 (head 5ff8e93).

var r3OpusArgs = []string{"--orgs", "acme", "--max", "5", "--review-from-comments"}

// R3-1. The merge gate's own comment format (gitsafe#202, read by ghmerge and
// ghrelease) begins with the 40-hex head SHA alone on line 1, then
// "Verdict: <V>", then "Reviewed-by:". A DEFECT the account posts in THAT
// format on the head used to veto (52c1ab0: the SHA line plus a negative
// Verdict line blocked); it is now notAboutHead, so an earlier approval in the
// Reviewer-agent format merges. ghmerge reads only the cited comment, so the
// DEFECT is never read by anyone.
func TestR3AMergeGateFormatDefectOnTheHeadVetoes(t *testing.T) {
	gate := headSHA + "\nVerdict: DEFECT\nReviewed-by: 1 agent, fable\n\n1. HIGH: ...\n"
	if got := verdictOf(gate, headSHA); got != blocks {
		t.Errorf("merge-gate-format DEFECT on the head: %d, want blocks", got)
	}
	w := reviewWorld(summary(headSHA, "a", "MERGE-OK"), gate)
	code, out, _ := w.drive(t, r3OpusArgs...)
	if code != 2 || w.merged() != 0 {
		t.Fatalf("a DEFECT on the head in the merge-gate format did not veto: exit %d, merged %d\n%s", code, w.merged(), out)
	}
}

// R3-2. A malformed Reviewer-agent line that abbreviates the head to 4-6 hex
// vetoes on its own ("4-hex DEFECT", "no sha"), but stops vetoing as soon as
// the line also mentions any other 7+ hex run (the previous head, typically).
func TestR3AShortAbbreviationBesideAnotherHexRunStillVetoes(t *testing.T) {
	line := "Reviewer-agent: opus — DEFECT on " + headSHA[:6] + " (was " + secOldSHA[:7] + ")\n"
	if got := verdictOf(line, headSHA); got != blocks {
		t.Errorf("%q: %d, want blocks", line, got)
	}
}
