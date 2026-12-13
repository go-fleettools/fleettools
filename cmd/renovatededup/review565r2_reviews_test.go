package main

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

var r2Flags = []string{"--orgs", "acme", "--max", "5", "--review-from-comments"}

func fakeReview(login, state, commit, body string) map[string]any {
	r := map[string]any{"body": body, "html_url": "https://x/r/" + login + state, "state": state, "commit_id": commit,
		"node_id": "NR-" + login + state, "user": map[string]string{"login": login}}
	if login != "me" {
		r["author_association"] = "NONE" // round 13: a stranger is told apart by its association
	}
	return r
}

// A review is read as well as a comment, but it can only veto: its body is
// editable and carries no updated_at.
func TestAReviewOfTheAccountCanVetoButNeverApprove(t *testing.T) {
	// An approving review body alone is no approval.
	w := reviewWorld()
	w.prReviews = []map[string]any{fakeReview("me", "COMMENTED", headSHA, summary(headSHA, "a", "MERGE-OK"))}
	if code, out, _ := w.drive(t, r2Flags...); code != 2 || w.merged() != 0 || !strings.Contains(out, "NO-REVIEW") {
		t.Fatalf("review approval: exit %d, merged %d\n%s", code, w.merged(), out)
	}
	// A DEFECT review body vetoes a comment approval, and the message names it.
	w = reviewWorld(summary(headSHA, "a", "MERGE-OK"))
	w.prReviews = []map[string]any{fakeReview("me", "COMMENTED", headSHA, summary(headSHA, "b", "DEFECT"))}
	code, out, _ := w.drive(t, r2Flags...)
	if code != 2 || w.merged() != 0 || !strings.Contains(out, "vetoed by the review https://x/r/meCOMMENTED") {
		t.Fatalf("review defect: exit %d, merged %d\n%s", code, w.merged(), out)
	}
	// So does a malformed verdict line in a review body.
	w = reviewWorld(summary(headSHA, "a", "MERGE-OK"))
	w.prReviews = []map[string]any{fakeReview("me", "COMMENTED", headSHA, "Reviewer-agent: opus — DEFECT")}
	if code, _, _ := w.drive(t, r2Flags...); code != 2 || w.merged() != 0 {
		t.Fatalf("malformed review body: exit %d, merged %d", code, w.merged())
	}
}

func TestChangesRequestedOnTheHeadVetoesAndOnAnotherCommitDoesNot(t *testing.T) {
	w := reviewWorld(summary(headSHA, "a", "MERGE-OK"))
	w.prReviews = []map[string]any{fakeReview("me", "CHANGES_REQUESTED", headSHA, "")}
	if code, out, _ := w.drive(t, r2Flags...); code != 2 || w.merged() != 0 || !strings.Contains(out, "vetoed by the review") {
		t.Fatalf("on the head: exit %d, merged %d\n%s", code, w.merged(), out)
	}
	w = reviewWorld(summary(headSHA, "a", "MERGE-OK"))
	w.prReviews = []map[string]any{fakeReview("me", "CHANGES_REQUESTED", secOldSHA, "")}
	if code, out, _ := w.drive(t, r2Flags...); code != 0 || reviewArg(w) != "https://x/c/0" {
		t.Fatalf("on an older commit: exit %d, review %q\n%s", code, reviewArg(w), out)
	}
	// Other states on the head do not veto.
	w = reviewWorld(summary(headSHA, "a", "MERGE-OK"))
	w.prReviews = []map[string]any{fakeReview("me", "APPROVED", headSHA, ""), fakeReview("me", "COMMENTED", headSHA, "")}
	if code, _, _ := w.drive(t, r2Flags...); code != 0 {
		t.Fatalf("approved/commented: exit %d", code)
	}
}

// Security: only the token's account counts, in reviews as in comments.
func TestAStrangersReviewIsIgnored(t *testing.T) {
	w := reviewWorld(summary(headSHA, "a", "MERGE-OK"))
	w.prReviews = []map[string]any{
		fakeReview("mallory", "CHANGES_REQUESTED", headSHA, ""),
		fakeReview("mallory", "COMMENTED", headSHA, summary(headSHA, "x", "DEFECT")),
		{"body": summary(headSHA, "x", "DEFECT"), "state": "COMMENTED", "commit_id": headSHA, "user": nil, "author_association": "NONE"},
	}
	if code, out, _ := w.drive(t, r2Flags...); code != 0 || reviewArg(w) != "https://x/c/0" {
		t.Fatalf("exit %d, review %q\n%s", code, reviewArg(w), out)
	}
}

func TestReviewsArePaginatedAndTheirErrorsAreUnread(t *testing.T) {
	// A veto on the second page of reviews is found.
	var rs []map[string]any
	for i := 0; i < 100; i++ {
		rs = append(rs, fakeReview("someone", "COMMENTED", headSHA, "chatter"))
	}
	rs = append(rs, fakeReview("me", "CHANGES_REQUESTED", headSHA, ""))
	w := reviewWorld(summary(headSHA, "a", "MERGE-OK"))
	w.prReviews = rs
	if code, _, _ := w.drive(t, r2Flags...); code != 2 || w.merged() != 0 {
		t.Fatalf("veto on page 2: exit %d, merged %d", code, w.merged())
	}
	for name, c := range map[string]struct {
		set  func(*mergeWorld)
		want string
	}{
		"transport error": {func(w *mergeWorld) { w.reviewsErr = errors.New("boom") }, "review comments: boom"},
		"HTTP 500":        {func(w *mergeWorld) { w.reviewsStatus = 500 }, "review comments: GET reviews: HTTP 500"},
		"page repeats":    {func(w *mergeWorld) { w.prReviews = rs; w.reviewsIgnorePage = true }, "GET reviews: page 2 repeats page 1"},
	} {
		w := reviewWorld(summary(headSHA, "a", "MERGE-OK"))
		c.set(w)
		code, out, _ := w.drive(t, r2Flags...)
		if code != 2 || w.merged() != 0 || !strings.Contains(out, "UNREAD") || !strings.Contains(out, c.want) {
			t.Errorf("%s: exit %d, merged %d\n%s", name, code, w.merged(), out)
		}
	}
}

// A comment whose timestamps were not read is not known to be unedited.
func TestAnApprovalWithoutTimestampsIsNotAnApproval(t *testing.T) {
	for name, set := range map[string]func(*mergeWorld){
		"no created_at": func(w *mergeWorld) { w.commentCreated = map[int]string{0: ""} },
		"no updated_at": func(w *mergeWorld) { w.commentEdits = map[int]string{0: ""} },
		"both empty": func(w *mergeWorld) {
			w.commentCreated = map[int]string{0: ""}
			w.commentEdits = map[int]string{0: ""}
		},
	} {
		w := reviewWorld(summary(headSHA, "a", "MERGE-OK"))
		set(w)
		if code, out, _ := w.drive(t, r2Flags...); code != 2 || w.merged() != 0 || !strings.Contains(out, "NO-REVIEW") {
			t.Errorf("%s: exit %d, merged %d\n%s", name, code, w.merged(), out)
		}
	}
}

// Security: the size bound. GitHub caps a body at 65536 characters, which is up
// to 262144 bytes of UTF-8, so a 65536-character body of 3-byte characters must
// still be read, and anything beyond the byte cap is a veto, never a skip.
func TestTheBodyBoundIsTheGitHubCapInBytes(t *testing.T) {
	line := "Reviewer-agent: reviewer — MERGE-OK on " + headSHA + "\n"
	pad := strings.Repeat("—", (65536*3-len(line))/3) // 3 bytes each, 65536*3 bytes in all
	if got := verdictOf(line+pad, headSHA); got != approves {
		t.Errorf("a %d-byte body within the cap: %v, want approves", len(line+pad), got)
	}
	atCap := line + strings.Repeat("x", maxReviewBody-len(line))
	if got := verdictOf(atCap, headSHA); got != approves {
		t.Errorf("a body of exactly %d bytes: %v, want approves", len(atCap), got)
	}
	if got := verdictOf(atCap+"x", headSHA); got != blocks {
		t.Errorf("a body of %d bytes: %v, want blocks", len(atCap)+1, got)
	}
	// An oversize body of another commit's verdict is not about this head.
	if got := verdictOf(strings.Repeat("x", maxReviewBody+1), headSHA); got != notAboutHead {
		t.Errorf("an oversize body without the prefix: %v, want notAboutHead", got)
	}
	// End to end: the oversize approval neither approves nor is skipped.
	w := reviewWorld(summary(headSHA, "a", "MERGE-OK"), atCap+"x")
	if code, out, _ := w.drive(t, r2Flags...); code != 2 || w.merged() != 0 || !strings.Contains(out, "vetoed by the comment https://x/c/1") {
		t.Fatalf("exit %d, merged %d\n%s", code, w.merged(), out)
	}
}

// The veto message names the head and the vetoing comment.
func TestTheVetoNamesTheHeadAndTheComment(t *testing.T) {
	w := reviewWorld(summary(headSHA, "a", "MERGE-OK"), "Reviewer-agent: opus — DEFECT")
	_, out, _ := w.drive(t, r2Flags...)
	if !strings.Contains(out, fmt.Sprintf("head %s is vetoed by the comment https://x/c/1", headSHA)) {
		t.Fatalf("%s", out)
	}
}
