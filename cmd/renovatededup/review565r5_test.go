package main

import (
	"errors"
	"strings"
	"testing"
)

func fakeInline(login, body string) map[string]any {
	c := map[string]any{"body": body, "html_url": "https://x/i/1", "user": map[string]string{"login": login},
		"node_id": "NI-" + login, "created_at": "2026-12-12T10:00:00Z", "updated_at": "2026-12-12T10:00:00Z"}
	if login != "me" {
		c["author_association"] = "NONE" // round 13: a stranger is told apart by its association
	}
	return c
}

// Round 5: an inline review comment (#discussion_r) is evidence ghmerge reads, so
// a blocking one of the account vetoes; a stranger's is ignored; one never approves.
func TestAnInlineReviewCommentOfTheAccountVetoes(t *testing.T) {
	w := reviewWorld(summary(headSHA, "a", "MERGE-OK"))
	w.prInline = []map[string]any{fakeInline("me", summary(headSHA, "b", "DEFECT"))}
	code, out, _ := w.drive(t, r2Flags...)
	if code != 2 || w.merged() != 0 || !strings.Contains(out, "inline comment https://x/i/1") {
		t.Errorf("exit %d, merged %d\n%s", code, w.merged(), out)
	}
}

func TestAStrangersOrApprovingInlineCommentIsNotAVeto(t *testing.T) {
	w := reviewWorld(summary(headSHA, "a", "MERGE-OK"))
	w.prInline = []map[string]any{
		fakeInline("stranger", summary(headSHA, "b", "DEFECT")),
		fakeInline("me", summary(headSHA, "b", "MERGE-OK")),
		{"body": summary(headSHA, "b", "DEFECT"), "html_url": "https://x/i/2", "user": nil, "author_association": "NONE"},
	}
	if code, out, _ := w.drive(t, r2Flags...); code != 0 || w.merged() != 1 {
		t.Errorf("exit %d, merged %d\n%s", code, w.merged(), out)
	}
}

func TestInlineCommentsArePaginatedAndTheirErrorsAreUnread(t *testing.T) {
	var is []map[string]any
	for i := 0; i < 100; i++ {
		is = append(is, fakeInline("someone", "chatter"))
	}
	is = append(is, fakeInline("me", summary(headSHA, "b", "DEFECT")))
	w := reviewWorld(summary(headSHA, "a", "MERGE-OK"))
	w.prInline = is
	if code, _, _ := w.drive(t, r2Flags...); code != 2 || w.merged() != 0 {
		t.Fatalf("veto on page 2: exit %d, merged %d", code, w.merged())
	}
	for name, c := range map[string]struct {
		set  func(*mergeWorld)
		want string
	}{
		"transport error": {func(w *mergeWorld) { w.inlineErr = errors.New("boom") }, "boom"},
		"HTTP 500":        {func(w *mergeWorld) { w.inlineStatus = 500 }, "GET inline comments: HTTP 500"},
		"page repeats": {func(w *mergeWorld) {
			w.prInline = is
			w.inlineIgnorePage = true
			for _, m := range w.prInline {
				m["html_url"] = "https://x/i/same"
			}
		}, "GET inline comments: page 2 repeats page 1"},
	} {
		w := reviewWorld(summary(headSHA, "a", "MERGE-OK"))
		c.set(w)
		code, out, _ := w.drive(t, r2Flags...)
		if code != 2 || w.merged() != 0 || !strings.Contains(out, "UNREAD") || !strings.Contains(out, c.want) {
			t.Errorf("%s: exit %d, merged %d\n%s", name, code, w.merged(), out)
		}
	}
}

// A body over the bound that starts as a verdict is a veto even when line 1 is
// about another commit and the head is named nowhere: GitHub cannot have made it.
func TestAnOversizeVerdictBodyAboutAnotherCommitVetoes(t *testing.T) {
	body := "Reviewer-agent: a — MERGE-OK on " + secOldSHA + "\n" + strings.Repeat("x", maxReviewBody)
	if got := verdictOf(body, headSHA); got != blocks {
		t.Errorf("oversize body about another commit: %d, want blocks", got)
	}
	if got := verdictOf(body[:len(body)-maxReviewBody], headSHA); got != notAboutHead {
		t.Errorf("the same line within the bound: %d, want notAboutHead", got)
	}
}
