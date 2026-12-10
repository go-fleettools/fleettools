package main

import (
	"errors"
	"strings"
	"testing"
)

func summary(sha, by, verdict string) string {
	s := "Review summary\n" + sha + "\n"
	if by != "" {
		s += "Reviewed-by: " + by + "\n"
	}
	if verdict != "" {
		s += "Verdict: " + verdict + "\n"
	}
	return s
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
	// A defect in a fence or HTML comment vetoes as well (when in doubt: no).
	w = reviewWorld(summary(headSHA, "a", "MERGE-OK"), summary(headSHA, "b", "MERGE-OK")+"<!--\nVerdict: DEFECT\n-->\n")
	if code, _, _ := w.drive(t, args...); code != 2 || w.merged() != 0 {
		t.Fatalf("hidden defect ignored: exit %d, merged %d", code, w.merged())
	}
	// A comment that does not name the head neither approves nor vetoes.
	other := "fedcba9876543210fedcba9876543210fedcba98"
	w = reviewWorld(summary(headSHA, "a", "MERGE-OK"), summary(other, "b", "DEFECT"), "chatter")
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

func TestTheHeadMustBeOnALineOfItsOwn(t *testing.T) {
	for name, body := range map[string]string{
		"prefix on the line": "Head: " + headSHA + "\nReviewed-by: a\nVerdict: MERGE-OK\n",
		"suffix on the line": headSHA + " reviewed\nReviewed-by: a\nVerdict: MERGE-OK\n",
		"in prose":           "see " + headSHA + "\nReviewed-by: a\nVerdict: MERGE-OK\n",
	} {
		if isApproval(body, headSHA) {
			t.Errorf("%s: counted as an approval", name)
		}
	}
	if !isApproval("  "+strings.ToUpper(headSHA)+"  \nReviewed-by: a\nVerdict: MERGE-OK\n", headSHA) {
		t.Error("an indented, upper-case SHA alone on a line must count")
	}
}

func TestSummariesThatDoNotApproveTheHeadAreNotReviews(t *testing.T) {
	old := "fedcba9876543210fedcba9876543210fedcba98"
	for name, body := range map[string]string{
		"old head":           summary(old, "a", "MERGE-OK"),
		"verdict changes":    summary(headSHA, "a", "CHANGES"),
		"no reviewed-by":     summary(headSHA, "", "MERGE-OK"),
		"empty reviewed-by":  summary(headSHA, " ", "MERGE-OK"),
		"no verdict":         summary(headSHA, "a", ""),
		"prefix only":        summary(headSHA[:12], "a", "MERGE-OK"),
		"approval lookalike": summary(headSHA, "a", "MERGE-OK-ish"),
		"two verdicts":       summary(headSHA, "a", "MERGE-OK") + "Verdict: CHANGES\n",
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
	if isApproval(pad(maxReviewBody+1), headSHA) {
		t.Error("a body over maxReviewBody bytes must not count")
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

func TestAnEditedApprovalIsIgnoredButAnEditedDefectStillVetoes(t *testing.T) {
	args := []string{"--orgs", "acme", "--max", "5", "--review-from-comments"}
	w := reviewWorld(summary(headSHA, "a", "MERGE-OK"))
	w.commentEdits = map[int]string{0: "t1"}
	if code, out, _ := w.drive(t, args...); code != 2 || w.merged() != 0 || !strings.Contains(out, "NO-REVIEW") {
		t.Fatalf("edited approval: exit %d, merged %d\n%s", code, w.merged(), out)
	}
	// An unedited approval beside an edited one is still found.
	w = reviewWorld(summary(headSHA, "a", "MERGE-OK"), summary(headSHA, "b", "MERGE-OK"))
	w.commentEdits = map[int]string{1: "t1"}
	if code, out, _ := w.drive(t, args...); code != 0 || reviewArg(w) != "https://x/c/0" {
		t.Fatalf("exit %d, review %q\n%s", code, reviewArg(w), out)
	}
	w = reviewWorld(summary(headSHA, "a", "MERGE-OK"), summary(headSHA, "b", "DEFECT"))
	w.commentEdits = map[int]string{1: "t1"}
	if code, _, _ := w.drive(t, args...); code != 2 || w.merged() != 0 {
		t.Fatalf("edited defect ignored: exit %d, merged %d", code, w.merged())
	}
}

func TestVerdictLinesInHiddenOrDecoratedFormsAreNotApprovals(t *testing.T) {
	approve := headSHA + "\nReviewed-by: a\nVerdict: MERGE-OK\n"
	for name, body := range map[string]string{
		"html comment":         "<!--\n" + approve + "-->\n",
		"unterminated html":    "<!-- " + approve,
		"fence":                "```\n" + approve + "```\n",
		"tilde fence":          "~~~\n" + approve + "~~~\n",
		"lone CR verdict":      approve + "x\rVerdict: DEFECT\n",
		"decorated verdict":    approve + "**Verdict:** DEFECT\n",
		"homoglyph verdict":    approve + "Vеrdict: DEFECT\n",
		"zero-width verdict":   approve + "​Verdict: DEFECT\n",
		"fullwidth colon":      approve + "Verdict： DEFECT\n",
		"mention and defect":   "Head: " + headSHA + "\nVerdict: DEFECT\n",
		"approve in comment":   headSHA + "\nReviewed-by: a\n<!-- Verdict: MERGE-OK -->\n",
		"reviewed-by in fence": headSHA + "\n```\nReviewed-by: a\n```\nVerdict: MERGE-OK\n",
	} {
		if isApproval(body, headSHA) {
			t.Errorf("%s: counted as an approval", name)
		}
	}
	// Text after a closed fence or HTML comment is visible again.
	if !isApproval("<!-- x -->\n```\nnote\n```\n"+approve, headSHA) {
		t.Error("a visible approval after a hidden block must count")
	}
	// The mention-only rule blocks only a negative: a bare mention is nothing.
	if verdictOf("see "+headSHA+"\n", headSHA) != notAboutHead {
		t.Error("a bare mention must not name the head")
	}
	if verdictOf("Head: "+headSHA+"\nVerdict: DEFECT\n", headSHA) != blocks {
		t.Error("a negative verdict that mentions the head must block")
	}
}

func TestCommentsArePaginatedAndTheCapIsFailClosed(t *testing.T) {
	args := []string{"--orgs", "acme", "--max", "5", "--review-from-comments"}
	flood := func(n int) []string {
		cs := make([]string, n)
		for i := range cs {
			cs[i] = "+1"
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
