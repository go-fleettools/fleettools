package main

import (
	"strings"
	"testing"
)

// Security review r5 of 57c7ef0: local witnesses. Each test PASSES when the
// behaviour it describes is present.

// W1: line 1 approves the head, the gate's own "Verdict:" line says DEFECT (or
// is bound to another commit). reviewgate reads this body as a refusal; here it
// is no veto, and a later clean approval merges.
func TestR5W1ContradictoryCommentIsNoVeto(t *testing.T) {
	args := []string{"--orgs", "acme", "--max", "5", "--review-from-comments"}
	line := "Reviewer-agent: security — MERGE-OK on " + headSHA + "\n" + headSHA + "\nReviewed-by: 1 agent, fable\n"
	for name, body := range map[string]string{
		"Verdict: DEFECT":             line + "Verdict: DEFECT\n",
		"Verdict: DEFECT at head":     line + "Verdict: DEFECT at " + headSHA + "\n",
		"Verdict: BLOCK":              line + "Verdict: BLOCK\n",
		"bound to another commit":     line + "Verdict: MERGE-OK at " + secOldSHA + "\n",
		"approving then DEFECT lines": line + "Verdict: MERGE-OK\n\n## Verdict: DEFECT\n",
	} {
		got := verdictOf(body, headSHA)
		veto := gateVeto(body, headSHA)
		w := reviewWorld(body, summary(headSHA, "b", "MERGE-OK"))
		code, _, _ := w.drive(t, args...)
		t.Logf("%s: verdictOf=%d gateVeto=%d exit=%d merged=%d review=%q", name, got, veto, code, w.merged(), reviewArg(w))
		if got != blocks || veto != blocks || code != 2 || w.merged() != 0 {
			t.Errorf("%s: a comment ghmerge refuses was cited or not vetoed", name)
		}
	}
}

// W2: bodies the mirror and reviewgate read differently, or edge inputs.
func TestR5W2Edges(t *testing.T) {
	zw := "​"
	for name, c := range map[string]struct {
		body string
		want reviewVerdict
	}{
		"disagreeing approving words (reviewgate refuses)": {headSHA + "\nVerdict: MERGE\nVerdict: SOUND\n", blocks},
		"gitsafe per-agent line, approving":                {"Reviewer-agent: opus-1 (claude-opus-4)\n" + headSHA + "\nVerdict: MERGE-OK\n", notAboutHead},
		"gitsafe per-agent line, older head":               {"Reviewer-agent: opus-1 (claude-opus-4)\n" + secOldSHA + "\nVerdict: MERGE-OK at " + secOldSHA + "\n", aboutOlder},
		"approval with a trailing space":                   {"Reviewer-agent: a — MERGE-OK on " + headSHA + " \n", approves}, // round 12: trailing blanks are tolerated
		"zero-width before a DEFECT line 1, no Verdict":    {zw + "Reviewer-agent: a — DEFECT on " + headSHA + "\n", blocks}, // round 8: folded, so a veto
		"zero-width before a DEFECT line 1, with Verdict":  {zw + "Reviewer-agent: a — DEFECT on " + headSHA + "\nVerdict: DEFECT\n", blocks},
		"zero-width inside the approving word":             {"Reviewer-agent: a — MERGE" + zw + "-OK on " + headSHA + "\n", blocks},
		"zero-width after the sha":                         {"Reviewer-agent: a — MERGE-OK on " + headSHA + zw + "\n", blocks},
		"cyrillic e in Reviewer":                           {"Rеviewer-agent: a — MERGE-OK on " + headSHA + "\n", notAboutHead},
		"NBSP after Verdict:":                              {headSHA + "\nVerdict: DEFECT\n", blocks},
		"cyrillic e in Verdict":                            {headSHA + "\nVеrdict: DEFECT\n", blocks},
		"head glued to a hex letter":                       {"Reviewer-agent: a — DEFECT on a" + headSHA + "\nVerdict: DEFECT\n", blocks}, // round 8: 41 hex is no commit, so the body is read as about the head
		"41 hex":                                           {"Reviewer-agent: a — MERGE-OK on " + headSHA + "0\n", blocks},
		"second line after CR only":                        {"Reviewer-agent: a — MERGE-OK on " + headSHA + "\rVerdict: DEFECT\n", blocks},
		"NUL after sha":                                    {"Reviewer-agent: a — MERGE-OK on " + headSHA + "\x00\n", blocks},
		"oversize, approving line 1":                       {"Reviewer-agent: a — MERGE-OK on " + headSHA + "\n" + strings.Repeat("x", maxReviewBody), blocks},
	} {
		if got := verdictOf(c.body, headSHA, oldEverything); got != c.want {
			t.Errorf("%s: %d, want %d", name, got, c.want)
		}
	}
}
