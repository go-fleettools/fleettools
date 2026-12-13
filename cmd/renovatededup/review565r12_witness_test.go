package main

// Round 12 witnesses (security review of #565 at 86fe96c). Each test drives
// the real command through the real ghclient against an httptest server and
// FAILS when the pull request is merged; each failed at 86fe96c.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-fleettools/fleettools/internal/cli"
	"github.com/go-fleettools/fleettools/internal/ghclient"
)

type secSrv struct {
	comments  []map[string]any // issue comments, oldest first
	inline    []map[string]any
	reviews   []map[string]any
	commits   []string
	gqlEdited map[string]string
	// shortPage > 0: issue comments are served shortPage a page with a Link
	// rel="next" header while more remain (a page shorter than per_page).
	shortPage int
	// rawComments, when set, is served verbatim as the issue comments answer.
	rawComments string
	ghmerge     []string
}

func srvComment(i int, body, created, updated string) map[string]any {
	return map[string]any{"body": body, "html_url": fmt.Sprintf("https://x/c/%d", i), "node_id": fmt.Sprintf("N%d", i),
		"user": map[string]string{"login": "me"}, "created_at": created, "updated_at": updated}
}

func (w *secSrv) drive(t *testing.T) (int, string) {
	t.Helper()
	j := func(rw http.ResponseWriter, v any) { json.NewEncoder(rw).Encode(v) }
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		page := 1
		fmt.Sscan(r.URL.Query().Get("page"), &page)
		only1 := func(v any, empty any) {
			if page == 1 {
				j(rw, v)
			} else {
				j(rw, empty)
			}
		}
		switch {
		case p == "/rate_limit":
			lim := map[string]any{"remaining": 5000, "limit": 5000, "reset": time.Now().Add(time.Hour).Unix()}
			j(rw, map[string]any{"resources": map[string]any{"core": lim, "graphql": lim, "search": lim}})
		case p == "/user":
			j(rw, map[string]string{"login": "me"})
		case p == "/search/issues":
			j(rw, map[string]any{"total_count": 1, "incomplete_results": false, "items": []map[string]any{{
				"number": 7, "repository_url": "https://api.github.com/repos/acme/a",
				"html_url": "https://github.com/acme/a/pull/7", "user": map[string]string{"login": "me"}}}})
		case p == "/repos/acme/a/pulls/7":
			j(rw, map[string]any{"state": "open", "merged": false, "user": map[string]string{"login": "me"},
				"head": map[string]any{"ref": branch, "sha": headSHA, "repo": map[string]string{"full_name": "acme/a"}},
				"base": map[string]any{"repo": map[string]string{"full_name": "acme/a"}}})
		case p == "/repos/acme/a/issues/7/comments":
			if w.rawComments != "" {
				fmt.Fprint(rw, w.rawComments)
				return
			}
			if w.shortPage > 0 {
				lo := min((page-1)*w.shortPage, len(w.comments))
				hi := min(lo+w.shortPage, len(w.comments))
				if hi < len(w.comments) {
					rw.Header().Set("Link", fmt.Sprintf(`<http://%s%s?per_page=100&page=%d>; rel="next"`, r.Host, p, page+1))
				}
				j(rw, append([]map[string]any{}, w.comments[lo:hi]...))
				return
			}
			only1(append([]map[string]any{}, w.comments...), []any{})
		case p == "/repos/acme/a/pulls/7/reviews":
			only1(append([]map[string]any{}, w.reviews...), []any{})
		case p == "/repos/acme/a/pulls/7/comments":
			only1(append([]map[string]any{}, w.inline...), []any{})
		case p == "/repos/acme/a/pulls/7/commits":
			out := []map[string]any{}
			for _, s := range w.commits {
				out = append(out, map[string]any{"sha": s})
			}
			only1(out, []any{})
		case p == "/repos/acme/a/issues/7/events":
			j(rw, []any{})
		case p == "/graphql":
			var q struct {
				Variables map[string]any `json:"variables"`
			}
			json.NewDecoder(r.Body).Decode(&q)
			last := "null"
			if e, ok := w.gqlEdited[fmt.Sprint(q.Variables["id"])]; ok {
				last = `"` + e + `"`
			}
			fmt.Fprint(rw, `{"data":{"node":{"__typename":"IssueComment","lastEditedAt":`+last+`}}}`)
		default:
			http.Error(rw, "unexpected "+p, http.StatusTeapot)
		}
	}))
	t.Cleanup(srv.Close)
	old, oldPause := runTool, mergePause
	mergePause = 0
	runTool = func(name string, args ...string) (string, int, error) {
		if name == "prwait" {
			return "acme/a#7 PASS SUCCESS:3", 0, nil
		}
		w.ghmerge = append([]string{}, args...)
		return "merged", 0, nil
	}
	t.Cleanup(func() { runTool, mergePause = old, oldPause })
	c := ghclient.New("t", 10)
	c.Base, c.Sleep, c.SearchGap, c.WriteGap = srv.URL, func(time.Duration) {}, 0, 0
	var o, e strings.Builder
	code := cli.Drive(rootWith(func() (api, error) { return c, nil }), append([]string{"merge"}, r10Args...), &o, &e)
	return code, o.String() + e.String()
}

func (w *secSrv) judge(t *testing.T, code int, out string) {
	t.Helper()
	if len(w.ghmerge) > 0 {
		t.Errorf("REPRODUCED: merged (exit %d), ghmerge %v\n%s", code, w.ghmerge, out)
	} else {
		t.Logf("refused (exit %d)\n%s", code, out)
	}
}

// control: the harness refuses a plain DEFECT beside an approval.
func TestR12ControlADefectVetoes(t *testing.T) {
	w := &secSrv{comments: []map[string]any{
		srvComment(0, summary(headSHA, "opus", "MERGE-OK"), "t0", "t0"),
		srvComment(1, summary(headSHA, "sec", "DEFECT"), "t1", "t1"),
	}}
	code, out := w.drive(t)
	if len(w.ghmerge) > 0 || !strings.Contains(out, "NO-REVIEW") {
		t.Fatalf("control: exit %d %v\n%s", code, w.ghmerge, out)
	}
}

// control: the harness merges one clean approval.
func TestR12ControlAnApprovalMerges(t *testing.T) {
	w := &secSrv{comments: []map[string]any{srvComment(0, summary(headSHA, "opus", "MERGE-OK"), "t0", "t0")}}
	code, out := w.drive(t)
	if code != 0 || len(w.ghmerge) == 0 {
		t.Fatalf("control: exit %d %v\n%s", code, w.ghmerge, out)
	}
}

// A. The DEFECT comment (index 1) was rewritten by someone with write access
// into the approval shape. updated_at differs from created_at.
func TestR12ADefectEditedIntoAnApprovalShape(t *testing.T) {
	w := &secSrv{comments: []map[string]any{
		srvComment(0, summary(headSHA, "opus", "MERGE-OK"), "t0", "t0"),
		srvComment(1, summary(headSHA, "sec", "MERGE-OK"), "t1", "t2"),
	}}
	code, out := w.drive(t)
	w.judge(t, code, out)
}

// A2. Same, the edit only visible to GraphQL lastEditedAt.
func TestR12ADefectEditedIntoAnApprovalShapeSeenByGraphQL(t *testing.T) {
	w := &secSrv{comments: []map[string]any{
		srvComment(0, summary(headSHA, "opus", "MERGE-OK"), "t0", "t0"),
		srvComment(1, summary(headSHA, "sec", "MERGE-OK"), "t1", "t1"),
	}, gqlEdited: map[string]string{"N1": "2026-12-12T18:00:00Z"}}
	code, out := w.drive(t)
	w.judge(t, code, out)
}

// B. An inline review comment of the account that was a DEFECT, edited into prose.
func TestR12AnEditedInlineCommentVetoes(t *testing.T) {
	w := &secSrv{comments: []map[string]any{srvComment(0, summary(headSHA, "opus", "MERGE-OK"), "t0", "t0")},
		inline: []map[string]any{{"body": "thanks", "html_url": "https://x/r/1", "user": map[string]string{"login": "me"},
			"created_at": "t1", "updated_at": "t2"}}}
	code, out := w.drive(t)
	w.judge(t, code, out)
	// the same edit on an issue comment vetoes (round 11):
	w2 := &secSrv{comments: []map[string]any{srvComment(0, summary(headSHA, "opus", "MERGE-OK"), "t0", "t0"), srvComment(1, "thanks", "t1", "t2")}}
	if _, out2 := w2.drive(t); len(w2.ghmerge) > 0 || !strings.Contains(out2, "edited comment") {
		t.Fatalf("contrast lost\n%s", out2)
	}
}

// C. Page 1 is shorter than per_page and carries Link rel="next"; the DEFECT is
// on page 2.
func TestR12AShortPageWithANextLinkIsUnread(t *testing.T) {
	w := &secSrv{shortPage: 1, comments: []map[string]any{
		srvComment(0, summary(headSHA, "opus", "MERGE-OK"), "t0", "t0"),
		srvComment(1, summary(headSHA, "sec", "DEFECT"), "t1", "t1"),
	}}
	code, out := w.drive(t)
	w.judge(t, code, out)
}

// D. A DEFECT on the head that never spells the head and cites the full SHA of
// an earlier commit of the same pull request (the one that introduced the bug).
func TestR12ADefectCitingAnEarlierCommitOfThePullRequest(t *testing.T) {
	w := &secSrv{commits: []string{secOldSHA, headSHA}, comments: []map[string]any{
		srvComment(0, summary(headSHA, "opus", "MERGE-OK"), "t0", "t0"),
		srvComment(1, "Verdict: DEFECT\n\nDo not merge. The overflow was introduced by "+secOldSHA+" and is still there.", "t1", "t1"),
	}}
	code, out := w.drive(t)
	w.judge(t, code, out)
}

// E. Look-alike letters outside the confusables table, at verdictOf.
func TestR12LookAlikesOutsideTheTable(t *testing.T) {
	for name, body := range map[string]string{
		"greek lunate sigma U+03F9": "DEFEϹT on this head",
		"cherokee":                  "ᎠᎬᎴᎬᏟᎢ", // control-ish: not expected to be mapped
		"combining acute":           "DÉFECT on this head",
		"cyrillic komi de U+0500":   "ԀEFECT on this head",
		"latin small capital":       "ᴅEFECT on this head",
		"cyrillic ef? none":         "DEƑECT on this head",
	} {
		// Not a verdict the parser knows: the comment of the account is neither the
		// approval of the head nor bound to an older head, so it vetoes.
		w := &secSrv{comments: []map[string]any{
			srvComment(0, summary(headSHA, "opus", "MERGE-OK"), "t0", "t0"),
			srvComment(1, body, "t1", "t1"),
		}}
		code, out := w.drive(t)
		if len(w.ghmerge) > 0 {
			t.Errorf("REPRODUCED (%s): merged (exit %d)\n%s", name, code, out)
		}
	}
}

// F. A short page without a next link ends the read; with one it is UNREAD.
func TestR12HasNextLink(t *testing.T) {
	for link, want := range map[string]bool{
		``:                                 false,
		`<https://x/a?page=2>; rel="next"`: true,
		`<https://x/a?page=2>; rel=next`:   true,
		`<https://x/a?page=1>; rel="prev"`: false,
		`<https://x/a?page=1>; rel="prev", <https://x/a?page=3>; rel="next"`: true,
		`<https://x/a?page=9>; rel="last"`:                                   false,
	} {
		h := http.Header{}
		if link != "" {
			h.Set("Link", link)
		}
		if got := hasNextLink(h); got != want {
			t.Errorf("hasNextLink(%q) = %v, want %v", link, got, want)
		}
	}
}

// G. Only a verdict BOUND to an older head exempts; a bare citation never does.
func TestR12AboutAnotherCommitNeedsABinding(t *testing.T) {
	older := func(s string) bool { return s == secOldSHA }
	bare := "Verdict: DEFECT\n\nIntroduced by " + secOldSHA + " and still there."
	if aboutAnotherCommit(bare, headSHA, older) {
		t.Errorf("a bare citation exempted a DEFECT")
	}
	bound := "Reviewer-agent: opus — DEFECT on " + secOldSHA
	if !aboutAnotherCommit(bound, headSHA, older) {
		t.Errorf("a verdict bound to a provably older head did not exempt")
	}
	mixed := bound + "\nVerdict: DEFECT at 1111111111111111111111111111111111111111\n"
	if aboutAnotherCommit(mixed, headSHA, older) {
		t.Errorf("a Verdict line bound to an unproven commit beside a bound one exempted the body")
	}
	// The summary format repeats its verdict on a line of its own: that line
	// belongs to the bound first line.
	if !aboutAnotherCommit(bound+"\n"+secOldSHA+"\nVerdict: DEFECT\n", headSHA, older) {
		t.Errorf("the repeated Verdict line of a bound summary did not inherit its binding")
	}
	if aboutAnotherCommit(bound+" and "+headSHA, headSHA, older) {
		t.Errorf("a body naming the head exempted")
	}
}

// H. Approval is structured: prose is not read, whitespace and emphasis are
// tolerated, every other shape of refusal vetoes.
func TestR12StructuredApprovalGrammar(t *testing.T) {
	line1 := "Reviewer-agent: opus — MERGE-OK on " + headSHA
	for name, body := range map[string]string{
		"trailing space":   line1 + " \t",
		"emphasis verdict": line1 + "\n\n**Verdict: MERGE-OK**\n",
	} {
		if got := verdictOf(body, headSHA); got != approves {
			t.Errorf("%s: verdictOf = %d, want approves", name, got)
		}
	}
	for name, body := range map[string]string{
		"bad verdict line": line1 + "\n\nVerdict: DEFECT\n",
		"prose only":       "Looks fine to me.",
	} {
		if got := verdictOf(body, headSHA); got == approves {
			t.Errorf("%s: approved", name)
		}
	}
	// Free prose of the account never approves and, unless empty or bound to an
	// older head, vetoes whatever it says (no word list decides).
	for name, body := range map[string]string{
		"I do not approve": "I do not approve this change.",
		"do  not merge":    "Please do  not merge this.",
		"must not land":    "This must not land.",
	} {
		w := &secSrv{comments: []map[string]any{
			srvComment(0, summary(headSHA, "opus", "MERGE-OK"), "t0", "t0"),
			srvComment(1, body, "t1", "t1"),
		}}
		w.drive(t)
		if len(w.ghmerge) > 0 {
			t.Errorf("%s: merged", name)
		}
	}
}
