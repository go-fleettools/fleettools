package main

import (
	"strings"
	"testing"
)

// The merge gate's own comment format (gitsafe#202): the head alone on a line,
// then "Verdict: <WORD>". It can only veto.
func TestTheMergeGateFormatCanOnlyVeto(t *testing.T) {
	for name, c := range map[string]struct {
		body string
		want reviewVerdict
	}{
		"DEFECT after the sha on line 1":     {headSHA + "\nVerdict: DEFECT\nReviewed-by: a\n", blocks},
		"DEFECT, the sha on line 2":          {"Verdict: DEFECT\n" + headSHA + "\n", blocks},
		"DEFECT with CRLF endings":           {headSHA + "\r\nVerdict: DEFECT\r\n", blocks},
		"any word that does not approve":     {headSHA + "\nVerdict: CHANGES\n", blocks},
		"an empty word":                      {headSHA + "\nVerdict:\n", blocks},
		"one negative among approving lines": {headSHA + "\nVerdict: MERGE-OK\nVerdict: DEFECT\n", blocks},
		"an upper-case sha":                  {strings.ToUpper(headSHA) + "\nVerdict: DEFECT\n", blocks},
		"approving never approves":           {headSHA + "\nVerdict: MERGE-OK\nReviewed-by: a\n", notAboutHead},
		"another commit":                     {secOldSHA + "\nVerdict: DEFECT\n", notAboutHead},
		"the sha in prose, as ghmerge reads": {"head " + headSHA + "\nVerdict: DEFECT\n", blocks},
		"no verdict line":                    {headSHA + "\nReviewed-by: a\n", notAboutHead},
		// Round 8 decision: a verdict that names no commit at all (or only an
		// abbreviation of fewer than 7 digits of the head) is read as about the head.
		"a Verdict line without the sha":       {"Verdict: DEFECT\n", blocks},
		"an approving first line, then DEFECT": {"Reviewer-agent: r — MERGE-OK on " + headSHA + "\nVerdict: DEFECT\n", blocks},
		"an approving first line, clean gate":  {"Reviewer-agent: r — MERGE-OK on " + headSHA + "\n" + headSHA + "\nVerdict: MERGE-OK\n", approves},
		"approving words that disagree":        {"Reviewer-agent: r — MERGE-OK on " + headSHA + "\nVerdict: MERGE\nVerdict: SOUND\n", blocks},
		"approving words that agree":           {"Reviewer-agent: r — MERGE-OK on " + headSHA + "\nVerdict: SOUND\n\n**Verdict:** SOUND\n", blocks}, // round 8: only the exact machine line holds the word
		"the per-agent line, no commit":        {"Reviewer-agent: opus-1 (claude-opus-4)\n", notAboutHead},
		"the per-agent line, DEFECT below":     {"Reviewer-agent: opus-1 (claude-opus-4)\n" + headSHA + "\nVerdict: DEFECT\n", blocks},
		"a per-agent line with a bad model":    {"Reviewer-agent: opus-1 (m 1)\n", blocks},
	} {
		if got := verdictOf(c.body, headSHA, oldEverything); got != c.want {
			t.Errorf("%s: %d, want %d", name, got, c.want)
		}
	}
	// A body over the bound that carries the head on a line is a veto.
	big := headSHA + "\n" + strings.Repeat("x", maxReviewBody)
	if got := verdictOf(big, headSHA); got != blocks {
		t.Errorf("oversize gate-format body: %d, want blocks", got)
	}
	if got := verdictOf(strings.Repeat("x", maxReviewBody+1), headSHA); got != notAboutHead {
		t.Errorf("oversize body without the head: %d, want notAboutHead", got)
	}
}

// End to end, in either order, and only for the token's own account.
func TestAMergeGateDefectVetoesInEitherOrderAndOnlyFromTheAccount(t *testing.T) {
	args := []string{"--orgs", "acme", "--max", "5", "--review-from-comments"}
	gate := headSHA + "\nVerdict: DEFECT\nReviewed-by: 1 agent, fable\n"
	w := reviewWorld(gate, summary(headSHA, "a", "MERGE-OK"))
	if code, _, _ := w.drive(t, args...); code != 2 || w.merged() != 0 {
		t.Errorf("DEFECT first: exit %d, merged %d", code, w.merged())
	}
	w = reviewWorld(summary(headSHA, "a", "MERGE-OK"), gate)
	w.commentAuthors = map[int]string{1: "stranger"}
	if code, out, _ := w.drive(t, args...); code != 0 || reviewArg(w) != "https://x/c/0" {
		t.Errorf("a stranger's gate-format DEFECT: exit %d, review %q\n%s", code, reviewArg(w), out)
	}
	w = reviewWorld(summary(headSHA, "a", "MERGE-OK"), gate)
	w.commentEdits = map[int]string{1: "t1"}
	if code, _, _ := w.drive(t, args...); code != 2 || w.merged() != 0 {
		t.Errorf("edited gate-format DEFECT: exit %d, merged %d", code, w.merged())
	}
	w = reviewWorld(summary(headSHA, "a", "MERGE-OK"))
	w.prReviews = []map[string]any{fakeReview("me", "COMMENTED", headSHA, gate)}
	if code, _, _ := w.drive(t, args...); code != 2 || w.merged() != 0 {
		t.Errorf("gate-format DEFECT in a review: exit %d, merged %d", code, w.merged())
	}
}

// A head that is not 40 hex (an unread or truncated PR head) is judged against
// nothing: no body can veto or approve it.
func TestAHeadThatIsNotFortyHexMatchesNothing(t *testing.T) {
	for _, head := range []string{"", "zzzz", headSHA[:12], headSHA + "0", strings.Repeat("g", 40)} {
		for _, body := range []string{
			head + "\nVerdict: DEFECT\n",
			"Reviewer-agent: opus — DEFECT on " + head,
			"Reviewer-agent: opus — MERGE-OK on " + head,
			"Reviewer-agent: opus — DEFECT",
		} {
			if got := verdictOf(body, head); got != notAboutHead {
				t.Errorf("head %q, body %q: %d, want notAboutHead", head, body, got)
			}
		}
	}
}

// A malformed line that abbreviates the head to 4-6 hex still vetoes beside
// another long hex run; a line naming only another commit does not.
func TestAnAbbreviatedHeadBesideAnotherCommitVetoes(t *testing.T) {
	for name, c := range map[string]struct {
		line string
		want reviewVerdict
	}{
		"4 hex beside another commit": {"Reviewer-agent: opus — DEFECT on " + headSHA[:4] + " (was " + secOldSHA[:7] + ")", blocks},
		"5 hex beside another commit": {"Reviewer-agent: opus — DEFECT on " + headSHA[:5] + " (was " + secOldSHA[:7] + ")", blocks},
		"6 hex beside another commit": {"Reviewer-agent: opus — DEFECT on " + headSHA[:6] + " (was " + secOldSHA[:7] + ")", blocks},
		"only another commit":         {"Reviewer-agent: opus — DEFECT on " + secOldSHA[:7] + " (old)", blocks}, // round 8: only a full 40-hex SHA is another commit
		"malformed, short unrelated":  {"Reviewer-agent: opus DEFECT on ffff", blocks},
		"well-formed, another short":  {"Reviewer-agent: opus — DEFECT on ffff", blocks}, // round 8: no 40-hex SHA names another commit
	} {
		if got := verdictOf(c.line, headSHA); got != c.want {
			t.Errorf("%s: %d, want %d", name, got, c.want)
		}
	}
}
