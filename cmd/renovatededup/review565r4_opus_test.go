package main

import "testing"

// Round 4 (opus): gate-format DEFECTs that gitsafe reviewgate reads as DEFECT
// (it strips emphasis and list/heading markers, trims trailing blanks, and finds
// the SHA anywhere as a hex run) must veto here too.
func TestR4AGateFormatSpellingsGitsafeReadsAsDefectVeto(t *testing.T) {
	for name, body := range map[string]string{
		"bold Verdict":               headSHA + "\n**Verdict:** DEFECT\n",
		"list Verdict":               headSHA + "\n- Verdict: DEFECT\n",
		"sha with trailing blanks":   headSHA + "  \nVerdict: DEFECT\n",
		"sha in a code span":         "`" + headSHA + "`\nVerdict: DEFECT\n",
		"leading blank line":         "\nReviewer-agent: reviewer — DEFECT on " + headSHA + "\n",
		"leading space":              " Reviewer-agent: reviewer — DEFECT on " + headSHA + "\n",
		"byte-order mark":            "\xef\xbb\xbfReviewer-agent: reviewer — DEFECT on " + headSHA + "\n",
		"heading Verdict":            headSHA + "\n## Verdict: DEFECT\n",
	} {
		if got := verdictOf(body, headSHA); got != blocks {
			t.Errorf("%s: %d, want blocks (%d)", name, got, blocks)
		}
	}
}

// A gate-format approval bound to the head (gitsafe: `Verdict: MERGE-OK at <sha>`)
// is an approval to ghmerge; here it must not veto.
func TestR4BBoundApprovalIsNotAVeto(t *testing.T) {
	body := headSHA + "\nVerdict: MERGE-OK at " + headSHA + "\n"
	if got := verdictOf(body, headSHA); got == blocks {
		t.Errorf("bound MERGE-OK on the head vetoes it")
	}
}

// End to end: a bold gate-format DEFECT beside a Reviewer-agent MERGE-OK.
func TestR4CBoldGateDefectEndToEnd(t *testing.T) {
	args := []string{"--orgs", "acme", "--max", "5", "--review-from-comments"}
	w := reviewWorld(summary(headSHA, "a", "MERGE-OK"), headSHA+"\n**Verdict:** DEFECT\nReviewed-by: 1 agent, fable\n")
	if code, _, _ := w.drive(t, args...); w.merged() != 0 {
		t.Errorf("bold DEFECT after MERGE-OK: exit %d, merged %d", code, w.merged())
	}
}
