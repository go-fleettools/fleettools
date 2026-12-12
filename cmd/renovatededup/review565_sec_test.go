package main

// Security review of PR #565 (head 3a4c23fb313010b29c7a289d5019a47ad64543bd).
// Each test states the behaviour a merge authorization should have and FAILS on
// the reviewed head. Not part of the branch: a reviewer's witness only.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/go-fleettools/fleettools/internal/cli"
	"github.com/go-fleettools/fleettools/internal/ghclient"
)

const secOldSHA = "fedcba9876543210fedcba9876543210fedcba98"

func agentVerdict(agent, sha, verdict string) string {
	return "Reviewer-agent: " + agent + " — " + verdict + " on " + sha + "\n" + sha +
		"\nReviewed-by: 1 agent, fable\nVerdict: " + verdict + "\n"
}

// F1. A DEFECT verdict of the token's own account on the SAME head is ignored
// as soon as any other comment approves that head, whatever their order.
func TestSecADefectVerdictOnTheSameHeadBlocksTheMerge(t *testing.T) {
	ok := agentVerdict("reviewer", headSHA, "MERGE-OK")
	defect := agentVerdict("security", headSHA, "DEFECT")
	for name, comments := range map[string][]string{
		"defect posted after the approval":  {ok, defect},
		"defect posted before the approval": {defect, ok},
	} {
		w := reviewWorld(comments...)
		code, out, _ := w.drive(t, "--orgs", "acme", "--max", "5", "--review-from-comments")
		if w.merged() != 0 || code != 2 {
			t.Errorf("%s: merged %d (exit %d) with --review %q although the same account posted Verdict: DEFECT on this head\n%s",
				name, w.merged(), code, reviewArg(w), out)
		}
	}
}

// F2. A negative verdict line is only seen when the line STARTS with the exact
// ASCII "Verdict:"; any decoration hides it while an approving line elsewhere
// in the body (a quoted template, an earlier round) still counts.
func TestSecADecoratedNegativeVerdictIsStillAVerdict(t *testing.T) {
	head := "Head: " + headSHA + "\nReviewed-by: 1 agent, fable\n"
	template := "The approving form would be:\n    Verdict: MERGE-OK\n"
	for name, neg := range map[string]string{
		"markdown bold":      "**Verdict: CHANGES**",
		"bold label":         "**Verdict:** CHANGES",
		"list item":          "- Verdict: CHANGES",
		"heading":            "## Verdict: CHANGES",
		"lower case":         "verdict: CHANGES",
		"space before colon": "Verdict : CHANGES",
		"zero width space":   "​Verdict: CHANGES",
		"byte order mark":    string(rune(0xFEFF)) + "Verdict: CHANGES",
		"cyrillic e":         "Vеrdict: CHANGES",
		"fullwidth colon":    "Verdict： CHANGES",
		"prefixed":           "Final Verdict: CHANGES",
		"carriage return":    "see below\rVerdict: CHANGES",
	} {
		if isApproval(head+template+neg+"\n", headSHA) {
			t.Errorf("%s: a body whose stated verdict is %q counts as an approval", name, neg)
		}
	}
}

// F3. The head SHA counts wherever it appears, so an approval of ANOTHER commit
// that merely mentions this head (the previous head it supersedes, a parent, a
// commit URL) approves this head too: replay after a push back to that commit.
func TestSecAnApprovalOfAnotherCommitThatMentionsThisHeadIsNotAnApprovalOfIt(t *testing.T) {
	for name, mention := range map[string]string{
		"previous head, refused": "Previous head " + headSHA + " had the defect; it is fixed here.",
		"commit url":             "Compared with https://github.com/acme/a/commit/" + headSHA,
		"code span":              "`" + headSHA + "` is NOT what was reviewed.",
	} {
		body := "Reviewer-agent: reviewer — MERGE-OK on " + secOldSHA + "\n" + secOldSHA +
			"\nReviewed-by: 1 agent, opus\n" + mention + "\nVerdict: MERGE-OK\n"
		if isApproval(body, headSHA) {
			t.Errorf("%s: a review of %s approves head %s", name, secOldSHA, headSHA)
		}
	}
}

// F4. The three lines count inside text GitHub does not render as the comment's
// statement: an HTML comment (invisible on the page) or a fenced quotation.
func TestSecAnApprovalThatIsNotRenderedIsNotAnApproval(t *testing.T) {
	lines := headSHA + "\nReviewed-by: 1 agent, opus\nVerdict: MERGE-OK\n"
	for name, body := range map[string]string{
		"html comment": "Thanks, looking into it.\n<!--\n" + lines + "-->\n",
		"fenced quote": "A review must look like this:\n```\n" + lines + "```\nNone was done yet.\n",
	} {
		if isApproval(body, headSHA) {
			t.Errorf("%s: counts as an approval", name)
		}
	}
}

// secWorld is mergeWorld with a comments endpoint that pages like GitHub and
// carries created_at / updated_at.
type secWorld struct {
	*mergeWorld
	comments []map[string]any
	pages    int
}

func (w *secWorld) Do(method, path string, body any) (*ghclient.Response, error) {
	u, err := url.Parse(path)
	if err != nil {
		return nil, err
	}
	if method != http.MethodGet || !strings.HasSuffix(u.Path, "/comments") {
		return w.mergeWorld.Do(method, path, body)
	}
	w.pages++
	page, _ := strconv.Atoi(u.Query().Get("page"))
	per, _ := strconv.Atoi(u.Query().Get("per_page"))
	lo := min((page-1)*per, len(w.comments))
	hi := min(lo+per, len(w.comments))
	b, _ := json.Marshal(append([]map[string]any{}, w.comments[lo:hi]...))
	return &ghclient.Response{Status: http.StatusOK, Body: b}, nil
}

func (w *secWorld) drive(t *testing.T, args ...string) (int, string) {
	t.Helper()
	old, oldPause := runTool, mergePause
	runTool, mergePause = w.tool, 0
	t.Cleanup(func() { runTool, mergePause = old, oldPause })
	var o, e strings.Builder
	code := cli.Drive(rootWith(func() (api, error) { return w, nil }), append([]string{"merge"}, args...), &o, &e)
	return code, o.String() + e.String()
}

func secComment(i int, who, body, created, updated string) map[string]any {
	return map[string]any{"body": body, "html_url": fmt.Sprintf("https://x/c/%d", i),
		"user": map[string]string{"login": who}, "created_at": created, "updated_at": updated,
		"node_id": fmt.Sprintf("N%d", i)}
}

// F5. "Written by the token's account" is read from `user`, which names who
// CREATED the comment. Anyone with write access to the repository can edit that
// comment's body afterwards; the REST answer still names the creator. An edited
// comment is not evidence of what the account wrote.
func TestSecACommentEditedAfterItWasPostedIsNotTrustedOnItsAuthorAlone(t *testing.T) {
	w := &secWorld{mergeWorld: &mergeWorld{prs: []mergePR{green("acme/a", 7)}}}
	w.comments = []map[string]any{secComment(0, "me", summary(headSHA, "1 agent, opus", "MERGE-OK"),
		"2026-12-01T10:00:00Z", "2026-12-09T23:00:00Z")}
	code, out := w.drive(t, "--orgs", "acme", "--max", "5", "--review-from-comments")
	if w.merged() != 0 {
		t.Errorf("merged (exit %d) on a comment whose body changed after creation; nothing read says who changed it\n%s", code, out)
	}
}

// F6. Anyone who may comment can veto the merge: past 1000 comments the
// account's own approval is never looked at (UNREAD, exit 2, 10 requests a run).
func TestSecAFloodOfForeignCommentsDoesNotHideTheAccountsOwnApproval(t *testing.T) {
	w := &secWorld{mergeWorld: &mergeWorld{prs: []mergePR{green("acme/a", 7)}}}
	for i := range reviewPages * 100 {
		w.comments = append(w.comments, secComment(i, "stranger", "+1", "t", "t"))
	}
	w.comments = append(w.comments, secComment(len(w.comments), "me", summary(headSHA, "1 agent, opus", "MERGE-OK"), "t", "t"))
	code, out := w.drive(t, "--orgs", "acme", "--max", "5", "--review-from-comments")
	if w.merged() != 1 {
		t.Errorf("exit %d after %d comment requests: the approval was not found\n%s", code, w.pages, out)
	}
}

// Controls: these PASS, and say what the review could NOT break.
func TestSecControlsThatHold(t *testing.T) {
	ok := summary(headSHA, "1 agent, opus", "MERGE-OK")
	// A null user (deleted account), a bot homonym, a login that only LOOKS equal.
	for name, user := range map[string]any{
		"null user":     nil,
		"bot suffix":    map[string]string{"login": "me[bot]"},
		"empty login":   map[string]string{"login": ""},
		"kelvin sign":   map[string]string{"login": "Ke"},
		"padded":        map[string]string{"login": "me "},
		"longer prefix": map[string]string{"login": "me-too"},
	} {
		w := &secWorld{mergeWorld: &mergeWorld{prs: []mergePR{green("acme/a", 7)}}}
		w.comments = []map[string]any{{"body": ok, "html_url": "https://x/c/0", "user": user, "created_at": "t", "updated_at": "t"}}
		if _, out := w.drive(t, "--orgs", "acme", "--max", "5", "--review-from-comments"); w.merged() != 0 {
			t.Errorf("%s: a foreign comment authorised a merge\n%s", name, out)
		}
	}
	// The SHA must be the whole token.
	for name, sha := range map[string]string{
		"41 hex, head as prefix": headSHA + "0",
		"41 hex, head as suffix": "0" + headSHA,
		"39 hex":                 headSHA[1:],
		"split by a space":       headSHA[:20] + " " + headSHA[20:],
		"fullwidth digit":        "０" + headSHA[1:],
	} {
		if isApproval(summary(sha, "a", "MERGE-OK"), headSHA) {
			t.Errorf("%s: %q approves %s", name, sha, headSHA)
		}
	}
	// An approval on the second page is found; the url goes to ghmerge as ONE
	// argument, right after --review, even when it looks like a flag.
	w := &secWorld{mergeWorld: &mergeWorld{prs: []mergePR{green("acme/a", 7)}}}
	for i := range 150 {
		w.comments = append(w.comments, secComment(i, "stranger", ok, "t", "t"))
	}
	c := secComment(150, "me", ok, "t", "t")
	c["html_url"] = "--no-review=x; rm -rf ~"
	w.comments = append(w.comments, c)
	w.drive(t, "--orgs", "acme", "--max", "5", "--review-from-comments")
	if got := strings.Join(w.lastGhmergeArgs, "|"); got != "--delete-branch|--review|--no-review=x; rm -rf ~|acme/a|7" {
		t.Errorf("ghmerge argv: %s", got)
	}
}
