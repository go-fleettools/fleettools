package main

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/go-fleettools/fleettools/internal/cli"
	"github.com/go-fleettools/fleettools/internal/ghclient"
)

// Round-2 adversarial review of PR 565 (head fa31176).

var r2OpusArgs = []string{"--orgs", "acme", "--max", "5", "--review-from-comments"}

// R2-1. ghmerge --review accepts `Verdict: MERGE`, `MERGE-OK`, `SOUND` and
// `APPROVE` (ghmerge --help). Here every one but MERGE-OK is a NEGATIVE verdict
// and its veto is sticky: a later MERGE-OK on the same head cannot land.
func TestR2PositiveVerdictsThatGhmergeAcceptsDoNotVeto(t *testing.T) {
	for _, v := range []string{"APPROVE", "SOUND", "MERGE"} {
		w := reviewWorld(summary(headSHA, "a", v), summary(headSHA, "b", "MERGE-OK"))
		code, out, _ := w.drive(t, r2OpusArgs...)
		if code != 0 || w.merged() != 1 || reviewArg(w) != "https://x/c/1" {
			t.Errorf("Verdict: %s then MERGE-OK: exit %d, merged %d\n%s", v, code, w.merged(), out)
		}
	}
}

// R2-2. verdictLike keeps a line's ASCII letters and looks for "rdict"
// anywhere, so ordinary prose in an APPROVING re-review vetoes the head for
// good: the word "verdict(s)", or any word ending in r followed by "dict...".
func TestR2ProseInAnApprovalIsNotANegativeVerdict(t *testing.T) {
	for name, extra := range map[string]string{
		// (round 8: the word "verdict" itself vetoes anywhere but on the exact
		// approval line; see TestR2ProseWithTheWordVerdictVetoes.)
		"order dict": "The fake keeps comments in an order dictionary.\n",
		"per dictum":       "Paging is per dictum of the REST docs.\n",
	} {
		w := reviewWorld(summary(headSHA, "a", "MERGE-OK") + extra)
		code, out, _ := w.drive(t, r2OpusArgs...)
		if code != 0 || w.merged() != 1 {
			t.Errorf("%s: exit %d, merged %d\n%s", name, code, w.merged(), out)
		}
	}
}

// R2-2b. The help says prose that merely mentions the SHA does not name the
// head, yet an own-account status comment (all agents share the token) that
// mentions the new head and the word "verdict" vetoes it permanently, so the
// re-review that follows the fix cannot land.
//
// Round 8 reversed this: the veto is any negative word in a body that names the
// head, so such a status comment now vetoes (fail closed; a human re-reviews).
func TestR2AFixStatusCommentDoesNotVetoTheReReview(t *testing.T) {
	status := "Round-1 DEFECT verdicts fixed; new head " + headSHA + ", ready for round 2.\n"
	w := reviewWorld(status, summary(headSHA, "a", "MERGE-OK"))
	code, out, _ := w.drive(t, r2OpusArgs...)
	if code != 2 || w.merged() != 0 {
		t.Fatalf("status comment did not veto: exit %d, merged %d\n%s", code, w.merged(), out)
	}
}

// Round 8: the word "verdict" in an approving re-review vetoes it.
func TestR2ProseWithTheWordVerdictVetoes(t *testing.T) {
	w := reviewWorld(summary(headSHA, "a", "MERGE-OK") + "Both round-1 verdicts are addressed at this head.\n")
	code, out, _ := w.drive(t, r2OpusArgs...)
	if code != 2 || w.merged() != 0 {
		t.Errorf("exit %d, merged %d\n%s", code, w.merged(), out)
	}
}

// R2-3. A DEFECT posted by the account as a pull request REVIEW (state
// COMMENTED; ghmerge --review accepts #pullrequestreview-ID as evidence, so the
// fleet uses both surfaces) is never read: the issue-comment approval merges.
type reviewsWorld struct {
	*mergeWorld
	reviews []map[string]any
}

func (w *reviewsWorld) Do(method, path string, body any) (*ghclient.Response, error) {
	u, err := url.Parse(path)
	if err == nil && method == http.MethodGet && strings.HasSuffix(u.Path, "/reviews") {
		b, _ := json.Marshal(w.reviews)
		return &ghclient.Response{Status: http.StatusOK, Body: b}, nil
	}
	return w.mergeWorld.Do(method, path, body)
}

func TestR2ADefectPostedAsAPullRequestReviewVetoes(t *testing.T) {
	mw := reviewWorld(summary(headSHA, "a", "MERGE-OK"))
	w := &reviewsWorld{mergeWorld: mw, reviews: []map[string]any{{
		"body": summary(headSHA, "b", "DEFECT"), "state": "COMMENTED", "commit_id": headSHA,
		"html_url": "https://x/r/1", "user": map[string]string{"login": "me"},
	}}}
	old, oldPause := runTool, mergePause
	runTool, mergePause = mw.tool, 0
	t.Cleanup(func() { runTool, mergePause = old, oldPause })
	var o, e strings.Builder
	code := cli.Drive(rootWith(func() (api, error) { return w, nil }), append([]string{"merge"}, r2OpusArgs...), &o, &e)
	if code != 2 || mw.merged() != 0 {
		t.Fatalf("a DEFECT review on the head was not read: exit %d, merged %d\n%s%s", code, mw.merged(), o.String(), e.String())
	}
}

// R2-4 (passes; pins what TestVerdictLinesInHiddenOrDecoratedFormsAreNotApprovals
// meant by "approve in comment"): that case passes because "<!-- Verdict:
// MERGE-OK -->" is a verdict-like line that is not exactly the approving one,
// not because of the visibility rule. With the approving line alone inside an
// HTML comment, only `vis` refuses it, and no test fails if `vis` is dropped.
func TestR2AnApprovingLineHiddenAloneInAnHTMLCommentIsNotAnApproval(t *testing.T) {
	body := headSHA + "\nReviewed-by: a\n<!--\nVerdict: MERGE-OK\n-->\n"
	if isApproval(body, headSHA) {
		t.Fatal("an approving line inside an HTML comment counted")
	}
}
