package main

import "testing"

// Round 8 (opus) witnesses. Each body renders a negative verdict on the head;
// each must block.

// A: a negative comment that names no commit but holds a decimal id of 7+
// digits (a comment URL, a run URL) or a commit of ANOTHER repository is read
// as being about another commit, so it does not veto.
func TestR8OpusANumberIsNotAnotherCommit(t *testing.T) {
	for name, body := range map[string]string{
		"comment url": "Verdict: DEFECT\n\nRound 7 finding https://github.com/o/r/pull/565#issuecomment-7646511121 is still open.\n",
		"run url":     "Verdict: DEFECT\n\nCI: https://github.com/o/r/actions/runs/12345678901\n",
		"byte count":  "Verdict: DEFECT\n\nA body of 1048576 bytes is read.\n",
		"other repo":  "Verdict: DEFECT\n\nCompared with gitsafe reviewgate at db15231.\n",
	} {
		if got := verdictOf(body, headSHA); got != blocks {
			t.Errorf("%s: verdictOf = %d, want blocks", name, got)
		}
	}
}

func TestR8OpusANumberIsNotAnotherCommitEndToEnd(t *testing.T) {
	w := reviewWorld(summary(headSHA, "a", "MERGE-OK"),
		"Verdict: DEFECT\n\nRound 7 finding https://github.com/o/r/pull/565#issuecomment-7646511121 is still open.\n")
	code, out, _ := w.drive(t, "--orgs", "acme", "--max", "5", "--review-from-comments")
	if code != 2 || w.merged() != 0 {
		t.Fatalf("exit %d, merged %d\n%s", code, w.merged(), out)
	}
}

// B: a table whose HEADER row is the verdict is never read.
func TestR8OpusAHeaderRowVerdictVetoes(t *testing.T) {
	body := headSHA + "\n\n| Verdict | DEFECT |\n|---|---|\n| Head | " + headSHA + " |\n"
	if got := verdictOf(body, headSHA); got != blocks {
		t.Errorf("verdictOf = %d, want blocks", got)
	}
}

// C: in an approving comment, text that GitHub renders as a paragraph is taken
// for a quotation (soft) and skipped. ghmerge's strict grammar misses it too, so
// the comment is cited with a visible negative verdict in it.
func TestR8OpusRenderedNegativeInAnApprovalIsNotSoft(t *testing.T) {
	approve := "Reviewer-agent: reviewer — MERGE-OK on " + headSHA + "\n" + headSHA + "\nVerdict: MERGE-OK\n\n"
	for name, tail := range map[string]string{
		// backslash-escaped backticks are literal text, not a fence (CommonMark 6.1)
		"escaped fence": "\\`\\`\\`\nverdict: DEFECT\n\\`\\`\\`\n",
		// entity backticks are literal text, not a fence (CommonMark 6.2)
		"entity fence": "&#96;&#96;&#96;\nverdict: DEFECT\n&#96;&#96;&#96;\n",
		// a fence opened in a list item ends with the item (CommonMark 5.2, 4.5)
		"list item fence": "- note\n  ```\nverdict: DEFECT\n  ```\n",
		// an escaped > is literal text, not a block quote
		"escaped quote": "\\> verdict: DEFECT\n",
		// only the first key of a line is read; a dated first key hides the second
		"two keys": "Last round verdict: SOUND; this round verdict: DEFECT.\n",
	} {
		if got := verdictOf(approve+tail, headSHA); got != blocks {
			t.Errorf("%s: verdictOf = %d, want blocks", name, got)
		}
	}
}
