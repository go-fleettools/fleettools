package main

// renovatededup merge lands the pull requests that renovatededup opened.
//
//	renovatededup merge --orgs go-composites --max 40 --dry-run
//	renovatededup merge --orgs go-composites --max 40
//
// Merging by hand, one ghmerge at a time, was the bottleneck of the 2026-11-29
// sweep (803 repositories left to clean). This command finds the open pull
// requests whose head is renovate-dedup-preset, in the repository itself, opened
// by the token's own account, and merges each one whose checks are green.
//
// It does NOT re-implement the merge gate. "Green" is prwait's verdict (a pull
// request is judged on its head commit's checks AND workflow runs; zero checks
// is not a pass; a pending check is not a pass; a head that moved while waiting
// is not judged; a conflict is refused first) and the merge itself is ghmerge's,
// which refuses what it refuses and deletes the head branch. This file only
// reads their answers, the way gofloor merge does.
//
// References (opened 2026-11-29):
//
//	https://docs.github.com/en/rest/search/search#search-issues-and-pull-requests  (is:pr is:open org: head: author:)
//	https://docs.github.com/en/rest/pulls/pulls#get-a-pull-request                (head.ref, head.repo, base.repo)
//	https://docs.github.com/en/rest/pulls/pulls#merge-a-pull-request             (what ghmerge calls)
//	https://docs.github.com/en/rest/using-the-rest-api/rate-limits-for-the-rest-api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/go-fleettools/fleettools/internal/cli"
	"github.com/go-fleettools/fleettools/internal/ghclient"
	"github.com/spf13/cobra"
)

const mergeUsageLine = "renovatededup merge --orgs ORG[,ORG...] --max N [--dry-run]"

const mergeLongHelp = `Merges the pull requests renovatededup opened, once their checks are green.

For each organisation: the OPEN pull requests whose head is the branch ` + branch + `,
authored by the token's own account, in the repository itself (a head in a
fork, another branch, or another author is skipped and reported, never
touched). Each one is judged by prwait and merged by ghmerge, the fleet's merge
gate, which this command calls and does not re-implement:

  green    prwait passes: checks AND workflow runs of the head commit finished,
           all green, mergeable. ghmerge merges it and deletes the branch.
  pending  a check or run is still going, or the head moved while waiting
  no-checks  zero checks yet: that is not a pass
  red      a check or run failed
  conflicting  it has a conflict: rebase it
  unread   prwait or ghmerge could not answer, or refused

--orgs and --max are REQUIRED with no default. --max is the number of merges
this run; with --dry-run it is the number that would be merged, and nothing is
written. A merge is one write, so merges are serial and at least a second
apart; the search and the per-PR check go through the same paced client as the
open path, which stops, saying how many it merged, when the hourly budget
reaches the fleet's reserve; prwait's own quota stop (exit 3) stops the run
too.

Review: since gitsafe v0.81.0 ghmerge refuses a merge with neither --review <url>
nor --no-review, and this command never adds --no-review. Without
--review-from-comments it calls ghmerge with neither, so ghmerge refuses (UNREAD).
With --review-from-comments, each green PR's comments are read. A comment NAMES
the head when a line of it is exactly the PR's full 40-character head SHA (prose
that merely mentions the SHA does not). Of the comments that name the head, the
LATEST approving one -- with a "Reviewed-by: <who>" line and the line
"Verdict: MERGE-OK" -- is passed as ghmerge --review <its html_url>, UNLESS any
comment of the account on that head carries another verdict (DEFECT, CHANGES,
...) or lacks a line: a negative verdict vetoes whatever the order (a defect is
fixed by a new head). Any line that looks like a verdict (decorated, lower-case,
homoglyph, zero-width, split by a lone CR) and is not exactly the approving line
counts as negative, wherever it sits; the SHA, Reviewed-by and approving lines
count only as visible text (not inside an HTML comment or a code fence). An
approval whose body was edited after posting (updated_at differs from
created_at) is ignored. Only comments written by the token's own account count
(anyone else's is ignored). Comment text is untrusted, at most 64 KiB each;
comments are paged up to 100000, past which the PR is UNREAD. No approval:
NO-REVIEW <repo>#<n>, not merged, exit 2 after the rest, counted as "no review"
in the summary.

Output: one line per pull request, MERGED <url>, WOULD-MERGE, PENDING,
NO-CHECKS, NO-REVIEW, RED, CONFLICTING, UNREAD, SKIP or NOT-VISITED (past --max or after a
stop), then a summary line.

Exit status: 0 every pull request found was merged, 1 some are left to wait for
(pending, no checks, past --max), 2 any is red, conflicting, unread or NO-REVIEW, or the run
was stopped -- 2 outranks 1.`

// mergePause is the time between two pull requests: ghmerge is a write, and the
// content-generating limit applies to it as to the writes of the open path.
var mergePause = time.Second

// runTool runs one of the fleet's programs (prwait, ghmerge) with stdin closed
// and returns what it printed and its exit status. A program that could not be
// started returns an error, which is not a status.
var runTool = func(name string, args ...string) (string, int, error) {
	c := exec.Command(name, args...)
	out, err := c.CombinedOutput()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return string(out), ee.ExitCode(), nil
	}
	if err != nil {
		return string(out), 0, err
	}
	return string(out), 0, nil
}

type mergeOptions struct {
	orgs   string
	max    int
	dryRun bool

	reviewFromComments bool
}

func mergeCmd(newAPI func() (api, error)) *cobra.Command {
	var o mergeOptions
	c := cli.New("merge --orgs ORG[,ORG...] --max N [--dry-run] [--review-from-comments]", "Merge the pull requests renovatededup opened, once prwait says green", mergeLongHelp)
	f := c.Flags()
	f.StringVar(&o.orgs, "orgs", "", "comma-separated organisations (REQUIRED, no default)")
	f.IntVar(&o.max, "max", 0, "number of pull requests to merge this run (REQUIRED, no default)")
	f.BoolVar(&o.dryRun, "dry-run", false, "judge each pull request, merge nothing")
	f.BoolVar(&o.reviewFromComments, "review-from-comments", false, "pass the latest approving review comment of each green PR to ghmerge --review (none: NO-REVIEW, not merged)")
	c.RunE = func(cmd *cobra.Command, args []string) error {
		if len(args) > 0 {
			return cli.Unanswerable("usage: %s", mergeUsageLine)
		}
		if !f.Changed("max") || o.max < 1 {
			return cli.Unanswerable("--max N is required, N >= 1 (no default); usage: %s", mergeUsageLine)
		}
		orgs, err := parseOrgs(o.orgs)
		if err != nil {
			return cli.Unanswerable("%v", err)
		}
		a, err := newAPI()
		if err != nil {
			return cli.Unanswerable("%v", err)
		}
		me, err := login(a)
		if err != nil {
			return cli.Unanswerable("%v", err)
		}
		return cli.FromStatus(runMerge(a, me, orgs, o, cli.Out(cmd), cli.Err(cmd)))
	}
	return c
}

// login is the token's own account: the only author whose pull requests this
// command may merge.
func login(a api) (string, error) {
	resp, err := a.Do(http.MethodGet, "user", nil)
	if err != nil {
		return "", fmt.Errorf("GET user: %w", err)
	}
	var u struct {
		Login string `json:"login"`
	}
	if resp.Status != http.StatusOK || json.Unmarshal(resp.Body, &u) != nil || u.Login == "" {
		return "", fmt.Errorf("GET user: HTTP %d, no login in the answer: the token's account is unknown, so no pull request can be called its own", resp.Status)
	}
	return u.Login, nil
}

type mergeState struct {
	a        api
	me       string
	o        mergeOptions
	out      io.Writer
	merged   int
	pending  int
	noChecks int
	red      int
	conflict int
	unread   int
	noReview int
	head     string // full head SHA of the pull request last verified
	skipped  int
	notVisit int
	orgsLeft int
	stopped  error
}

func (s *mergeState) line(ref, tag, format string, a ...any) {
	fmt.Fprintf(s.out, "%s  %s  %s\n", ref, tag, fmt.Sprintf(format, a...))
}

func (s *mergeState) stop(err error) {
	if errors.Is(err, ghclient.ErrReserve) || isRateLimit(err) {
		s.stopped = err
	}
}

type searchItem struct {
	Number  int    `json:"number"`
	Repo    string `json:"repository_url"`
	HTMLURL string `json:"html_url"`
	User    struct {
		Login string `json:"login"`
	} `json:"user"`
}

// searchPages bounds the search read: the Search API serves at most 1000
// results, 100 a page.
const searchPages = 10

func (s *mergeState) search(org string) ([]searchItem, error) {
	q := fmt.Sprintf("is:pr is:open org:%s head:%s author:%s", org, branch, s.me)
	var all []searchItem
	for page := 1; page <= searchPages; page++ {
		path := "search/issues?per_page=100&page=" + strconv.Itoa(page) + "&q=" + url.QueryEscape(q)
		resp, err := s.a.Do(http.MethodGet, path, nil)
		if err != nil {
			return nil, err
		}
		if resp.Status != http.StatusOK {
			return nil, fmt.Errorf("GET search/issues: HTTP %d", resp.Status)
		}
		var res struct {
			Total      int          `json:"total_count"`
			Incomplete bool         `json:"incomplete_results"`
			Items      []searchItem `json:"items"`
		}
		if err := json.Unmarshal(resp.Body, &res); err != nil {
			return nil, fmt.Errorf("the search answer is not what was asked for: %v", err)
		}
		if res.Incomplete {
			return nil, errors.New("the search is incomplete (GitHub said so): nothing was merged")
		}
		all = append(all, res.Items...)
		if len(all) >= res.Total {
			return all, nil
		}
		if len(res.Items) == 0 {
			break
		}
	}
	return nil, fmt.Errorf("the search lists only part of its results (%d seen): nothing was merged", len(all))
}

const apiRepos = "https://api.github.com/repos/"

// verify reads the pull request itself and keeps only what is ours: open, its
// head the dedup branch of THIS repository, its author the token's account.
// It returns "" when it is, or the reason it is not.
// It also keeps the full head SHA as the pull request itself states it
// (never rebuilt from a prefix) in s.head.
func (s *mergeState) verify(repo string, n int) (string, error) {
	s.head = ""
	var p struct {
		State string `json:"state"`
		User  struct {
			Login string `json:"login"`
		} `json:"user"`
		Head struct {
			Ref  string `json:"ref"`
			SHA  string `json:"sha"`
			Repo *struct {
				FullName string `json:"full_name"`
			} `json:"repo"`
		} `json:"head"`
		Base struct {
			Repo struct {
				FullName string `json:"full_name"`
			} `json:"repo"`
		} `json:"base"`
	}
	status, err := (&state{a: s.a}).get("repos/"+pathOf(strings.Split(repo, "/")...)+"/pulls/"+strconv.Itoa(n), &p)
	if err != nil {
		return "", err
	}
	if status != http.StatusOK {
		return "", fmt.Errorf("GET pull request: HTTP %d", status)
	}
	switch {
	case p.State != "open":
		return "not open (" + p.State + ")", nil
	case !strings.EqualFold(p.User.Login, s.me):
		return "authored by " + p.User.Login + ", not by " + s.me, nil
	case p.Head.Ref != branch:
		return "head is " + p.Head.Ref + ", not " + branch, nil
	case p.Head.Repo == nil || !strings.EqualFold(p.Head.Repo.FullName, p.Base.Repo.FullName):
		return "its head is not in this repository (a fork)", nil
	}
	s.head = p.Head.SHA
	return "", nil
}

// Review comments (--review-from-comments). A comment is untrusted text: it is
// read line by line, exactly, and only up to maxReviewBody bytes.
const (
	maxReviewBody = 64 << 10
	// 100 comments a page, the newest LAST: a cut would lose the newest, so the
	// ceiling is high (maxReviewPages, 100000 comments, 1000 requests, itself
	// stopped earlier by the client's REST reserve) and past it the PR is UNREAD,
	// never guessed. reviewPages is the size of a flood that used to be refused
	// (10 pages); a page that repeats the previous one is an error, too.
	reviewPages       = 10
	maxReviewPages    = 1000
	reviewApproveLine = "Verdict: MERGE-OK"
)

var reHexSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

// reviewVerdict is what a comment says about the head.
type reviewVerdict int

const (
	// notAboutHead: no line of the comment is exactly the head SHA (or it is
	// over the size bound, or head is not a 40-hex SHA).
	notAboutHead reviewVerdict = iota
	// blocks: the comment names the head but does not approve it.
	blocks
	// approves: the comment names the head, has a Reviewed-by value and
	// exactly one verdict line, MERGE-OK.
	approves
)

// isApproval says whether body is an approving review summary of exactly head.
func isApproval(body, head string) bool { return verdictOf(body, head) == approves }

// verdictOf classifies body for head: it names the head when a line of it, once
// trimmed, IS the full 40-character SHA (a line that merely mentions it does
// not); it then approves with a "Reviewed-by:" line with a value and a
// "Verdict:" line that is MERGE-OK (any other Verdict line, or none, blocks).
func verdictOf(body, head string) reviewVerdict {
	head = strings.ToLower(head)
	if !reHexSHA.MatchString(head) || len(body) > maxReviewBody {
		return notAboutHead
	}
	var sha, by, ok, bad, mention bool
	for _, l := range splitLines(body) {
		l = strings.TrimSpace(l)
		// Any line that looks like a verdict, however decorated, and is not
		// exactly the approving line is a negative one -- wherever it sits,
		// rendered or not. When in doubt the comment does not approve.
		switch {
		case l == reviewApproveLine:
			ok = true
		case verdictLike(l):
			bad = true
		}
	}
	for _, l := range visibleLines(body) {
		l = strings.TrimSpace(l)
		switch {
		case strings.HasPrefix(l, "Reviewed-by:"):
			by = strings.TrimSpace(strings.TrimPrefix(l, "Reviewed-by:")) != ""
		case strings.ToLower(l) == head:
			sha = true
		}
	}
	// A visible approving line is what counts: one inside an HTML comment or a
	// code fence is not the comment's statement.
	vis := false
	for _, l := range visibleLines(body) {
		if strings.TrimSpace(l) == reviewApproveLine {
			vis = true
		}
	}
	for _, l := range splitLines(body) {
		for _, tok := range strings.FieldsFunc(strings.ToLower(l), func(r rune) bool {
			return (r < '0' || r > '9') && (r < 'a' || r > 'f')
		}) {
			if tok == head {
				mention = true
			}
		}
	}
	switch {
	case sha && by && ok && vis && !bad:
		return approves
	case sha, mention && bad:
		return blocks
	}
	return notAboutHead
}

// splitLines splits on every line terminator, \r included (a lone CR hides a
// line from a split on \n only).
func splitLines(body string) []string {
	return strings.FieldsFunc(body, func(r rune) bool { return r == '\n' || r == '\r' })
}

// visibleLines are the lines GitHub shows as the comment's own text: not inside
// an HTML comment, not inside a fenced code block.
func visibleLines(body string) []string {
	for {
		i := strings.Index(body, "<!--")
		if i < 0 {
			break
		}
		j := strings.Index(body[i:], "-->")
		if j < 0 {
			body = body[:i]
			break
		}
		body = body[:i] + body[i+j+3:]
	}
	var out []string
	fenced := false
	for _, l := range splitLines(body) {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~") {
			fenced = !fenced
			continue
		}
		if !fenced {
			out = append(out, l)
		}
	}
	return out
}

// verdictLike says whether a line might state a verdict: it keeps only the
// ASCII letters (dropping zero-width characters, homoglyphs, full-width forms,
// markup) and looks for "rdict", so "Vеrdict", "**Verdict:**" and "- verdict :"
// all qualify.
func verdictLike(l string) bool {
	var b strings.Builder
	for _, r := range strings.ToLower(l) {
		if r >= 'a' && r <= 'z' {
			b.WriteRune(r)
		}
	}
	return strings.Contains(b.String(), "rdict")
}

// reviewURL returns the html_url of the LATEST comment of the pull request that
// names head (a line that is exactly the SHA) and was written by the token's
// own account, provided that comment approves it; "" when it does not, or when
// none names head. A later non-approving verdict cancels an earlier approval.
func (s *mergeState) reviewURL(repo string, n int, head string) (string, error) {
	var found string
	var vetoed bool
	done := func() string {
		if vetoed {
			return ""
		}
		return found
	}
	base := "repos/" + pathOf(strings.Split(repo, "/")...) + "/issues/" + strconv.Itoa(n) + "/comments?per_page=100&page="
	var prevFirst string
	for page := 1; page <= maxReviewPages; page++ {
		var cs []struct {
			Body      string `json:"body"`
			HTMLURL   string `json:"html_url"`
			CreatedAt string `json:"created_at"`
			UpdatedAt string `json:"updated_at"`
			User      struct {
				Login string `json:"login"`
			} `json:"user"`
		}
		status, err := (&state{a: s.a}).get(base+strconv.Itoa(page), &cs)
		if err != nil {
			return "", err
		}
		if status != http.StatusOK {
			return "", fmt.Errorf("GET comments: HTTP %d", status)
		}
		if len(cs) > 0 {
			if cs[0].HTMLURL != "" && cs[0].HTMLURL == prevFirst {
				return "", fmt.Errorf("GET comments: page %d repeats page %d", page, page-1)
			}
			prevFirst = cs[0].HTMLURL
		}
		for _, c := range cs {
			// Only the token's own account counts: the reviews are posted
			// through ghissue with that token, and anyone else who can comment
			// on a public repository could otherwise forge an approval.
			if c.HTMLURL == "" || !strings.EqualFold(c.User.Login, s.me) {
				continue
			}
			// A negative verdict on the head vetoes it whatever the order (all
			// reviewers post with the one token, and a DEFECT is fixed by a new
			// head, not by a later comment).
			switch verdictOf(c.Body, head) {
			case approves:
				// `user` names who CREATED the comment; whoever can write to the
				// repository can edit the body afterwards. An edited approval is
				// not evidence of what the account wrote: ignored (a negative
				// verdict still counts, edited or not).
				if c.UpdatedAt == c.CreatedAt {
					found = c.HTMLURL
				}
			case blocks:
				vetoed = true
			}
		}
		if len(cs) < 100 {
			return done(), nil
		}
	}
	return "", fmt.Errorf("more than %d comments: the newest were not read", maxReviewPages*100)
}

// landed reads the pull request again and says whether GitHub has it merged.
func (s *mergeState) landed(repo string, n int) (bool, error) {
	var p struct {
		Merged bool `json:"merged"`
	}
	status, err := (&state{a: s.a}).get("repos/"+pathOf(strings.Split(repo, "/")...)+"/pulls/"+strconv.Itoa(n), &p)
	return status == http.StatusOK && p.Merged, err
}

type verdict int

const (
	vGreen verdict = iota
	vPending
	vNoChecks
	vRed
	vConflict
	vUnread
	vQuota
)

// classify reads prwait's exit status and last line (its documented outputs:
// "... PASS", "... FAIL <why>", "... TIMEOUT after <d> -- <why>", "... MOVED").
// Anything it does not recognise is unread: an answer not understood is not a
// pass.
func classify(out string, st int, err error) (verdict, string) {
	last := targetLine(out)
	switch {
	case err != nil:
		return vUnread, "prwait: " + err.Error()
	case st == 0:
		return vGreen, last
	case st == 3:
		return vQuota, last
	case st != 1:
		return vUnread, "prwait: " + last
	case strings.Contains(last, "CONFLICTING"):
		return vConflict, last
	case strings.Contains(last, " FAIL "):
		return vRed, last
	case strings.Contains(last, " MOVED "):
		return vPending, last
	case strings.Contains(last, "TIMEOUT") && strings.Contains(last, "0 checks, want at least"):
		return vNoChecks, last
	case strings.Contains(last, "TIMEOUT"):
		return vPending, last
	}
	return vUnread, "prwait: exit 1 with a line this command does not know: " + last
}

// reTarget is prwait's verdict line: "<owner/repo>#N [@sha] PASS|FAIL|TIMEOUT|MOVED ...".
// A FAIL is followed by advice lines, so the verdict is not the last line.
var reTarget = regexp.MustCompile(`^\S+#\d+(?:\s+@\S+)?\s+(?:PASS|FAIL|TIMEOUT|MOVED)\b`)

// targetLine is the verdict line of prwait's output, or its last line when no
// line has that shape (which classify then reads as not understood).
func targetLine(s string) string {
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); reTarget.MatchString(l) {
			return l
		}
	}
	return lastLine(s)
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

func (s *mergeState) one(it searchItem, first bool) {
	repo := strings.TrimPrefix(it.Repo, apiRepos)
	ref := repo + "#" + strconv.Itoa(it.Number)
	parts := strings.Split(repo, "/")
	if repo == it.Repo || len(parts) != 2 || !reOrg.MatchString(parts[0]) || !reRepo.MatchString(parts[1]) {
		s.unread++
		s.line(it.HTMLURL, "UNREAD", "repository_url %q is not a repository this command will put in a command line", it.Repo)
		return
	}
	if !strings.EqualFold(it.User.Login, s.me) {
		s.skipped++
		s.line(ref, "SKIP", "authored by %s, not by %s", it.User.Login, s.me)
		return
	}
	if !first {
		time.Sleep(mergePause)
	}
	why, err := s.verify(repo, it.Number)
	head := s.head
	if err != nil {
		s.unread++
		s.stop(err)
		s.line(ref, "UNREAD", "%v", err)
		return
	}
	if why != "" {
		s.skipped++
		s.line(ref, "SKIP", "%s", why)
		return
	}
	num := strconv.Itoa(it.Number)
	wout, wst, werr := runTool("prwait", "-repo", repo, "-timeout", "1s", "-interval", "1s", num)
	v, detail := classify(wout, wst, werr)
	switch v {
	case vGreen:
		margs := []string{"--delete-branch"}
		if s.o.reviewFromComments {
			url, err := s.reviewURL(repo, it.Number, head)
			if err != nil {
				s.unread++
				s.stop(err)
				s.line(ref, "UNREAD", "review comments: %v", err)
				return
			}
			if url == "" {
				s.noReview++
				s.line(ref, "NO-REVIEW", "%s: no comment approves head %s (needs its SHA, Reviewed-by: and %q)", ref, head, reviewApproveLine)
				return
			}
			margs = append(margs, "--review", url)
		}
		if s.o.dryRun {
			s.merged++
			s.line(ref, "WOULD-MERGE", "%s", it.HTMLURL)
			return
		}
		mout, mst, merr := runTool("ghmerge", append(margs, repo, num)...)
		if merr != nil || mst != 0 {
			// ghmerge can fail AFTER it merged (a retarget that fails, an issue
			// left open): ask GitHub, not the exit status, whether it landed.
			if landed, err := s.landed(repo, it.Number); err == nil && landed {
				s.merged++
				s.line(ref, "MERGED", "%s", it.HTMLURL)
				s.line(ref, "WARN", "ghmerge exited %d after merging: %s", mst, lastLine(mout))
				return
			}
			s.unread++
			if merr != nil {
				s.line(ref, "UNREAD", "ghmerge: %v", merr)
			} else {
				s.line(ref, "UNREAD", "ghmerge refused (exit %d): %s", mst, lastLine(mout))
			}
			return
		}
		s.merged++
		s.line(ref, "MERGED", "%s", it.HTMLURL)
	case vPending:
		s.pending++
		s.line(ref, "PENDING", "%s", detail)
	case vNoChecks:
		s.noChecks++
		s.line(ref, "NO-CHECKS", "%s", detail)
	case vRed:
		s.red++
		s.line(ref, "RED", "%s", detail)
	case vConflict:
		s.conflict++
		s.line(ref, "CONFLICTING", "%s", detail)
	case vQuota:
		s.unread++
		s.stopped = errors.New("prwait: the API quota stopped the wait: " + detail)
		s.line(ref, "UNREAD", "%s", detail)
	default:
		s.unread++
		s.line(ref, "UNREAD", "%s", detail)
	}
}

func runMerge(a api, me string, orgs []string, o mergeOptions, out, errw io.Writer) int {
	s := &mergeState{a: a, me: me, o: o, out: out}
	first := true
	for i, org := range orgs {
		if s.stopped != nil || s.merged >= o.max {
			why := "past --max: not searched"
			if s.stopped != nil {
				why = "the run stopped before this organisation"
			}
			for _, left := range orgs[i:] {
				s.orgsLeft++
				s.line(left, "NOT-VISITED", "%s", why)
			}
			break
		}
		items, err := s.search(org)
		if err != nil {
			s.unread++
			s.stop(err)
			s.line(org, "UNREAD", "%v", err)
			continue
		}
		if len(items) == 0 {
			fmt.Fprintf(out, "%s  no open pull request from %s by %s\n", org, branch, me)
		}
		for _, it := range items {
			if s.stopped != nil || s.merged >= o.max {
				s.notVisit++
				why := "past --max"
				if s.stopped != nil {
					why = "the run stopped"
				}
				s.line(strings.TrimPrefix(it.Repo, apiRepos)+"#"+strconv.Itoa(it.Number), "NOT-VISITED", "%s", why)
				continue
			}
			s.one(it, first)
			first = false
		}
	}
	verb := "merged"
	if o.dryRun {
		verb = "would be merged"
	}
	fmt.Fprintf(out, "\n%d %s, %d pending, %d no checks, %d red, %d conflicting, %d unread, %d no review, %d skipped, %d not visited\n",
		s.merged, verb, s.pending, s.noChecks, s.red, s.conflict, s.unread, s.noReview, s.skipped, s.notVisit+s.orgsLeft)
	switch {
	case s.stopped != nil:
		fmt.Fprintf(errw, "renovatededup merge: stopped after %d %s: %v\n", s.merged, verb, s.stopped)
		return 2
	case s.red > 0 || s.conflict > 0 || s.unread > 0 || s.noReview > 0:
		return 2
	case s.pending > 0 || s.noChecks > 0 || s.notVisit > 0 || s.orgsLeft > 0:
		fmt.Fprintf(out, "work left: wait for the checks, or run again (cap of %d)\n", o.max)
		return 1
	}
	return 0
}
