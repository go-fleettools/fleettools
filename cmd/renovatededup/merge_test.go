package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/go-fleettools/fleettools/internal/cli"
	"github.com/go-fleettools/fleettools/internal/ghclient"
)

// mergePR is one pull request of the fake GitHub, with what the fake prwait and
// ghmerge answer about it.
type mergePR struct {
	repo   string // owner/name
	n      int
	author string
	ref    string // head branch; "" means the dedup branch
	fork   bool   // the head lives in another repository
	waitSt int
	waitTx string
	mergSt int
	mergTx string

	comments []string // bodies, oldest first; html_url is "https://x/c/<index>"
}

const headSHA = "0123456789abcdef0123456789abcdef01234567"

type mergeWorld struct {
	prs        []mergePR
	incomplete bool
	searchErr  error
	userErr    error
	queries    []string
	calls      []string // "prwait R N" and "ghmerge R N", in order
	toolErr    error

	lastGhmergeArgs []string

	searchStatus       int    // non-zero: the search answers this status
	searchBody         string // non-empty: the search answers this body
	badRepoURL         string // non-empty: the first item names this repository_url
	pullErr            error
	pullStatus         int // non-zero: GET pull request answers this status
	pullGets           int
	commentAuthors     map[int]string // comment index -> author login (default "me", the token's account)
	commentEdits       map[int]string // comment index -> updated_at (created_at is always "t0")
	commentsErr        error
	commentsIgnorePage bool // every page answers page 1
	commentsStatus     int  // non-zero: GET comments answers this status
	mergedAfter        bool // GET pull request says it is merged (ghmerge failed after merging)

	commentNodes map[int]string    // comment index -> node_id ("" = the field is empty; default "N<index>")
	gqlEdited    map[string]string // node id -> lastEditedAt (absent = null)
	gqlErr       error
	gqlRaw       string   // non-empty: GraphQL answers this body
	gqlCalls     []string // the node ids asked about, in order

	commentCreated    map[int]string   // comment index -> created_at ("" = the field is empty)
	prReviews         []map[string]any // GET pulls/N/reviews answers these (every PR), paged
	reviewsErr        error
	reviewsStatus     int  // non-zero: GET reviews answers this status
	reviewsIgnorePage bool // every page answers page 1

	prInline         []map[string]any // GET pulls/N/comments (inline review comments), paged
	prCommitSHAs     []string         // GET pulls/N/commits answers these (older heads of every PR)
	inlineErr        error
	inlineStatus     int  // non-zero: GET inline comments answers this status
	inlineIgnorePage bool // every page answers page 1
}

func (w *mergeWorld) Do(method, path string, _ any) (*ghclient.Response, error) {
	u, err := url.Parse(path)
	if err != nil {
		return nil, err
	}
	reply := func(v any) (*ghclient.Response, error) {
		b, _ := json.Marshal(v)
		return &ghclient.Response{Status: http.StatusOK, Body: b}, nil
	}
	switch {
	case method == http.MethodGet && u.Path == "user":
		if w.userErr != nil {
			return nil, w.userErr
		}
		return reply(map[string]string{"login": "me"})
	case method == http.MethodGet && u.Path == "search/issues":
		if w.searchErr != nil {
			return nil, w.searchErr
		}
		if w.searchStatus != 0 {
			return &ghclient.Response{Status: w.searchStatus, Body: []byte(`{}`)}, nil
		}
		if w.searchBody != "" {
			return &ghclient.Response{Status: http.StatusOK, Body: []byte(w.searchBody)}, nil
		}
		q := u.Query().Get("q")
		w.queries = append(w.queries, q)
		var items []map[string]any
		for _, p := range w.prs {
			if !strings.Contains(q, "org:"+strings.Split(p.repo, "/")[0]+" ") && !strings.HasSuffix(q, "org:"+strings.Split(p.repo, "/")[0]) {
				continue
			}
			items = append(items, map[string]any{
				"number":         p.n,
				"repository_url": "https://api.github.com/repos/" + p.repo,
				"html_url":       fmt.Sprintf("https://github.com/%s/pull/%d", p.repo, p.n),
				"user":           map[string]string{"login": p.author},
			})
		}
		if w.badRepoURL != "" && len(items) > 0 {
			items[0]["repository_url"] = w.badRepoURL
		}
		return reply(map[string]any{"total_count": len(items), "incomplete_results": w.incomplete, "items": items})
	case method == http.MethodGet && strings.Contains(u.Path, "/issues/") && strings.HasSuffix(u.Path, "/comments"):
		if w.commentsErr != nil {
			return nil, w.commentsErr
		}
		if w.commentsStatus != 0 {
			return &ghclient.Response{Status: w.commentsStatus, Body: []byte(`{}`)}, nil
		}
		for _, p := range w.prs {
			if u.Path == fmt.Sprintf("repos/%s/issues/%d/comments", p.repo, p.n) {
				cs := []map[string]any{} // GitHub answers [] for an empty page, never null
				page, per := 1, 100
				fmt.Sscan(u.Query().Get("page"), &page)
				if w.commentsIgnorePage {
					page = 1
				}
				fmt.Sscan(u.Query().Get("per_page"), &per)
				lo := min((page-1)*per, len(p.comments))
				hi := min(lo+per, len(p.comments))
				for i := lo; i < hi; i++ {
					b := p.comments[i]
					who := "me"
					if a, ok := w.commentAuthors[i]; ok {
						who = a
					}
					created, updated := "t0", "t0"
					if c, ok := w.commentCreated[i]; ok {
						created = c
					}
					if e, ok := w.commentEdits[i]; ok {
						updated = e
					}
					node := fmt.Sprintf("N%d", i)
					if n, ok := w.commentNodes[i]; ok {
						node = n
					}
					cm := map[string]any{"body": b, "html_url": fmt.Sprintf("https://x/c/%d", i), "user": map[string]string{"login": who}, "node_id": node,
						"created_at": created, "updated_at": updated}
					if who != "me" && !strings.EqualFold(who, "me") {
						cm["author_association"] = "NONE" // round 13: a stranger is told apart by its association
					}
					cs = append(cs, cm)
				}
				return reply(cs)
			}
		}
		return &ghclient.Response{Status: http.StatusNotFound, Body: []byte(`{}`)}, nil
	case method == http.MethodGet && strings.Contains(u.Path, "/pulls/") && strings.HasSuffix(u.Path, "/comments"):
		if w.inlineErr != nil {
			return nil, w.inlineErr
		}
		if w.inlineStatus != 0 {
			return &ghclient.Response{Status: w.inlineStatus, Body: []byte(`{}`)}, nil
		}
		page, per := 1, 100
		fmt.Sscan(u.Query().Get("page"), &page)
		fmt.Sscan(u.Query().Get("per_page"), &per)
		if w.inlineIgnorePage {
			page = 1
		}
		lo := min((page-1)*per, len(w.prInline))
		hi := min(lo+per, len(w.prInline))
		return reply(append([]map[string]any{}, w.prInline[lo:hi]...))
	case method == http.MethodGet && strings.Contains(u.Path, "/pulls/") && strings.HasSuffix(u.Path, "/commits"):
		page := 1
		fmt.Sscan(u.Query().Get("page"), &page)
		out := []map[string]any{}
		if page == 1 {
			for _, sha := range w.prCommitSHAs {
				out = append(out, map[string]any{"sha": sha})
			}
		}
		return reply(out)
	case method == http.MethodGet && strings.Contains(u.Path, "/pulls/") && strings.HasSuffix(u.Path, "/reviews"):
		if w.reviewsErr != nil {
			return nil, w.reviewsErr
		}
		if w.reviewsStatus != 0 {
			return &ghclient.Response{Status: w.reviewsStatus, Body: []byte(`{}`)}, nil
		}
		page, per := 1, 100
		fmt.Sscan(u.Query().Get("page"), &page)
		fmt.Sscan(u.Query().Get("per_page"), &per)
		if w.reviewsIgnorePage {
			page = 1
		}
		lo := min((page-1)*per, len(w.prReviews))
		hi := min(lo+per, len(w.prReviews))
		return reply(append([]map[string]any{}, w.prReviews[lo:hi]...))
	case method == http.MethodGet && strings.Contains(u.Path, "/pulls/"):
		w.pullGets++
		if w.pullErr != nil {
			return nil, w.pullErr
		}
		if w.pullStatus != 0 {
			return &ghclient.Response{Status: w.pullStatus, Body: []byte(`{}`)}, nil
		}
		for _, p := range w.prs {
			if u.Path == fmt.Sprintf("repos/%s/pulls/%d", p.repo, p.n) {
				ref := p.ref
				if ref == "" {
					ref = branch
				}
				head := p.repo
				if p.fork {
					head = "stranger/" + strings.Split(p.repo, "/")[1]
				}
				st := "open"
				if w.mergedAfter && len(w.lastGhmergeArgs) > 0 {
					st = "closed"
				}
				return reply(map[string]any{
					"state":  st,
					"merged": st == "closed",
					"user":   map[string]string{"login": p.author},
					"head":   map[string]any{"ref": ref, "sha": headSHA, "repo": map[string]string{"full_name": head}},
					"base":   map[string]any{"repo": map[string]string{"full_name": p.repo}},
				})
			}
		}
		return &ghclient.Response{Status: http.StatusNotFound, Body: []byte(`{}`)}, nil
	}
	return nil, fmt.Errorf("fake: unexpected %s %s", method, path)
}

// GraphQL answers the one question the merge path asks: IssueComment.lastEditedAt
// of a node id "N<index>". gqlEdited gives a node its edit time, gqlErr and
// gqlRaw break the answer.
func (w *mergeWorld) GraphQL(q string, vars map[string]any) ([]byte, error) {
	w.gqlCalls = append(w.gqlCalls, fmt.Sprint(vars["id"]))
	if w.gqlRaw != "" {
		// an error beside a body that reads as "not edited" must still refuse
		return []byte(w.gqlRaw), w.gqlErr
	}
	if w.gqlErr != nil {
		return nil, w.gqlErr
	}
	if !strings.Contains(q, "lastEditedAt") {
		return nil, errors.New("fake: the merge path asks GraphQL only for lastEditedAt")
	}
	last := "null"
	if e, ok := w.gqlEdited[fmt.Sprint(vars["id"])]; ok {
		last = `"` + e + `"`
	}
	return []byte(`{"data":{"node":{"__typename":"IssueComment","lastEditedAt":` + last + `}}}`), nil
}

// tool is the fake prwait / ghmerge.
func (w *mergeWorld) tool(name string, args ...string) (string, int, error) {
	if w.toolErr != nil {
		return "", 0, w.toolErr
	}
	var repo, num string
	switch name {
	case "prwait":
		for i, a := range args {
			if a == "-repo" {
				repo = args[i+1]
			}
		}
		num = args[len(args)-1]
	case "ghmerge":
		w.lastGhmergeArgs = args
		repo, num = args[len(args)-2], args[len(args)-1]
	default:
		return "", 2, fmt.Errorf("fake: unexpected tool %s", name)
	}
	w.calls = append(w.calls, name+" "+repo+" "+num)
	for _, p := range w.prs {
		if p.repo == repo && fmt.Sprint(p.n) == num {
			if name == "prwait" {
				return p.waitTx, p.waitSt, nil
			}
			return p.mergTx, p.mergSt, nil
		}
	}
	return "no such pull request", 2, nil
}

func (w *mergeWorld) drive(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	old, oldPause := runTool, mergePause
	runTool, mergePause = w.tool, 0
	t.Cleanup(func() { runTool, mergePause = old, oldPause })
	var o, e strings.Builder
	code := cli.Drive(rootWith(func() (api, error) { return w, nil }), append([]string{"merge"}, args...), &o, &e)
	return code, o.String(), e.String()
}

func green(repo string, n int) mergePR {
	return mergePR{repo: repo, n: n, author: "me",
		waitSt: 0, waitTx: fmt.Sprintf("%s#%d PASS SUCCESS:3", repo, n),
		mergTx: fmt.Sprintf("merged %s#%d", repo, n)}
}

func (w *mergeWorld) merged() int {
	n := 0
	for _, c := range w.calls {
		if strings.HasPrefix(c, "ghmerge ") {
			n++
		}
	}
	return n
}

func TestAGreenPullRequestIsMergedAndTheBranchDeleted(t *testing.T) {
	w := &mergeWorld{prs: []mergePR{green("acme/a", 7)}}
	code, out, errs := w.drive(t, "--orgs", "acme", "--max", "5")
	if code != 0 {
		t.Fatalf("exit %d, want 0\n%s\n%s", code, out, errs)
	}
	if !strings.Contains(out, "acme/a#7  MERGED") {
		t.Fatalf("no MERGED line:\n%s", out)
	}
	if got := strings.Join(w.calls, "|"); got != "prwait acme/a 7|ghmerge acme/a 7" {
		t.Fatalf("calls = %s (prwait must judge before ghmerge merges)", got)
	}
	// ghmerge deletes the head branch by default; the command must not turn
	// that off, and must not pass anything that weakens its gate.
	for _, a := range w.lastGhmergeArgs {
		if strings.HasPrefix(a, "--waive") || a == "--delete-branch=false" || strings.HasPrefix(a, "--no-release") || strings.HasPrefix(a, "--issues-waiver") {
			t.Fatalf("ghmerge was given %q", a)
		}
	}
}

func TestTheSearchNamesTheBranchTheOrgTheAuthorAndOpenPRs(t *testing.T) {
	w := &mergeWorld{}
	if code, out, _ := w.drive(t, "--orgs", "acme", "--max", "5"); code != 0 {
		t.Fatalf("exit %d\n%s", code, out)
	}
	if len(w.queries) != 1 {
		t.Fatalf("queries = %q", w.queries)
	}
	for _, want := range []string{"is:pr", "is:open", "org:acme", "head:" + branch, "author:me"} {
		if !strings.Contains(w.queries[0], want) {
			t.Errorf("query %q lacks %q", w.queries[0], want)
		}
	}
}

func TestAPendingPullRequestIsNotMergedAndExitsOne(t *testing.T) {
	p := green("acme/a", 1)
	p.waitSt, p.waitTx = 1, "acme/a#1 TIMEOUT after 1s — 2 of 3 running (test, lint)"
	w := &mergeWorld{prs: []mergePR{p}}
	code, out, _ := w.drive(t, "--orgs", "acme", "--max", "5")
	if code != 1 || w.merged() != 0 || !strings.Contains(out, "acme/a#1  PENDING") {
		t.Fatalf("exit %d, merged %d\n%s", code, w.merged(), out)
	}
}

func TestARedPullRequestIsNotMergedAndExitsTwo(t *testing.T) {
	p := green("acme/a", 1)
	p.waitSt, p.waitTx = 1, "acme/a#1 FAIL test=failure"
	w := &mergeWorld{prs: []mergePR{p}}
	code, out, _ := w.drive(t, "--orgs", "acme", "--max", "5")
	if code != 2 || w.merged() != 0 || !strings.Contains(out, "acme/a#1  RED") {
		t.Fatalf("exit %d, merged %d\n%s", code, w.merged(), out)
	}
}

func TestZeroChecksIsNotGreen(t *testing.T) {
	p := green("acme/a", 1)
	p.waitSt, p.waitTx = 1, "acme/a#1 TIMEOUT after 1s — 0 checks, want at least 1"
	w := &mergeWorld{prs: []mergePR{p}}
	code, out, _ := w.drive(t, "--orgs", "acme", "--max", "5")
	if code != 1 || w.merged() != 0 || !strings.Contains(out, "acme/a#1  NO-CHECKS") {
		t.Fatalf("exit %d, merged %d\n%s", code, w.merged(), out)
	}
}

func TestAConflictingPullRequestIsNotMergedAndExitsTwo(t *testing.T) {
	p := green("acme/a", 1)
	p.waitSt, p.waitTx = 1, "acme/a#1 FAIL CONFLICTING — rebase it; any green ticks it shows are from the old base"
	w := &mergeWorld{prs: []mergePR{p}}
	code, out, _ := w.drive(t, "--orgs", "acme", "--max", "5")
	if code != 2 || w.merged() != 0 || !strings.Contains(out, "acme/a#1  CONFLICTING") {
		t.Fatalf("exit %d, merged %d\n%s", code, w.merged(), out)
	}
}

func TestAHeadThatMovedIsPendingNotAVerdict(t *testing.T) {
	p := green("acme/a", 1)
	p.waitSt, p.waitTx = 1, "acme/a#1 MOVED @e87aa0a -> @2baff07 — the head changed while waiting"
	w := &mergeWorld{prs: []mergePR{p}}
	code, out, _ := w.drive(t, "--orgs", "acme", "--max", "5")
	if code != 1 || w.merged() != 0 || !strings.Contains(out, "PENDING") {
		t.Fatalf("exit %d\n%s", code, out)
	}
}

func TestAPullRequestByAnotherAuthorIsNeverTouched(t *testing.T) {
	p := green("acme/a", 1)
	p.author = "somebody-else"
	w := &mergeWorld{prs: []mergePR{p}}
	code, out, _ := w.drive(t, "--orgs", "acme", "--max", "5")
	if code != 0 || len(w.calls) != 0 || w.pullGets != 0 {
		t.Fatalf("exit %d, calls %q, pull reads %d (it is not ours: not even read)\n%s", code, w.calls, w.pullGets, out)
	}
	if !strings.Contains(out, "SKIP") || !strings.Contains(out, "somebody-else") {
		t.Fatalf("the skip is not reported:\n%s", out)
	}
}

func TestAPullRequestWhoseHeadIsAForkIsNeverTouched(t *testing.T) {
	p := green("acme/a", 1)
	p.fork = true
	w := &mergeWorld{prs: []mergePR{p}}
	code, out, _ := w.drive(t, "--orgs", "acme", "--max", "5")
	if code != 0 || len(w.calls) != 0 || !strings.Contains(out, "SKIP") {
		t.Fatalf("exit %d, calls %q\n%s", code, w.calls, out)
	}
}

func TestAPullRequestFromAnotherBranchIsNeverTouched(t *testing.T) {
	p := green("acme/a", 1)
	p.ref = "renovate-dedup-preset-evil"
	w := &mergeWorld{prs: []mergePR{p}}
	code, out, _ := w.drive(t, "--orgs", "acme", "--max", "5")
	if code != 0 || len(w.calls) != 0 || !strings.Contains(out, "SKIP") {
		t.Fatalf("exit %d, calls %q\n%s", code, w.calls, out)
	}
}

func TestMaxCapsTheMergesAndTheRestIsWorkLeft(t *testing.T) {
	w := &mergeWorld{prs: []mergePR{green("acme/a", 1), green("acme/b", 2), green("acme/c", 3)}}
	code, out, _ := w.drive(t, "--orgs", "acme", "--max", "2")
	if code != 1 || w.merged() != 2 {
		t.Fatalf("exit %d, merged %d, want 1 and 2\n%s", code, w.merged(), out)
	}
	if strings.Contains(strings.Join(w.calls, "|"), "acme/c") {
		t.Fatalf("the third was judged or merged past the cap: %q", w.calls)
	}
	if !strings.Contains(out, "acme/c#3  NOT-VISITED") {
		t.Fatalf("the PR left past the cap is not listed:\n%s", out)
	}
}

func TestOnlyMergesCountAgainstTheCap(t *testing.T) {
	pend := green("acme/a", 1)
	pend.waitSt, pend.waitTx = 1, "acme/a#1 TIMEOUT after 1s — 1 of 3 running (test)"
	w := &mergeWorld{prs: []mergePR{pend, green("acme/b", 2), green("acme/c", 3)}}
	code, out, _ := w.drive(t, "--orgs", "acme", "--max", "2")
	if w.merged() != 2 || code != 1 {
		t.Fatalf("exit %d, merged %d, want 1 and 2\n%s", code, w.merged(), out)
	}
}

func TestDryRunJudgesButNeverMerges(t *testing.T) {
	w := &mergeWorld{prs: []mergePR{green("acme/a", 1)}}
	code, out, _ := w.drive(t, "--orgs", "acme", "--max", "5", "--dry-run")
	if code != 0 || w.merged() != 0 || !strings.Contains(out, "WOULD-MERGE") {
		t.Fatalf("exit %d, merged %d\n%s", code, w.merged(), out)
	}
}

func TestRedOutranksPending(t *testing.T) {
	pend, red := green("acme/a", 1), green("acme/b", 2)
	pend.waitSt, pend.waitTx = 1, "acme/a#1 TIMEOUT after 1s — 1 of 3 running (test)"
	red.waitSt, red.waitTx = 1, "acme/b#2 FAIL test=failure"
	w := &mergeWorld{prs: []mergePR{pend, red}}
	if code, out, _ := w.drive(t, "--orgs", "acme", "--max", "5"); code != 2 {
		t.Fatalf("exit %d, want 2\n%s", code, out)
	}
}

func TestAPrwaitThatCouldNotReadIsUnreadNotGreen(t *testing.T) {
	p := green("acme/a", 1)
	p.waitSt, p.waitTx = 2, "prwait: gh missing"
	w := &mergeWorld{prs: []mergePR{p}}
	code, out, _ := w.drive(t, "--orgs", "acme", "--max", "5")
	if code != 2 || w.merged() != 0 || !strings.Contains(out, "UNREAD") {
		t.Fatalf("exit %d\n%s", code, out)
	}
}

func TestAQuotaStopsTheRunAndNamesTheRest(t *testing.T) {
	a, b := green("acme/a", 1), green("acme/b", 2)
	a.waitSt, a.waitTx = 3, "the API quota stopped the wait"
	w := &mergeWorld{prs: []mergePR{a, b}}
	code, out, _ := w.drive(t, "--orgs", "acme", "--max", "5")
	if code != 2 || w.merged() != 0 || strings.Contains(strings.Join(w.calls, "|"), "acme/b") {
		t.Fatalf("exit %d, calls %q\n%s", code, w.calls, out)
	}
	if !strings.Contains(out, "acme/b#2  NOT-VISITED") {
		t.Fatalf("the PR not reached is not listed:\n%s", out)
	}
}

func TestAMergeThatGhmergeRefusesIsUnread(t *testing.T) {
	p := green("acme/a", 1)
	p.mergSt, p.mergTx = 1, "refused: required status check is expected"
	w := &mergeWorld{prs: []mergePR{p}}
	code, out, _ := w.drive(t, "--orgs", "acme", "--max", "5")
	if code != 2 || !strings.Contains(out, "acme/a#1  UNREAD") || strings.Contains(out, "MERGED") {
		t.Fatalf("exit %d\n%s", code, out)
	}
}

func TestAToolThatCannotRunIsUnread(t *testing.T) {
	w := &mergeWorld{prs: []mergePR{green("acme/a", 1)}, toolErr: errors.New("prwait: not found")}
	code, out, _ := w.drive(t, "--orgs", "acme", "--max", "5")
	if code != 2 || !strings.Contains(out, "UNREAD") {
		t.Fatalf("exit %d\n%s", code, out)
	}
}

func TestAnIncompleteSearchMergesNothing(t *testing.T) {
	w := &mergeWorld{prs: []mergePR{green("acme/a", 1)}, incomplete: true}
	code, out, _ := w.drive(t, "--orgs", "acme", "--max", "5")
	if code != 2 || len(w.calls) != 0 || !strings.Contains(out, "UNREAD") {
		t.Fatalf("exit %d, calls %q\n%s", code, w.calls, out)
	}
}

func TestASearchThatFailsIsUnread(t *testing.T) {
	w := &mergeWorld{searchErr: errors.New("boom")}
	if code, out, _ := w.drive(t, "--orgs", "acme", "--max", "5"); code != 2 || !strings.Contains(out, "UNREAD") {
		t.Fatalf("exit %d\n%s", code, out)
	}
}

func TestTheReserveStopsTheRun(t *testing.T) {
	w := &mergeWorld{searchErr: &ghclient.ReserveError{}}
	code, out, errs := w.drive(t, "--orgs", "acme,other", "--max", "5")
	if code != 2 || !strings.Contains(errs, "stopped") || strings.Contains(out, "other  UNREAD") {
		t.Fatalf("exit %d\n%s\n%s", code, out, errs)
	}
}

func TestTheUserLookupFailingRefusesTheRun(t *testing.T) {
	w := &mergeWorld{userErr: errors.New("token expired")}
	code, _, errs := w.drive(t, "--orgs", "acme", "--max", "5")
	// The exact wrapped message: a nil-pointer panic recovered by the CLI also
	// exits 2, and its text contains "no" (the survivor at login's err guard).
	if code != 2 || !strings.Contains(errs, "GET user: token expired") || strings.Contains(errs, "nil pointer") {
		t.Fatalf("exit %d: %s", code, errs)
	}
}

func TestMergeRequiresMaxAndOrgs(t *testing.T) {
	for _, args := range [][]string{{"--orgs", "acme"}, {"--max", "3"}, {"--orgs", "acme", "--max", "0"}, {"--orgs", "bad org", "--max", "1"}, {"--orgs", "acme", "--max", "1", "extra"}} {
		w := &mergeWorld{prs: []mergePR{green("acme/a", 1)}}
		if code, _, _ := w.drive(t, args...); code != 2 || len(w.calls) != 0 {
			t.Errorf("%q: exit %d, calls %q", args, code, w.calls)
		}
	}
}

func TestAnAnswerThatIsNotWhatWasAskedForIsUnread(t *testing.T) {
	for name, w := range map[string]*mergeWorld{
		"search HTTP 500":       {searchStatus: http.StatusInternalServerError},
		"search not JSON":       {searchBody: "<html>"},
		"pull request HTTP 500": {prs: []mergePR{green("acme/a", 1)}, pullStatus: http.StatusInternalServerError},
		"pull request error":    {prs: []mergePR{green("acme/a", 1)}, pullErr: errors.New("boom")},
		"repository_url":        {prs: []mergePR{green("acme/a", 1)}, badRepoURL: "https://example.com/acme/a"},
		"repository_url shape":  {prs: []mergePR{green("acme/a", 1)}, badRepoURL: "https://api.github.com/repos/acme"},
		"repository_url name":   {prs: []mergePR{green("acme/a", 1)}, badRepoURL: "https://api.github.com/repos/acme/a b"},
	} {
		code, out, _ := w.drive(t, "--orgs", "acme", "--max", "5")
		if code != 2 || len(w.calls) != 0 || !strings.Contains(out, "UNREAD") {
			t.Errorf("%s: exit %d, calls %q\n%s", name, code, w.calls, out)
		}
		if strings.HasPrefix(name, "repository_url") && w.pullGets != 0 {
			t.Errorf("%s: the pull request was read although its repository is not one", name)
		}
		if name == "pull request error" && !strings.Contains(out, "boom") {
			t.Errorf("%s: the reason is lost:\n%s", name, out)
		}
	}
}

func TestATokenFileThatCannotBeReadRefusesTheMerge(t *testing.T) {
	var o, e strings.Builder
	c := rootWith(func() (api, error) { return nil, errors.New("token file unreadable") })
	if code := cli.Drive(c, []string{"merge", "--orgs", "acme", "--max", "1"}, &o, &e); code != 2 || !strings.Contains(e.String(), "token file unreadable") {
		t.Fatalf("exit %d: %s", code, e.String())
	}
}

func TestClassifyReadsPrwaitsDocumentedOutputs(t *testing.T) {
	for _, c := range []struct {
		out  string
		st   int
		err  error
		want verdict
	}{
		{"a/b#1 PASS SUCCESS:3\n", 0, nil, vGreen},
		{"a/b#1 FAIL test=failure", 1, nil, vRed},
		{"a/b#1 @abc1234 FAIL test=failure\n\nre-run the failed lane: ghrun a/b rerun 99\nlogs: https://example.com\n", 1, nil, vRed},
		{"progress...\na/b#1 @abc1234 TIMEOUT after 1s — 0 checks, want at least 1\nhint: wait", 1, nil, vNoChecks},
		{"a/b#1 FAIL CONFLICTING — rebase it", 1, nil, vConflict},
		{"a/b#1 TIMEOUT after 1s — 1 of 3 running (test)", 1, nil, vPending},
		{"a/b#1 TIMEOUT after 1s — 2 checks, want at least 1", 1, nil, vPending},
		{"a/b#1 TIMEOUT after 1s — 0 checks, want at least 1", 1, nil, vNoChecks},
		{"a/b#1 MOVED @aaaaaaa -> @bbbbbbb — the head changed", 1, nil, vPending},
		{"a/b#1 something new", 1, nil, vUnread},
		{"gh missing", 2, nil, vUnread},
		{"quota", 3, nil, vQuota},
		{"", 7, nil, vUnread},
		{"PASS", 0, errors.New("not found"), vUnread},
	} {
		if got, _ := classify(c.out, c.st, c.err); got != c.want {
			t.Errorf("classify(%q, %d, %v) = %d, want %d", c.out, c.st, c.err, got, c.want)
		}
	}
}

func TestAMergeThatGhmergeReportsAsFailedButLandedIsCounted(t *testing.T) {
	p := green("acme/a", 1)
	p.mergSt, p.mergTx = 4, "retarget of #9 failed; branch kept"
	w := &mergeWorld{prs: []mergePR{p, green("acme/b", 2)}, mergedAfter: true}
	code, out, _ := w.drive(t, "--orgs", "acme", "--max", "1")
	if !strings.Contains(out, "acme/a#1  MERGED") || !strings.Contains(out, "retarget of #9 failed") {
		t.Fatalf("a merge that landed is not reported with ghmerge's message:\n%s", out)
	}
	if strings.Contains(strings.Join(w.calls, "|"), "acme/b") || code != 1 {
		t.Fatalf("it must count against --max (exit %d, calls %q)\n%s", code, w.calls, out)
	}
}

func TestOrganisationsPastTheCapAreNotSearched(t *testing.T) {
	w := &mergeWorld{prs: []mergePR{green("acme/a", 1), green("other/b", 2)}}
	code, out, _ := w.drive(t, "--orgs", "acme,other", "--max", "1")
	if code != 1 || len(w.queries) != 1 || !strings.Contains(out, "other  NOT-VISITED") {
		t.Fatalf("exit %d, searches %d\n%s", code, len(w.queries), out)
	}
}

func TestRunToolReportsAStatusAndAnErrorApart(t *testing.T) {
	if _, st, err := runTool("true"); st != 0 || err != nil {
		t.Errorf("true: status %d, err %v", st, err)
	}
	if _, st, err := runTool("false"); st != 1 || err != nil {
		t.Errorf("false: status %d, err %v (an exit status is not an error)", st, err)
	}
	if _, st, err := runTool("renovatededup-no-such-program"); err == nil || st != 0 {
		t.Errorf("a program that cannot start: status %d, err %v", st, err)
	}
}

func TestTheMergeSubcommandDoesNotChangeTheOpenPath(t *testing.T) {
	var o, e strings.Builder
	if code := cli.Drive(rootWith(func() (api, error) { return &mergeWorld{}, nil }), []string{"--orgs", "acme"}, &o, &e); code != 2 || !strings.Contains(e.String(), "--max") {
		t.Fatalf("exit %d: %s", code, e.String())
	}
}
