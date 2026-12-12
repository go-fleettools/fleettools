package main

import "testing"

// R7b (opus). Missed vetoes: a later, NON-approving comment of the account that
// names the head and renders a negative verdict. Each must block.
func TestR7bOpusRenderedNegativeVerdictsVeto(t *testing.T) {
	for name, body := range map[string]string{
		"emoji before word":        "Re-review of " + headSHA + "\n\nFinal verdict: ❌ DEFECT\n",
		"upper key, parenthesis":   "Re-review of " + headSHA + "\n\nVERDICT: (DEFECT)\n",
		"label, quoted word":       "Re-review of " + headSHA + "\n\nReview verdict: \"DEFECT\"\n",
		"lower key, red circle":    "Re-review of " + headSHA + "\n\n**verdict:** 🔴 BLOCK\n",
		"label, do not merge":      "Re-review of " + headSHA + "\n\nFinal verdict: Do not merge\n",
		"label, needs changes":     "Re-review of " + headSHA + "\n\nFinal verdict: Needs changes\n",
		"head named via entity":    "Re-review of 01234&#53;6789abcdef0123456789abcdef01234567\n\nVerdict: DEFECT\n",
		"head named via zwsp <7":   "Re-review of 01234​56789abcdef0123456789abcdef01234567\n\nVerdict: DEFECT\n",
		"head in fullwidth digits": "Re-review of ０１２３４５６789abcdef0123456789abcdef01234567\n\nVerdict: DEFECT\n",
	} {
		if got := verdictOf(body, headSHA); got != blocks {
			t.Errorf("%s: verdictOf = %d, want blocks (%d)", name, got, blocks)
		}
	}
}

// R7b (opus). An approving comment whose body renders a visible, unquoted,
// unfenced negative verdict must not be cited: the fold marks these "soft".
func TestR7bOpusApprovalWithVisibleNegativeVerdictBlocks(t *testing.T) {
	for name, body := range map[string]string{
		// "    ```" is an indented code block, not a fence opener (CommonMark
		// 4.5); the verdict below it renders as a paragraph.
		"indented pseudo-fence": summary(headSHA, "1 agent, opus", "MERGE-OK") +
			"\n    ```\n**verdict**: DEFECT\n```\n",
		// A pipe without a delimiter row is no table (GFM tables extension).
		"pipe without table": summary(headSHA, "1 agent, opus", "MERGE-OK") +
			"\nverdict: DEFECT, see run a|b\n",
	} {
		if got := verdictOf(body, headSHA); got != blocks {
			t.Errorf("%s: verdictOf = %d, want blocks (%d)", name, got, blocks)
		}
	}
}

// R7b (opus). False veto probe: an approving re-review that mentions the
// previous round's verdict in prose, unbound. Round 8 reversed it: a history
// word never un-vetoes, the word "verdict" does.
func TestR7bOpusApprovalMentioningPreviousRoundInProse(t *testing.T) {
	body := summary(headSHA, "1 agent, opus", "MERGE-OK") + "\nPrevious verdict: DEFECT (round 6), now fixed.\n"
	if got := verdictOf(body, headSHA); got != blocks {
		t.Errorf("verdictOf = %d, want blocks (%d)", got, blocks)
	}
}
