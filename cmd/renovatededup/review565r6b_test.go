package main

import "testing"

// The veto reads a body as GitHub renders it; the approval keeps the exact key.
func TestTheVetoReadsEveryRenderedShapeOfAVerdictLine(t *testing.T) {
	for name, body := range map[string]string{
		"upper case key":        headSHA + "\nVERDICT: DEFECT\n",
		"lower case key":        headSHA + "\nverdict: DEFECT\n",
		"mixed case key":        headSHA + "\nVeRdIcT: DEFECT\n",
		"space before colon":    headSHA + "\nVerdict : DEFECT\n",
		"tab before colon":      headSHA + "\nVerdict\t: DEFECT\n",
		"table cell":            headSHA + "\n| Verdict: DEFECT |\n",
		"table cell, second":    headSHA + "\n| Check | Verdict: DEFECT |\n",
		"table cell, no pipes":  headSHA + "\nx | Verdict: DEFECT\n",
		"block quote":           headSHA + "\n> Verdict: DEFECT\n",
		"CR-only line break":    headSHA + "\rVerdict: DEFECT\r",
		"CRLF line break":       headSHA + "\r\nVerdict: DEFECT\r\n",
		"lower-case word":       headSHA + "\nverdict: defect\n",
		"inside a real comment": headSHA + "\n<!-- Verdict: DEFECT -->\n",
		"marker in a code span": headSHA + "\nThe parser cuts at `<!--`.\n\nVerdict: DEFECT\n",
		"marker in prose":       headSHA + "\nA body holding <!-- is cut there.\n\nVerdict: DEFECT\n",
		"pair in code spans":    headSHA + "\nIt strips `<!--` up to\n\nVerdict: DEFECT\n\nthe next `-->` first.\n",
	} {
		if got := verdictOf(body, headSHA); got != blocks {
			t.Errorf("%s: verdictOf = %d, want blocks", name, got)
		}
		if got := gateVeto(body, headSHA); got != blocks {
			t.Errorf("%s: gateVeto = %d, want blocks", name, got)
		}
	}
}

// The wider reading only vetoes: an approving word in any shape is no veto, and
// the strict reading is untouched (approving words that disagree still block, a
// comment span still hides a verdict from the strict reading).
func TestTheLooseReadingNeverApprovesAndNeverWidensTheApproval(t *testing.T) {
	for name, body := range map[string]string{
		"lower-case key, approving":  headSHA + "\nverdict: MERGE-OK\n",
		"lower-case word, approving": headSHA + "\nverdict: merge-ok\n",
		"table cell, approving":      headSHA + "\n| Verdict: MERGE-OK |\n",
		"bound to the head":          headSHA + "\nverdict: merge-ok at " + headSHA + "\n",
		"loose words that disagree":  headSHA + "\nverdict: MERGE\nverdict: SOUND\n",
		"no verdict key":             headSHA + "\nVerdictive: DEFECT\n",
		"a defect bound to another":  headSHA + "\nverdict: DEFECT at " + secOldSHA + "\n",
		"bound to another":           headSHA + "\nverdict: MERGE-OK at " + secOldSHA + "\n",
	} {
		// Round 8: the word "verdict" anywhere but on an exact approving machine
		// line vetoes, whatever its value says and wherever it is bound.
		if got := gateVeto(body, headSHA); got != blocks {
			t.Errorf("%s: gateVeto = %d, want blocks", name, got)
		}
	}
	// Round 8: a value that is not exactly an approving word is a veto, prose included.
	if got := gateVeto(headSHA+"\nverdict: the round-5 finding is gone\n", headSHA); got != blocks {
		t.Errorf("prose after the key: %d, want blocks", got)
	}
	if got := gateVeto(headSHA+"\nVerdict: MERGE\nVerdict: SOUND\n", headSHA); got != blocks {
		t.Errorf("strict disagreement: %d, want blocks", got)
	}
	if got := verdictRests(headSHA + "\nverdict: DEFECT\n"); len(got) != 0 {
		t.Errorf("the strict reading took a lower-case key: %q", got)
	}
	if got := verdictRests(headSHA + "\n<!-- Verdict: DEFECT -->\n"); len(got) != 0 {
		t.Errorf("the strict reading took a verdict inside a comment: %q", got)
	}
	if got := verdictRests(headSHA + "\n| Verdict: DEFECT |\n"); len(got) != 0 {
		t.Errorf("the strict reading took a table cell: %q", got)
	}
}

// The two readings are unioned: a verdict that only the comment-stripping one
// sees (a comment glued before the key) still vetoes, bound or not.
func TestTheStrictReadingStillVetoesWhatTheLooseOneMisses(t *testing.T) {
	for name, body := range map[string]string{
		"comment glued before the key": headSHA + "\n<!-- note -->Verdict: DEFECT\n",
		"bound to another commit":      headSHA + "\n<!-- note -->Verdict: MERGE-OK at " + secOldSHA + "\n",
	} {
		if got := gateVeto(body, headSHA); got != blocks {
			t.Errorf("%s: gateVeto = %d, want blocks", name, got)
		}
	}
}

// The veto fails closed: a verdict in a closed fence vetoes a comment that does
// not approve; an approving re-review may quote it (unless it is bound to the head).
func TestAFencedVerdictVetoesUnlessTheCommentApproves(t *testing.T) {
	body := headSHA + "\n```\nverdict: DEFECT\n```\n"
	if got := gateVeto(body, headSHA); got != blocks {
		t.Errorf("fenced: %d, want blocks", got)
	}
	approving := summary(headSHA, "1 agent, opus", "MERGE-OK")
	// Round 8: an approving re-review may not quote it either.
	if got := verdictOf(approving+"\n```\nverdict: DEFECT\n```\n", headSHA); got != blocks {
		t.Errorf("fenced quote in an approval: %d, want blocks", got)
	}
	if got := verdictOf(approving+"\n```\nverdict: DEFECT at "+headSHA+"\n```\n", headSHA); got != blocks {
		t.Errorf("fenced verdict bound to the head: %d, want blocks", got)
	}
	if got := verdictOf(approving+"\n```\nverdict: DEFECT\n", headSHA); got != blocks {
		t.Errorf("unclosed fence hides nothing: %d, want blocks", got)
	}
}
