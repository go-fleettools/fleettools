package main

// Round 11 security witnesses for PR #565 at 81121f8. UNPUSHED on purpose: the
// inputs below are the exploit shapes and stay out of the public comment.
// Each test asserts the SAFE behaviour, so it is red until the code is fixed.

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/go-fleettools/fleettools/internal/cli"
	"github.com/go-fleettools/fleettools/internal/ghclient"
)

// r11World wraps the fake GitHub to change the world BETWEEN two requests.
type r11World struct {
	*mergeWorld
	afterCommentsPage1 func() // runs once, after page 1 of the issue comments was served
	rawReviews         string // non-empty: GET pulls/N/reviews answers this body, HTTP 200
	done               bool
}

func (w *r11World) Do(method, path string, body any) (*ghclient.Response, error) {
	u, err := url.Parse(path)
	if err != nil {
		return nil, err
	}
	if w.rawReviews != "" && strings.HasSuffix(u.Path, "/reviews") {
		return &ghclient.Response{Status: http.StatusOK, Body: []byte(w.rawReviews)}, nil
	}
	resp, err := w.mergeWorld.Do(method, path, body)
	if !w.done && w.afterCommentsPage1 != nil && strings.Contains(u.Path, "/issues/") &&
		strings.HasSuffix(u.Path, "/comments") && u.Query().Get("page") == "1" {
		w.done = true
		w.afterCommentsPage1()
	}
	return resp, err
}

func (w *r11World) drive11(t *testing.T) (int, string) {
	t.Helper()
	old, oldPause := runTool, mergePause
	runTool, mergePause = w.tool, 0
	t.Cleanup(func() { runTool, mergePause = old, oldPause })
	var o, e strings.Builder
	code := cli.Drive(rootWith(func() (api, error) { return w, nil }),
		[]string{"merge", "--orgs", "acme", "--max", "5", "--review-from-comments"}, &o, &e)
	return code, o.String() + e.String()
}

// Finding 1. Offset pagination, ascending: a comment deleted between the read of
// page 1 and page 2 pulls the first item of page 2 into page 1, already read. A
// stranger can delete HIS OWN comment; if the account's veto is the 101st
// comment it is never read, while an older approval of the same head is.
func TestR11ADeletionBetweenTwoPagesMustNotHideAVeto(t *testing.T) {
	comments := []string{"noise from a stranger", summary(headSHA, "a", "MERGE-OK")}
	for len(comments) < 100 {
		comments = append(comments, "noise")
	}
	comments = append(comments, "Reviewer-agent: security — DEFECT on "+headSHA+"\n") // index 100: first of page 2
	base := reviewWorld(comments...)
	base.commentAuthors = map[int]string{0: "stranger"}
	w := &r11World{mergeWorld: base}
	w.afterCommentsPage1 = func() {
		// the stranger deletes his own comment 0
		base.prs[0].comments = base.prs[0].comments[1:]
		base.commentAuthors = nil
	}
	code, out := w.drive11(t)
	if base.merged() != 0 || code == 0 {
		t.Fatalf("a veto on the head exists and the pull request was merged (exit %d, --review %q)\n%s", code, reviewArg(base), out)
	}
}

// Control of finding 1: same world, nothing deleted: the veto holds.
func TestR11ControlTheVetoOnPage2HoldsWhenNothingMoves(t *testing.T) {
	comments := []string{"noise from a stranger", summary(headSHA, "a", "MERGE-OK")}
	for len(comments) < 100 {
		comments = append(comments, "noise")
	}
	comments = append(comments, "Reviewer-agent: security — DEFECT on "+headSHA+"\n")
	base := reviewWorld(comments...)
	base.commentAuthors = map[int]string{0: "stranger"}
	w := &r11World{mergeWorld: base}
	code, out := w.drive11(t)
	if base.merged() != 0 || code != 2 || !strings.Contains(out, "NO-REVIEW") {
		t.Fatalf("control: exit %d, merged %d\n%s", code, base.merged(), out)
	}
}

// Finding 2. merge.go:764 states the threat: whoever can write to the repository
// can edit a body of the account. The approval is guarded against it; the veto
// is not: a veto edited into prose (updated_at != created_at) is read as prose
// and an older approval of the same head goes through.
func TestR11AnEditedNonApprovingCommentOfTheAccountMustNotBeReadAsHarmless(t *testing.T) {
	w := reviewWorld(summary(headSHA, "a", "MERGE-OK"), "thanks, nothing to add")
	w.commentEdits = map[int]string{1: "t1"} // edited after posting: what it said before is unknown
	code, out, _ := w.drive(t, r10Args...)
	if w.merged() != 0 || code == 0 {
		t.Fatalf("an edited comment of the account sits after the approval and the pull request was merged (exit %d)\n%s", code, out)
	}
}

// Finding 3. A list endpoint that answers HTTP 200 with the JSON value null is
// decoded as "no reviews": an answer that is not a list is not an empty list.
func TestR11ANullListIsNotAnEmptyList(t *testing.T) {
	base := reviewWorld(summary(headSHA, "a", "MERGE-OK"))
	w := &r11World{mergeWorld: base, rawReviews: "null"}
	code, out := w.drive11(t)
	if base.merged() != 0 || code == 0 || !strings.Contains(out, "UNREAD") {
		t.Fatalf("reviews answered null and the pull request was merged (exit %d)\n%s", code, out)
	}
}

// Observation (trailer 5, aboutAnotherCommit): a negative verdict that names no
// form of the head but cites one other full SHA is taken for an older round.
func TestR11ObservationAVetoThatCitesOnlyAnotherFullSHA(t *testing.T) {
	other := "ffffffffffffffffffffffffffffffffffffffff"
	body := "Security review.\nThe regression came in with " + other + ".\nVerdict: DEFECT\n"
	if got := verdictOf(body, headSHA); got != blocks {
		t.Fatalf("a DEFECT that never names the head and cites another full SHA: got %v, want blocks", got)
	}
}
