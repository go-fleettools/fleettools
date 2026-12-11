package main

import "testing"

// R7 (opus), probes for false vetoes. An ordinary approving re-review of the
// head that QUOTES the previous round's verdict on an older commit. reviewgate
// reads neither a block quote nor a table cell as a Verdict line, so ghmerge
// accepts these bodies; the loose veto reading must not block them.
func TestR7OpusAReReviewQuotingAnOlderDefectIsNoVeto(t *testing.T) {
	for name, body := range map[string]string{
		"block quote": summary(headSHA, "1 agent, opus", "MERGE-OK") +
			"\nRound 5 said:\n> Verdict: DEFECT at " + secOldSHA + "\nThat is fixed.\n",
		"table row": summary(headSHA, "1 agent, opus", "MERGE-OK") +
			"\n| round | verdict |\n|---|---|\n| 5 | Verdict: DEFECT |\n",
		"prose key": summary(headSHA, "1 agent, opus", "MERGE-OK") +
			"\nverdict: the round-5 finding is gone\n",
	} {
		if got := verdictOf(body, headSHA); got != approves {
			t.Errorf("%s: verdictOf = %d, want approves (%d)", name, got, approves)
		}
	}
}

// R7 (opus). The loose reading never approves: bodies that only the loose
// reading would read as approving stay notAboutHead.
func TestR7OpusTheLooseReadingNeverApproves(t *testing.T) {
	for _, body := range []string{
		headSHA + "\n> Verdict: MERGE-OK\n",
		headSHA + "\nverdict : merge-ok at " + headSHA + "\n",
		"<!-- Reviewer-agent: r — MERGE-OK on " + headSHA + " -->\n| Verdict: MERGE-OK |\n",
		"reviewer-agent: r — MERGE-OK on " + headSHA + "\nVerdict: MERGE-OK\n",
	} {
		if got := verdictOf(body, headSHA); got == approves {
			t.Errorf("%q approves", body)
		}
	}
}
