package main

import "testing"

// R5 (opus). A comment of the account whose line 1 approves the head but whose
// body also holds "Verdict: DEFECT" (bare, or bound to the head) is read by
// ghmerge (reviewgate.verdict) as a DEFECT on the head. Here line 1 decides
// and gateVeto never runs, so a LATER clean approval is cited and the PR merges.
func TestR5OpusADefectBehindAnApprovingLine1DoesNotMerge(t *testing.T) {
	args := []string{"--orgs", "acme", "--max", "5", "--review-from-comments"}
	for name, first := range map[string]string{
		"bare DEFECT":  "Reviewer-agent: reviewer — MERGE-OK on " + headSHA + "\n" + headSHA + "\nVerdict: DEFECT\n",
		"bound DEFECT": "Reviewer-agent: reviewer — MERGE-OK on " + headSHA + "\nVerdict: DEFECT at " + headSHA + "\n",
	} {
		w := reviewWorld(first, summary(headSHA, "a", "MERGE-OK"))
		if code, out, _ := w.drive(t, args...); code != 2 || w.merged() != 0 {
			t.Errorf("%s: merged (exit %d) past a comment ghmerge reads as DEFECT on the head\n%s", name, code, out)
		}
	}
}

// R5 (opus). The reviewer retracts its approval by APPENDING a DEFECT to it
// (edited, so updated_at moves). The edited comment is neither an approval nor
// a veto, so an earlier unedited approval of the same head is cited and merges.
func TestR5OpusAnApprovalEditedIntoADefectDoesNotMerge(t *testing.T) {
	retract := summary(headSHA, "a", "MERGE-OK") + "\nRetracted.\nVerdict: DEFECT\n"
	w := reviewWorld(summary(headSHA, "a", "MERGE-OK"), retract)
	w.commentEdits = map[int]string{1: "t1"}
	if code, out, _ := w.drive(t, "--orgs", "acme", "--max", "5", "--review-from-comments"); code != 2 || w.merged() != 0 {
		t.Errorf("merged (exit %d) past an approval edited into a DEFECT\n%s", code, out)
	}
}
