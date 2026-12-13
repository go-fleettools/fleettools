package main

import (
	"net/url"
	"strings"
	"testing"

	"github.com/go-fleettools/fleettools/internal/cli"
	"github.com/go-fleettools/fleettools/internal/ghclient"
)

// oldEverything is the predicate "every SHA is provably an older head".
func oldEverything(string) bool { return true }

// Finding 4: another commit is another commit only when it is provably an older
// head of this pull request.
func TestR11OnlyAProvablyOlderHeadIsAnotherCommit(t *testing.T) {
	body := "Verdict: DEFECT at " + secOldSHA
	if got := verdictOf(body, headSHA); got != blocks {
		t.Errorf("an unknown SHA: %d, want blocks", got)
	}
	if got := verdictOf(body, headSHA, func(s string) bool { return s == secOldSHA }); got != aboutOlder {
		t.Errorf("a proven older head: %d, want aboutOlder", got)
	}
	if got := verdictOf(body, headSHA, func(string) bool { return false }); got != blocks {
		t.Errorf("an unproven SHA: %d, want blocks", got)
	}
}

// The older heads come from pulls/N/commits; an unreadable list proves nothing.
func TestR11OlderHeadsComeFromThePullRequestCommits(t *testing.T) {
	other := "fedcba9876543210fedcba9876543210fedcba98"
	for name, known := range map[string][]string{"commit listed": {other}, "nothing listed": nil} {
		w := reviewWorld(summary(headSHA, "a", "MERGE-OK"), summary(other, "b", "DEFECT"))
		w.prCommitSHAs = known
		code, out, _ := w.drive(t, r10Args...)
		if (len(known) > 0) != (code == 0) {
			t.Errorf("%s: exit %d\n%s", name, code, out)
		}
	}
}

// A page list that never agrees with itself is UNREAD.
func TestR11AListThatKeepsChangingIsUnread(t *testing.T) {
	var cs []string
	for i := 0; i < 150; i++ {
		cs = append(cs, "chatter")
	}
	base := reviewWorld(append(cs, summary(headSHA, "a", "MERGE-OK"))...)
	w := &driftWorld{mergeWorld: base}
	old, oldPause := runTool, mergePause
	runTool, mergePause = base.tool, 0
	t.Cleanup(func() { runTool, mergePause = old, oldPause })
	var o, e strings.Builder
	code := cli.Drive(rootWith(func() (api, error) { return w, nil }),
		[]string{"merge", "--orgs", "acme", "--max", "5", "--review-from-comments"}, &o, &e)
	if code == 0 || base.merged() != 0 || !strings.Contains(o.String()+e.String(), "UNREAD") {
		t.Errorf("a list that keeps changing: exit %d\n%s%s", code, o.String(), e.String())
	}
}

// driftWorld deletes the first comment after every read of page 1.
type driftWorld struct{ *mergeWorld }

func (w *driftWorld) Do(method, path string, body any) (*ghclient.Response, error) {
	u, err := url.Parse(path)
	if err != nil {
		return nil, err
	}
	resp, err := w.mergeWorld.Do(method, path, body)
	if strings.Contains(u.Path, "/issues/") && strings.HasSuffix(u.Path, "/comments") && u.Query().Get("page") == "1" {
		w.prs[0].comments = w.prs[0].comments[1:]
	}
	return resp, err
}

// Two passes with the same count but different ids do not agree (a deletion and an
// insertion between two reads), and the same ids in another order do not either.
func TestR11SameCountDifferentIDsDoNotAgree(t *testing.T) {
	id := func(s string) string { return s }
	for name, c := range map[string]struct {
		a, b []string
		want bool
	}{
		"identical":          {[]string{"1", "2", "3"}, []string{"1", "2", "3"}, true},
		"empty":              {nil, nil, true},
		"one id replaced":    {[]string{"1", "2", "3"}, []string{"1", "9", "3"}, false},
		"the last replaced":  {[]string{"1", "2", "3"}, []string{"1", "2", "9"}, false},
		"the first replaced": {[]string{"1", "2", "3"}, []string{"9", "2", "3"}, false},
		"another order":      {[]string{"1", "2"}, []string{"2", "1"}, false},
		"another count":      {[]string{"1", "2"}, []string{"1", "2", "3"}, false},
	} {
		if got := sameIDs(c.a, c.b, id); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

// A comment of the account that was edited after posting vetoes; an untouched
// one does not.
func TestR11EditedHarmlessCommentVetoesButAnUntouchedOneDoesNot(t *testing.T) {
	w := reviewWorld(summary(headSHA, "a", "MERGE-OK"), summary(secOldSHA, "b", "DEFECT"))
	w.prCommitSHAs = []string{secOldSHA}
	if code, out, _ := w.drive(t, r10Args...); code != 0 {
		t.Fatalf("untouched: exit %d\n%s", code, out)
	}
	w = reviewWorld(summary(headSHA, "a", "MERGE-OK"), summary(secOldSHA, "b", "DEFECT"))
	w.prCommitSHAs = []string{secOldSHA}
	w.commentEdits = map[int]string{1: "t1"}
	if code, out, _ := w.drive(t, r10Args...); code == 0 || !strings.Contains(out, "edited comment") {
		t.Fatalf("edited: exit %d\n%s", code, out)
	}
}
