package main

import (
	"strings"
	"testing"
)

// A later non-approving verdict on the SAME head, by the same account, must
// veto an earlier MERGE-OK: the fleet's reviewers (reviewer, security, ...)
// all post with the one token, so "latest MERGE-OK wins" lets the second
// reviewer's DEFECT be ignored and the first reviewer's approval be merged.
func TestOpus565ALaterDefectOnTheSameHeadVetoesAnEarlierMergeOK(t *testing.T) {
	for _, v := range []string{"DEFECT", "CHANGES"} {
		w := reviewWorld(summary(headSHA, "1 agent, opus", "MERGE-OK"), summary(headSHA, "1 agent, fable", v))
		code, out, _ := w.drive(t, "--orgs", "acme", "--max", "5", "--review-from-comments")
		if w.merged() != 0 || code != 2 {
			t.Errorf("later %s ignored: exit %d, merged %d, ghmerge --review %q\n%s", v, code, w.merged(), reviewArg(w), out)
		}
	}
}

// --help says the head SHA must be "on its own line"; the code accepts it as a
// token anywhere, so a MERGE-OK about an OLDER head that merely mentions the
// current head in prose is passed to ghmerge as an approval of the current head.
func TestOpus565AStaleApprovalThatMentionsTheNewHeadIsNotAnApproval(t *testing.T) {
	old := "fedcba9876543210fedcba9876543210fedcba98"
	body := old + "\nReviewed-by: 1 agent, opus\nVerdict: MERGE-OK\n" +
		"Note: the branch moved to " + headSHA + " after this review; that head is NOT reviewed.\n"
	w := reviewWorld(body)
	code, out, _ := w.drive(t, "--orgs", "acme", "--max", "5", "--review-from-comments")
	if w.merged() != 0 || code != 2 || !strings.Contains(out, "acme/a#7  NO-REVIEW") {
		t.Fatalf("stale approval accepted: exit %d, merged %d, review %q\n%s", code, w.merged(), reviewArg(w), out)
	}
}

// The run exits 2 for a NO-REVIEW, but the summary line does not count them:
// "0 merged, 0 pending, ..., 0 unread, 0 skipped" with exit 2 and no reason.
func TestOpus565TheSummaryCountsNoReview(t *testing.T) {
	w := reviewWorld()
	code, out, _ := w.drive(t, "--orgs", "acme", "--max", "5", "--review-from-comments")
	if code != 2 || !strings.Contains(out, "no review") {
		t.Fatalf("summary does not count NO-REVIEW: exit %d\n%s", code, out)
	}
}
