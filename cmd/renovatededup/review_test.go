package main

import (
	"errors"
	"strings"
	"testing"
)

// summary is a verdict comment in the fleet's format: line 1 is what
// renovatededup reads; the SHA, Reviewed-by and Verdict lines are what ghmerge
// --review reads in the same body.
func summary(sha, by, verdict string) string {
	return "Reviewer-agent: reviewer — " + verdict + " on " + sha + "\n" + sha + "\nReviewed-by: " + by + "\nVerdict: " + verdict + "\n"
}

func reviewWorld(comments ...string) *mergeWorld {
	p := green("acme/a", 7)
	p.comments = comments
	return &mergeWorld{prs: []mergePR{p}}
}

func reviewArg(w *mergeWorld) string {
	for i, a := range w.lastGhmergeArgs {
		if a == "--review" && i+1 < len(w.lastGhmergeArgs) {
			return w.lastGhmergeArgs[i+1]
		}
	}
	return ""
}

func TestAnApprovingSummaryOfTheHeadIsPassedToGhmerge(t *testing.T) {
	w := reviewWorld("chatter", summary(headSHA, "agent opus", "MERGE-OK"))
	w.commentAuthors = map[int]string{0: "stranger"} // round 12: the account's own chatter vetoes
	code, out, errs := w.drive(t, "--orgs", "acme", "--max", "5", "--review-from-comments")
	if code != 0 || reviewArg(w) != "https://x/c/1" || !strings.Contains(out, "acme/a#7  MERGED") {
		t.Fatalf("exit %d, review %q\n%s\n%s", code, reviewArg(w), out, errs)
	}
}

// The latest comment that names the head decides. This test used to expect a
// trailing CHANGES to be ignored (approval c/1); that locked in the bug that a
// later DEFECT could not veto an earlier MERGE-OK.
func TestAnyNegativeVerdictOnTheHeadVetoes(t *testing.T) {
	args := []string{"--orgs", "acme", "--max", "5", "--review-from-comments"}
	w := reviewWorld(summary(headSHA, "a", "MERGE-OK"), summary(headSHA, "b", "MERGE-OK"))
	if code, out, _ := w.drive(t, args...); code != 0 || reviewArg(w) != "https://x/c/1" {
		t.Fatalf("latest approval: exit %d, review %q\n%s", code, reviewArg(w), out)
	}
	w = reviewWorld(summary(headSHA, "a", "MERGE-OK"), summary(headSHA, "b", "MERGE-OK"), summary(headSHA, "c", "CHANGES"))
	if code, out, _ := w.drive(t, args...); code != 2 || w.merged() != 0 || !strings.Contains(out, "NO-REVIEW") {
		t.Fatalf("trailing CHANGES: exit %d, merged %d\n%s", code, w.merged(), out)
	}
	// A DEFECT BEFORE the approval vetoes too: a defect is fixed by a new head.
	w = reviewWorld(summary(headSHA, "a", "DEFECT"), summary(headSHA, "b", "MERGE-OK"))
	if code, out, _ := w.drive(t, args...); code != 2 || w.merged() != 0 {
		t.Fatalf("approval after defect: exit %d, merged %d\n%s", code, w.merged(), out)
	}
	// Round 5b: the veto reads a "Verdict:" line even inside an HTML comment (the
	// approval never does): a verdict hidden in a comment is a refusal to cite,
	// because GitHub's own rendering of "<!--" is not reviewgate's.
	w = reviewWorld(summary(headSHA, "a", "MERGE-OK"), summary(headSHA, "b", "MERGE-OK")+"<!--\nVerdict: DEFECT\n-->\n")
	if code, _, _ := w.drive(t, args...); code != 2 || w.merged() != 0 {
		t.Fatalf("a verdict hidden in an HTML comment did not veto: exit %d, review %q", code, reviewArg(w))
	}
	// A comment that does not name the head neither approves nor vetoes.
	other := "fedcba9876543210fedcba9876543210fedcba98"
	w = reviewWorld(summary(headSHA, "a", "MERGE-OK"), summary(other, "b", "DEFECT"), "chatter")
	w.prCommitSHAs = []string{other} // round 11: "another commit" must be provably an older head
	w.commentAuthors = map[int]string{2: "stranger"}
	if code, out, _ := w.drive(t, args...); code != 0 || reviewArg(w) != "https://x/c/0" {
		t.Fatalf("other-head defect vetoed: exit %d, review %q\n%s", code, reviewArg(w), out)
	}
	// A stranger's later DEFECT cannot veto either (only the token's account counts).
	w = reviewWorld(summary(headSHA, "a", "MERGE-OK"), summary(headSHA, "b", "DEFECT"))
	w.commentAuthors = map[int]string{1: "stranger"}
	if code, out, _ := w.drive(t, args...); code != 0 || reviewArg(w) != "https://x/c/0" {
		t.Fatalf("stranger vetoed: exit %d, review %q\n%s", code, reviewArg(w), out)
	}
}

func TestOnlyTheFirstLineRawIsAVerdict(t *testing.T) {
	line := "Reviewer-agent: opus — MERGE-OK on " + headSHA
	for name, body := range map[string]string{
		"the old format, no line 1":  headSHA + "\nReviewed-by: a\nVerdict: MERGE-OK\n",
		"line 1 is on line 2":        "Thanks.\n" + line + "\n",
		"blank line first":           "\n" + line + "\n",
		"leading space":              " " + line + "\n",
		"leading BOM":                string(rune(0xFEFF)) + line + "\n",
		"quoted":                     "> " + line + "\n",
		"in a fence":                 "```\n" + line + "\n```\n",
		"in an HTML comment":         "<!--\n" + line + "\n-->\n",
		"indented code":              "    " + line + "\n",
		"prose mentioning the head":  "see " + headSHA + "\nReviewed-by: a\nVerdict: MERGE-OK\n",
		"head on a line of its own":  "hello\n" + headSHA + "\nVerdict: MERGE-OK\n",
		"lower-case prefix":          "reviewer-agent: opus — MERGE-OK on " + headSHA + "\n",
		"hyphen for the em dash":     "Reviewer-agent: opus - MERGE-OK on " + headSHA + "\n",
		"upper-case sha":             "Reviewer-agent: opus — MERGE-OK on " + strings.ToUpper(headSHA) + "\n",
		"abbreviated sha":            "Reviewer-agent: opus — MERGE-OK on " + headSHA[:12] + "\n",
		"another commit":             "Reviewer-agent: opus — MERGE-OK on " + secOldSHA + "\n",
		"the head as a second token": "Reviewer-agent: opus — MERGE-OK on " + secOldSHA + " " + headSHA + "\n",
	} {
		if isApproval(body, headSHA) {
			t.Errorf("%s: counted as an approval", name)
		}
	}
	for _, sep := range []string{"\n", "\r\n"} {
		if !isApproval(line+sep+"details", headSHA) {
			t.Errorf("line 1 ended by %q must count", sep)
		}
	}
	if !isApproval(line, headSHA) {
		t.Error("a body that is only line 1 must count")
	}
}

func TestSummariesThatDoNotApproveTheHeadAreNotReviews(t *testing.T) {
	old := "fedcba9876543210fedcba9876543210fedcba98"
	for name, body := range map[string]string{
		"old head":           summary(old, "a", "MERGE-OK"),
		"verdict changes":    summary(headSHA, "a", "CHANGES"),
		"prefix only":        summary(headSHA[:12], "a", "MERGE-OK"),
		"approval lookalike": summary(headSHA, "a", "MERGE-OK-ish"),
		"too big":            summary(headSHA, "a", "MERGE-OK") + strings.Repeat("x", maxReviewBody),
	} {
		w := reviewWorld(body)
		code, out, _ := w.drive(t, "--orgs", "acme", "--max", "5", "--review-from-comments")
		if code != 2 || w.merged() != 0 || !strings.Contains(out, "acme/a#7  NO-REVIEW") {
			t.Errorf("%s: exit %d, merged %d\n%s", name, code, w.merged(), out)
		}
	}
}

func TestOnlyTheTokensAccountCanApprove(t *testing.T) {
	// A stranger's perfect approval is ignored; with it alone the PR is NO-REVIEW.
	w := reviewWorld(summary(headSHA, "a", "MERGE-OK"))
	w.commentAuthors = map[int]string{0: "stranger"}
	code, out, _ := w.drive(t, "--orgs", "acme", "--max", "5", "--review-from-comments")
	if code != 2 || w.merged() != 0 || !strings.Contains(out, "acme/a#7  NO-REVIEW") {
		t.Fatalf("stranger approved: exit %d, merged %d\n%s", code, w.merged(), out)
	}
	// A stranger's LATER approval does not displace the account's own.
	w = reviewWorld(summary(headSHA, "a", "MERGE-OK"), summary(headSHA, "b", "MERGE-OK"))
	w.commentAuthors = map[int]string{1: "stranger"}
	if code, out, _ := w.drive(t, "--orgs", "acme", "--max", "5", "--review-from-comments"); code != 0 || reviewArg(w) != "https://x/c/0" {
		t.Fatalf("exit %d, review %q\n%s", code, reviewArg(w), out)
	}
	// Login comparison is case-insensitive, like GitHub's.
	w = reviewWorld(summary(headSHA, "a", "MERGE-OK"))
	w.commentAuthors = map[int]string{0: "ME"}
	if code, _, _ := w.drive(t, "--orgs", "acme", "--max", "5", "--review-from-comments"); code != 0 {
		t.Fatalf("case-different login rejected: exit %d", code)
	}
}

func TestIsApprovalBoundsTheBodyExactly(t *testing.T) {
	ok := summary(headSHA, "a", "MERGE-OK")
	pad := func(n int) string { return ok + strings.Repeat("x", n-len(ok)) }
	if !isApproval(pad(maxReviewBody), headSHA) {
		t.Error("a body of exactly maxReviewBody bytes must count")
	}
	if got := verdictOf(pad(maxReviewBody+1), headSHA); got != blocks {
		t.Errorf("a body over maxReviewBody bytes must veto, not be skipped: %d", got)
	}
	// GitHub's limit is 65536 characters, 262144 bytes of UTF-8 at most.
	if maxReviewBody != 4*65536 {
		t.Errorf("maxReviewBody = %d, want 4*65536", maxReviewBody)
	}
	// Over the bound the veto holds for a defect and for a defect whose line 1
	// is the only thing that names the head; a non-verdict body is just not one.
	if got := verdictOf("chatter"+strings.Repeat("x", maxReviewBody), headSHA); got != notAboutHead {
		t.Errorf("a long status comment is not a verdict: %d", got)
	}
}

func TestNoReviewSkipsOnlyThatPullRequestAndExitsNonZeroAfterTheRest(t *testing.T) {
	a, b := green("acme/a", 1), green("acme/b", 2)
	b.comments = []string{summary(headSHA, "x", "MERGE-OK")}
	w := &mergeWorld{prs: []mergePR{a, b}}
	code, out, _ := w.drive(t, "--orgs", "acme", "--max", "5", "--review-from-comments")
	if code != 2 || w.merged() != 1 || !strings.Contains(out, "acme/a#1  NO-REVIEW") || !strings.Contains(out, "acme/b#2  MERGED") {
		t.Fatalf("exit %d, merged %d\n%s", code, w.merged(), out)
	}
}

func TestUnreadCommentsAreUnreadNotNoReview(t *testing.T) {
	for name, c := range map[string]struct {
		set  func(*mergeWorld)
		want string
	}{
		"transport error": {func(w *mergeWorld) { w.commentsErr = errors.New("boom") }, "review comments: boom"},
		"HTTP 500":        {func(w *mergeWorld) { w.commentsStatus = 500 }, "review comments: GET comments: HTTP 500"},
	} {
		w := reviewWorld(summary(headSHA, "a", "MERGE-OK"))
		c.set(w)
		code, out, _ := w.drive(t, "--orgs", "acme", "--max", "5", "--review-from-comments")
		if code != 2 || w.merged() != 0 || !strings.Contains(out, "acme/a#7  UNREAD  "+c.want) {
			t.Errorf("%s: exit %d, merged %d\n%s", name, code, w.merged(), out)
		}
	}
}

func TestWithoutTheFlagGhmergeGetsNoReviewArgument(t *testing.T) {
	w := reviewWorld(summary(headSHA, "a", "MERGE-OK"))
	w.drive(t, "--orgs", "acme", "--max", "5")
	for _, a := range w.lastGhmergeArgs {
		if strings.HasPrefix(a, "--review") || a == "--no-review" {
			t.Fatalf("ghmerge was given %q", a)
		}
	}
}

// Round 12: an edited comment of the account vetoes, whatever it says now.
func TestAnEditedCommentOfTheAccountVetoesWhateverItSays(t *testing.T) {
	args := []string{"--orgs", "acme", "--max", "5", "--review-from-comments"}
	w := reviewWorld(summary(headSHA, "a", "MERGE-OK"))
	w.commentEdits = map[int]string{0: "t1"}
	if code, out, _ := w.drive(t, args...); code != 2 || w.merged() != 0 || !strings.Contains(out, "NO-REVIEW") {
		t.Fatalf("edited approval: exit %d, merged %d\n%s", code, w.merged(), out)
	}
	// An unedited approval beside an edited one does not take its place.
	w = reviewWorld(summary(headSHA, "a", "MERGE-OK"), summary(headSHA, "b", "MERGE-OK"))
	w.commentEdits = map[int]string{1: "t1"}
	if code, out, _ := w.drive(t, args...); code != 2 || w.merged() != 0 {
		t.Fatalf("exit %d, review %q\n%s", code, reviewArg(w), out)
	}
	w = reviewWorld(summary(headSHA, "a", "MERGE-OK"), summary(headSHA, "b", "DEFECT"))
	w.commentEdits = map[int]string{1: "t1"}
	if code, _, _ := w.drive(t, args...); code != 2 || w.merged() != 0 {
		t.Fatalf("edited defect ignored: exit %d, merged %d", code, w.merged())
	}
}

// Fail closed: a comment that starts "Reviewer-agent:" is a verdict attempt, and
// one that does not parse vetoes the head it names (or names no commit at all).
func TestAMalformedVerdictLineVetoesTheHeadItNames(t *testing.T) {
	for name, line := range map[string]string{
		"no sha":                  "Reviewer-agent: opus — DEFECT",
		"no sha, approving word":  "Reviewer-agent: opus — MERGE-OK",
		"no em dash":              "Reviewer-agent: opus DEFECT on " + headSHA,
		"hyphen for the dash":     "Reviewer-agent: opus - DEFECT on " + headSHA,
		"lower-case word":         "Reviewer-agent: opus — defect on " + headSHA,
		"two spaces":              "Reviewer-agent:  opus — DEFECT on " + headSHA,
		"upper-case sha":          "Reviewer-agent: opus — DEFECT on " + strings.ToUpper(headSHA),
		"41-hex sha":              "Reviewer-agent: opus — DEFECT on " + headSHA + "0",
		"trailing text":           "Reviewer-agent: opus — DEFECT on " + headSHA + " (see below)",
		"approving but malformed": "Reviewer-agent: opus — MERGE-OK-ish on " + headSHA,
		"short sha in a typo":     "Reviewer-agent: opus -- DEFECT on " + headSHA[:9],
	} {
		if got := verdictOf(line+"\n", headSHA); got != blocks {
			t.Errorf("%s: %q is %d, want blocks", name, line, got)
		}
	}
	// Round 12: a malformed line is bound to nothing, so it vetoes even when it
	// cites an older commit; only a verdict that parses and names one is exempt.
	if got := verdictOf("Reviewer-agent: opus - DEFECT on "+secOldSHA+"\n", headSHA, oldEverything); got != blocks {
		t.Errorf("a malformed verdict on another commit: %d", got)
	}
	// An abbreviation of the head: negative vetoes, approving is not an approval.
	if got := verdictOf("Reviewer-agent: opus — DEFECT on "+headSHA[:7]+"\n", headSHA); got != blocks {
		t.Errorf("abbreviated DEFECT: %d", got)
	}
	if got := verdictOf("Reviewer-agent: opus — MERGE-OK on "+headSHA[:7]+"\n", headSHA); got != notAboutHead {
		t.Errorf("abbreviated MERGE-OK: %d", got)
	}
	if got := verdictOf("Reviewer-agent: opus — DEFECT on 0123\n", headSHA); got != blocks {
		t.Errorf("4-hex DEFECT: %d", got)
	}
	if got := verdictOf("Reviewer-agent: opus — DEFECT on 012\n", headSHA); got == approves {
		t.Errorf("3-hex: %d", got)
	}
	// The message names the vetoing comment.
	w := reviewWorld(summary(headSHA, "a", "MERGE-OK"), "Reviewer-agent: opus — DEFECT")
	code, out, _ := w.drive(t, "--orgs", "acme", "--max", "5", "--review-from-comments")
	if code != 2 || w.merged() != 0 || !strings.Contains(out, "NO-REVIEW") || !strings.Contains(out, "vetoed by the comment https://x/c/1") {
		t.Fatalf("exit %d, merged %d\n%s", code, w.merged(), out)
	}
}

// ghmerge's words: MERGE, MERGE-OK, SOUND and APPROVE approve; DEFECT, BLOCK and
// anything else do not. An approving word never vetoes.
func TestTheWordsGhmergeKnowDecide(t *testing.T) {
	for _, w := range []string{"MERGE", "MERGE-OK", "SOUND", "APPROVE"} {
		if got := verdictOf(summary(headSHA, "a", w), headSHA); got != approves {
			t.Errorf("%s: %d, want approves", w, got)
		}
	}
	for _, w := range []string{"DEFECT", "BLOCK", "CHANGES", "HOLD", "MAYBE"} {
		if got := verdictOf(summary(headSHA, "a", w), headSHA); got != blocks {
			t.Errorf("%s: %d, want blocks", w, got)
		}
	}
}

// Line 1 decides: later text, even a contradicting Verdict line, is not read by
// renovatededup (ghmerge refuses a self-contradicting body on its own).
func TestLine1WinsOverLaterVerdictLines(t *testing.T) {
	body := "Reviewer-agent: security — DEFECT on " + headSHA + "\n" + headSHA + "\nReviewed-by: 1 agent, fable\nVerdict: MERGE-OK\n"
	if got := verdictOf(body, headSHA); got != blocks {
		t.Errorf("DEFECT on line 1 then Verdict: MERGE-OK: %d, want blocks", got)
	}
	w := reviewWorld(summary(headSHA, "a", "MERGE-OK"), body)
	if code, _, _ := w.drive(t, "--orgs", "acme", "--max", "5", "--review-from-comments"); code != 2 || w.merged() != 0 {
		t.Errorf("exit %d, merged %d", code, w.merged())
	}
}

func TestProseAndStatusCommentsAreNeverVerdicts(t *testing.T) {
	if got := verdictOf("", headSHA); got != notAboutHead {
		t.Errorf("empty body: %d, want notAboutHead", got)
	}
	// Round 8: a status comment that names the head and holds a negative word
	// vetoes (fail closed), it is no longer prose.
	if got := verdictOf("Round-1 DEFECT verdicts fixed; new head "+headSHA+"\n", headSHA); got != blocks {
		t.Errorf("a status comment with DEFECT: %d, want blocks", got)
	}
	// ...and one with no negative word is prose.
	if got := verdictOf("Round 1 fixed; new head "+headSHA+"\n", headSHA); got != notAboutHead {
		t.Errorf("a status comment: %d, want notAboutHead", got)
	}
	// Round 5b: a lower-case "verdict:" naming the head is a veto, not prose.
	if got := verdictOf("verdict: DEFECT on "+headSHA+"\n", headSHA); got != blocks {
		t.Errorf("lower-case verdict key: %d, want blocks", got)
	}
}

func TestCommentsArePaginatedAndTheCapIsFailClosed(t *testing.T) {
	args := []string{"--orgs", "acme", "--max", "5", "--review-from-comments"}
	flood := func(n int) []string {
		cs := make([]string, n)
		for i := range cs {
			cs[i] = "" // round 12: any non-empty comment of the account vetoes
		}
		return cs
	}
	// The account's approval after more than the old cap of 1000 comments.
	w := reviewWorld(append(flood(1001), summary(headSHA, "a", "MERGE-OK"))...)
	if code, out, _ := w.drive(t, args...); code != 0 || w.merged() != 1 {
		t.Fatalf("past 1000 comments: exit %d, merged %d\n%s", code, w.merged(), out)
	}
	// A page of exactly 100 comments is followed by the next page.
	w = reviewWorld(append(flood(99), summary(headSHA, "a", "MERGE-OK"), summary(headSHA, "b", "MERGE-OK"))...)
	if code, _, _ := w.drive(t, args...); code != 0 || reviewArg(w) != "https://x/c/100" {
		t.Fatalf("exit %d, review %q", code, reviewArg(w))
	}
	// Past the ceiling nothing is guessed: UNREAD.
	w = reviewWorld(append(flood(maxReviewPages*100), summary(headSHA, "a", "MERGE-OK"))...)
	if code, out, _ := w.drive(t, args...); code != 2 || w.merged() != 0 || !strings.Contains(out, "UNREAD") {
		t.Fatalf("over the ceiling: exit %d, merged %d\n%s", code, w.merged(), out)
	}
	// Just under it, a short last page ends the read.
	w = reviewWorld(append(flood(maxReviewPages*100-2), summary(headSHA, "a", "MERGE-OK"))...)
	if code, out, _ := w.drive(t, args...); code != 0 || w.merged() != 1 {
		t.Fatalf("under the ceiling: exit %d, merged %d\n%s", code, w.merged(), out)
	}
	// A server that ignores `page` (every page identical) is an error, not a loop.
	w = reviewWorld(flood(150)...)
	w.commentsIgnorePage = true
	if code, out, _ := w.drive(t, args...); code != 2 || !strings.Contains(out, "UNREAD  review comments: GET comments: page 2 repeats page 1") {
		t.Fatalf("repeating page: exit %d\n%s", code, out)
	}
}
