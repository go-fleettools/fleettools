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
With --review-from-comments, each green PR's issue comments and pull request
reviews are read. The rule is asymmetric: STRICT to approve, WIDE to veto.

APPROVAL comes from one line only: the FIRST line of a comment, byte for byte,
  Reviewer-agent: <type> — <WORD> on <sha>
(" — " is an em dash; <type> is letters, digits, . _ -; <sha> is lower-case hex).
WORD must be MERGE, MERGE-OK, SOUND or APPROVE, and <sha> the full 40-hex head SHA
(read from the PR); an abbreviated SHA, another word or any other shape never
approves, and neither does prose, a status comment, a quote, a fence, a table, a
later "Verdict:" line or a review body. The LATEST such approval that no veto
overrules is passed as ghmerge --review <its html_url> (ghmerge then reads its
own "Verdict:" line and SHA in the body, and refuses what it cannot read).

THE GRAMMAR (round 12). Approval is STRUCTURED and nothing else approves; no word
list decides it. A comment of the account is an approval of the head only when
its line 1 is exactly "Reviewer-agent: <id> — <MERGE|MERGE-OK|SOUND|APPROVE> on
<the full head sha>" (trailing blanks tolerated) and its body holds no "Verdict:"
line that does not approve, is bound to another commit or disagrees (reading 2
below, which tolerates bold, list and heading markers and whitespace). The rest
of an approving body is still read for a veto, never to approve: a word of the
frozen list refuses it ("fails closed" included, it fails closed).
EVERY other comment, review body or inline comment of the account VETOES, unless
it is BOUND to an older head (below) or empty: a verdict, a DEFECT in any spelling,
a look-alike character, any prose. The word list below is frozen and only labels
what is refused; no word is ever added to it:
   ` + negativeListText + `
   (read on the raw and the folded body; the fold maps entities, escapes, NFKC,
   typographic quotes, zero-width characters, look-alike letters, emphasis marks and
   HTML tags the way GitHub renders them.)
Readings that veto, besides the structure:
2. ghmerge's own grammar (gitsafe reviewgate, mirrored because its parser is
   unexported): a "Verdict:" line (bold, list and heading markers, trailing
   blanks and "WORD at <sha>" accepted; fenced, indented and HTML-comment lines
   not) whose word does not approve, or that is bound to another commit, or approving
   words that disagree, blocks the head.
3. A line that starts with "Reviewer-agent:" and does not parse (also behind a
   blank line, a space, a byte-order mark, a heading, a quote or bold) blocks when
   it names the head (a hex run of 4 or more digits that is a prefix of it or extends
   it) or names no commit of 7 or more digits; gitsafe's per-agent line
   "Reviewer-agent: <id> (<model>)" is an identity, not a verdict.
A body is about ANOTHER commit, and is then neither an approval nor a veto, only
when its verdict is BOUND to it ("Verdict: WORD at <sha>" lines, or the line 1
"Reviewer-agent: <id> — WORD on <sha>"), EVERY binding is a full 40-hex SHA that
is provably an OLDER HEAD OF THIS PULL REQUEST (a commit listed by pulls/N/commits,
or a head before a force push read from the issue events), and the body names the
head in no form. A bare mention never exempts: a DEFECT that cites an earlier commit
of the pull request still vetoes. A body over 262144 bytes (GitHub's limit is 65536
characters) is not read: it vetoes when it starts with "Reviewer-agent:" or names
the head. Inline review comments of the account and a CHANGES_REQUESTED review on the
head veto too (the account's own); a review body is read for a veto only and never approves.

Only the token's own account can approve. A negative verdict on the head, or a
standing CHANGES_REQUESTED review (the reviewer's LATEST APPROVED, CHANGES_REQUESTED
or DISMISSED review, whatever its commit: it stays in force across later pushes until
dismissed or superseded; COMMENTED reviews do not supersede), written by another
account whose author_association is OWNER, MEMBER or COLLABORATOR (or is absent or
unknown: fail closed) vetoes; other associations (CONTRIBUTOR, FIRST_TIMER, FIRST_TIME_CONTRIBUTOR,
NONE, MANNEQUIN) are ignored. An EDITED comment of
the account vetoes, whatever it says now (an edited DEFECT turned into an approval
included): REST created_at differing from updated_at, or none, for issue comments and
inline comments, and GraphQL lastEditedAt not null for every issue comment, review and
inline comment that stands (REST stops at the second; at most 40 GraphQL queries per
pull request, more is UNREAD; none when a veto stands). An unreadable answer is an
error (UNREAD), never an approval. A comment deleted outright leaves no evidence and
cannot be detected.
Lists follow the server's Link rel="next" header, and a page of fewer than 100 items
with a rel="next" is UNREAD (the reader and the server disagree). Lists are paged by
offset, so when more than one page is needed they are read again until two passes
name the same items (at most 4 passes, else UNREAD); an answer that is JSON null is
UNREAD, not an empty list.
Pages are read up to 100000 items, past which the PR is UNREAD.
No approval: NO-REVIEW <repo>#<n> with the reason (and the vetoing URL),
not merged, exit 2 after the rest, counted as "no review" in the summary.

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

// Review comments (--review-from-comments). A comment is untrusted text, and
// only its FIRST line is read (see verdictOf): no markdown, fence, HTML comment
// or look-alike character is interpreted.
const (
	// GitHub bounds a comment body at 65536 CHARACTERS, up to 4 bytes each in
	// UTF-8. A longer body cannot come from GitHub: it is a veto, never a skip.
	maxReviewBody = 4 * 65536
	// 100 items a page, the newest LAST: a cut would lose the newest, so the
	// ceiling is high (maxReviewPages, 100000 items, 1000 requests, itself
	// stopped earlier by the client's REST reserve) and past it the PR is UNREAD,
	// never guessed. reviewPages is the size of a flood that used to be refused
	// (10 pages); a page that repeats the previous one is an error, too.
	reviewPages    = 10
	maxReviewPages = 1000
	// reviewLineFormat is what the first line of a verdict comment looks like.
	reviewLineFormat = "Reviewer-agent: <type> — MERGE-OK on <40-hex head sha>"
	reviewerPrefix   = "Reviewer-agent:"
)

var (
	reHexSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)
	// The whole first line, byte for byte: " — " is U+2014. The words are the ones
	// ghmerge --review knows (gitsafe reviewgate): MERGE, MERGE-OK, SOUND and
	// APPROVE approve; any other word, DEFECT and BLOCK included, does not.
	reVerdictLine = regexp.MustCompile(`^Reviewer-agent: [A-Za-z0-9][A-Za-z0-9._-]* — ([A-Z][A-Z-]*) on ([0-9a-f]{4,40})$`)
	reAnyHexRun   = regexp.MustCompile(`(?i)[0-9a-f]{4,}`)
	approvingWord = map[string]bool{"MERGE": true, "MERGE-OK": true, "SOUND": true, "APPROVE": true}
)

// reviewVerdict is what a comment says about the head.
type reviewVerdict int

const (
	// notAboutHead: the comment is not a verdict, or one about another commit.
	notAboutHead reviewVerdict = iota
	// blocks: the comment is a verdict on the head that does not approve it, or a
	// verdict comment that cannot be read as anything else (fail closed).
	blocks
	// approves: the first line is exactly the format, names the full head SHA and
	// says an approving word.
	approves
	// aboutOlder: the verdict is BOUND to a full SHA that is provably an older head
	// of the pull request, and the body names the head in no form (round 12). It is
	// the only comment of the account that is neither read as being about the head
	// nor a veto; it is still vetoing when it was edited (reviewURL).
	aboutOlder
)

// isApproval says whether body is an approving review summary of exactly head.
func isApproval(body, head string) bool { return verdictOf(body, head) == approves }

// verdictOf classifies body for head. A body is a verdict only if its FIRST line,
// raw (one trailing CR allowed), is exactly reviewLineFormat with a word ghmerge
// knows; CommonMark leaves line 1 outside any fence or HTML block. Then:
//   - the full head SHA with an approving word approves, with any other word blocks;
//   - an abbreviation of the head (4 to 39 hex) with a negative word blocks, with an
//     approving word is not an approval;
//   - a line that starts with "Reviewer-agent:" and does not parse blocks when it
//     names the head (a hex run of 7+ that is a prefix of it, or has it as prefix)
//     or names nothing at all; one naming another commit is not about the head;
//   - a body over maxReviewBody that starts so blocks: GitHub cannot have made it;
//   - a Reviewer-agent line behind a blank line, a space or a byte-order mark
//     never approves, but blocks as above;
//   - every other body, and a body whose line 1 is about another commit, is read
//     by gateVeto for a veto only. Round 8, asymmetric: approval comes from
//     line 1 alone; a veto is any negative word (verdict, DEFECT, ...) anywhere
//     in the raw or folded body, nothing forgiven for quote, fence, table or
//     history; a body is about another commit only by a full 40-hex SHA.
//
// A body whose line 1 approves or blocks the head is decided by line 1.
//
// older, when given, says which full SHAs are provably older heads of the pull
// request (see aboutAnotherCommit); without it none is, and a body citing only
// another SHA is read as being about the head.
func verdictOf(body, head string, older ...func(string) bool) reviewVerdict {
	head = strings.ToLower(head)
	if !reHexSHA.MatchString(head) {
		return notAboutHead
	}
	line, _, _ := strings.Cut(body, "\n")
	line = strings.TrimRight(line, " \t\r")
	if strings.HasPrefix(line, reviewerPrefix) {
		if len(body) > maxReviewBody {
			return blocks
		}
		if v := lineVerdict(line, head); v != notAboutHead {
			// An approving line 1 is read by ghmerge together with the rest of the
			// body (reviewgate.verdict): a Verdict line that does not approve, is
			// bound to another commit or disagrees with another approving word
			// refuses the whole body, so it must not be cited.
			// Round 12: the approval is the structured line 1 and nothing else; the
			// body is read for a veto, never to approve: a prose word may refuse an
			// approval ("fails closed" does), which fails closed.
			if v == approves && (structuredVeto(body, head, older...) == blocks || agentLineBlocks(body, head) || negativeVeto(body)) {
				return blocks
			}
			return v
		}
	} else {
		// A verdict line behind a blank line, a space or a byte-order mark is not
		// the format (it never approves) but it is still a verdict attempt.
		first, _, _ := strings.Cut(strings.TrimLeft(body, "\xef\xbb\xbf \t\r\n"), "\n")
		first = strings.TrimRight(first, " \t\r")
		if strings.HasPrefix(first, reviewerPrefix) && (len(body) > maxReviewBody || lineVerdict(first, head) == blocks) {
			return blocks
		}
	}
	if agentLineBlocks(body, head) {
		return blocks
	}
	return gateVeto(body, head, older...)
}

// agentLineBlocks reads every line of the folded body whose decoration (quote
// marker, heading, list marker, bold, code span, zero-width characters) removed
// starts with "Reviewer-agent:", and blocks when lineVerdict does: a negative
// verdict line is a verdict wherever GitHub renders it.
func agentLineBlocks(body, head string) bool {
	if len(body) > maxReviewBody {
		return false // gateVeto blocks it when it names the head
	}
	for _, l := range splitLines(foldText(body)) {
		t, _ := unquote(l)
		t = cleanCell(t)
		if len(t) >= len(reviewerPrefix) && strings.EqualFold(t[:len(reviewerPrefix)], reviewerPrefix) &&
			lineVerdict(reviewerPrefix+t[len(reviewerPrefix):], head) == blocks {
			return true
		}
	}
	return false
}

// lineVerdict classifies one line that starts with reviewerPrefix.
func lineVerdict(line, head string) reviewVerdict {
	if isAgentLine(line, head) {
		// gitsafe's per-agent identity line (agents.go:54-56): it names no commit and
		// carries no verdict; the "Verdict:" lines below it are read by gateVeto.
		return notAboutHead
	}
	m := reVerdictLine.FindStringSubmatch(line)
	if m == nil {
		// A run of 4 or more hex digits that abbreviates the head, or extends it,
		// vetoes; so does a line with no run of 7 or more at all (it names no
		// commit). Only a line whose every long run is another commit is not about
		// the head.
		long := false
		for _, r := range reAnyHexRun.FindAllString(line, -1) {
			long = long || len(r) >= 7
			r = strings.ToLower(r)
			if strings.HasPrefix(head, r) || strings.HasPrefix(r, head) {
				return blocks
			}
		}
		if !long {
			return blocks
		}
		return notAboutHead
	}
	word, sha := m[1], m[2]
	switch {
	case sha == head && approvingWord[word]:
		return approves
	case sha == head, strings.HasPrefix(head, sha) && !approvingWord[word]:
		return blocks
	}
	return notAboutHead
}

// gateVeto reads any body the way ghmerge's merge gate does, to VETO and never to
// approve (the approval is the Reviewer-agent line that ghmerge --review cites).
// The grammar is gitsafe's reviewgate at db15231 (reviewgate/reviewgate.go; its
// parser is unexported, so it is mirrored line for line below): a body names the
// head when any hex run of it is the head (sha, :421) and its verdicts are the
// "Verdict:" lines of verdictRests (:529). A body that names the head and holds a
// verdict whose word does not approve, or that is bound to another commit,
// blocks, whatever its first line says; one over maxReviewBody that names the
// head blocks unread. Round 8: beyond that mirror, any negative word anywhere in
// the raw or folded body (negativeVeto) blocks, except the one strict approval
// line; only a full 40-hex SHA other than the head makes a body about another
// commit (aboutAnotherCommit), never a run of digits.
func gateVeto(body, head string, older ...func(string) bool) reviewVerdict {
	if v := structuredVeto(body, head, older...); v != notAboutHead {
		return v
	}
	// The word list is FROZEN (round 12): it only labels a comment that is not an
	// approval, which reviewURL vetoes anyway; no word is ever added to it.
	if negativeVeto(body) {
		return blocks
	}
	return notAboutHead
}

// structuredVeto is the part of gateVeto that reads structure and no prose: the
// size bound, the binding to an older head (aboutOlder), and the "Verdict:" lines
// of verdictRests. It returns blocks, aboutOlder or notAboutHead.
func structuredVeto(body, head string, older ...func(string) bool) reviewVerdict {
	// A body over the bound cannot come from GitHub: a veto, unread (and the
	// scans below are therefore linear in at most maxReviewBody bytes).
	if len(body) > maxReviewBody {
		// Unread, so only the head as a hex run (after the fold, which removes what
		// renders as nothing) names it: an oversize body that names no commit is not
		// claimed (GitHub cannot have made it). The fold is bounded to the first
		// maxReviewBody bytes, so its cost stays linear.
		for _, run := range reHexRuns.FindAllString(strings.ToLower(foldText(body[:maxReviewBody])), -1) {
			if run == head || (len(run) >= 7 && strings.HasPrefix(head, run)) {
				return blocks
			}
		}
		return notAboutHead
	}
	// Only a body that names a full 40-hex SHA other than the head, and the head in
	// no form, is about another commit (aboutAnotherCommit, fold.go). Every other
	// body is read as being about the head (fail closed): a run of digits names no
	// commit (round 8).
	if aboutAnotherCommit(body, head, older...) {
		return aboutOlder
	}
	first := ""
	for _, raw := range verdictRests(body) {
		word, bound := splitVerdict(raw)
		if !approvingWord[word] || (bound != "" && bound != head) {
			return blocks
		}
		// Approving lines must agree in word (reviewgate.go:470-472).
		if first != "" && word != first {
			return blocks
		}
		first = word
	}
	return notAboutHead
}

// Mirrors of gitsafe reviewgate agents.go:54-56 (db15231): the per-agent line
// `Reviewer-agent: <id> (<model>)`, both parts of a closed alphabet.
var (
	reAgentLine  = regexp.MustCompile(`^Reviewer-agent:[ \t]+([^\s()]+)[ \t]+\(([^()]+)\)$`)
	reAgentToken = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,63}$`)
)

// reAgentVeto is a word that no identity belongs to: a line holding it is a
// verdict attempt, not gitsafe's identity line, so it keeps vetoing.
var reAgentVeto = regexp.MustCompile(`(?i)\b(defect|block|changes)\b`)

// isAgentLine is narrower than gitsafe's shape on purpose (":" is in the
// alphabet, so "(DEFECT:<head>)" would match): a line that holds a veto word, or
// a hex run that abbreviates or extends the head, is not an identity line.
func isAgentLine(line, head string) bool {
	m := reAgentLine.FindStringSubmatch(line)
	if m == nil || !reAgentToken.MatchString(m[1]) || !reAgentToken.MatchString(m[2]) {
		return false
	}
	if reAgentVeto.MatchString(line) {
		return false
	}
	for _, r := range reAnyHexRun.FindAllString(line, -1) {
		r = strings.ToLower(r)
		if strings.HasPrefix(head, r) || strings.HasPrefix(r, head) {
			return false
		}
	}
	return true
}

// Mirrors of gitsafe reviewgate (db15231) :273-277, :320, :489, :525.
var (
	reHexRuns   = regexp.MustCompile(`[0-9a-f]+`)
	reHTMLCmt   = regexp.MustCompile(`(?s)<!--.*?-->`)
	reFenceOpen = regexp.MustCompile("^(`{3,}|~{3,})")
	reBlock     = regexp.MustCompile(`^(?:#{1,6}[ \t]+|[-+*][ \t]+|[0-9]{1,9}[.)][ \t]+)+`)
	reBoundSHA  = regexp.MustCompile(`^([A-Z-]+) at ([0-9a-fA-F]+)$`)
	emphasis    = strings.NewReplacer("*", "", "_", "")
)

// splitVerdict is reviewgate.splitVerdict (:494): "WORD at HEX" into the word and
// the lower-case hex, anything else whole with no SHA.
func splitVerdict(raw string) (word, sha string) {
	if m := reBoundSHA.FindStringSubmatch(raw); m != nil {
		return m[1], strings.ToLower(m[2])
	}
	return raw, ""
}

// verdictRests is reviewgate.verdictRests (:529) for a body of at most
// maxReviewBody bytes: the value of each "Verdict:" line that is the reviewer's
// own (not fenced, indented or inside an HTML comment), after trailing blanks,
// heading and list markers and emphasis are removed.
func verdictRests(body string) []string {
	var rests []string
	var fence string // the opening fence run while inside a fenced code block
	body = reHTMLCmt.ReplaceAllString(body, "")
	if i := strings.Index(body, "<!--"); i >= 0 {
		body = body[:i]
	}
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimRight(line, " \t\r")
		indent := len(line) - len(strings.TrimLeft(line, " "))
		text := strings.TrimLeft(line, " ")
		if fence != "" {
			if indent <= 3 && strings.HasPrefix(text, fence) && strings.Trim(text, fence[:1]) == "" {
				fence = ""
			}
			continue
		}
		if indent >= 4 || strings.HasPrefix(text, "\t") {
			continue
		}
		if m := reFenceOpen.FindString(text); m != "" && !(m[0] == '`' && strings.Contains(text[len(m):], "`")) {
			fence = m
			continue
		}
		cell := strings.TrimSpace(text)
		cell = reBlock.ReplaceAllString(cell, "")
		cell = emphasis.Replace(cell)
		if rest, ok := strings.CutPrefix(strings.TrimSpace(cell), "Verdict:"); ok {
			rests = append(rests, strings.Trim(rest, " \t"))
		}
	}
	return rests
}

type reviewAuthor struct {
	Login string `json:"login"`
}

// issueComment and prReview are the fields read of GET issues/N/comments and
// GET pulls/N/reviews; a null user (deleted account) decodes to nil.
type issueComment struct {
	NodeID    string        `json:"node_id"`
	Body      string        `json:"body"`
	HTMLURL   string        `json:"html_url"`
	CreatedAt string        `json:"created_at"`
	UpdatedAt string        `json:"updated_at"`
	User      *reviewAuthor `json:"user"`
	Assoc     string        `json:"author_association"`
}

// vetoAssociation says whether a negative verdict written by another account
// counts: the repository's OWNER, MEMBER and COLLABORATOR can push, so their
// DEFECT is a real veto; the other known associations (CONTRIBUTOR, FIRST_TIMER,
// FIRST_TIME_CONTRIBUTOR, NONE, MANNEQUIN) are anyone on a public repository and
// cannot stall a merge. An association that is absent or unknown is unreadable and
// counts, which fails closed. An approval is never read from another account.
func vetoAssociation(a string) bool {
	switch strings.ToUpper(strings.TrimSpace(a)) {
	case "CONTRIBUTOR", "FIRST_TIMER", "FIRST_TIME_CONTRIBUTOR", "NONE", "MANNEQUIN":
		return false
	}
	return true
}

// approvalCandidate is an approving comment of the account whose REST
// timestamps agree; node is its GraphQL node id.
type approvalCandidate struct{ url, node string }

// maxEditChecks bounds the GraphQL queries (a separate rate budget) one pull
// request costs: only the newest approvals are asked about.
const maxEditChecks = 40

// editCheck is a comment, review or inline comment of the account that stands
// and must be asked about through GraphQL.
type editCheck struct{ url, node, kind string }

const editQuery = `query($id: ID!) { node(id: $id) { __typename ... on Comment { lastEditedAt } } }`

// editableNode is what GraphQL calls the three kinds of text the account writes
// on a pull request.
var editableNode = map[string]bool{"IssueComment": true, "PullRequestReview": true, "PullRequestReviewComment": true}

// commentEdited asks GraphQL (IssueComment.lastEditedAt, DateTime, null until
// the body is edited: https://docs.github.com/en/graphql/reference/issues) whether
// the comment was ever edited. REST updated_at has a one-second resolution, so
// an edit in the second of the posting cannot be told from no edit there. It
// fails closed: no node id, an error, a node that is no IssueComment, an absent
// lastEditedAt or an unparsable answer is an error, never "not edited".
func (s *mergeState) commentEdited(node string) (bool, error) {
	if node == "" {
		return false, errors.New("an approving comment has no node_id: cannot tell whether it was edited")
	}
	raw, err := s.a.GraphQL(editQuery, map[string]any{"id": node})
	if err != nil {
		return false, fmt.Errorf("GraphQL lastEditedAt of %s: %w", node, err)
	}
	var ans struct {
		Errors []json.RawMessage `json:"errors"`
		Data   struct {
			Node *struct {
				Typename     string          `json:"__typename"`
				LastEditedAt json.RawMessage `json:"lastEditedAt"`
			} `json:"node"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &ans); err != nil {
		return false, fmt.Errorf("GraphQL lastEditedAt of %s: answer is not what was asked for: %v", node, err)
	}
	n := ans.Data.Node
	switch {
	case len(ans.Errors) > 0:
		return false, fmt.Errorf("GraphQL lastEditedAt of %s: the answer holds errors", node)
	case n == nil || !editableNode[n.Typename] || n.LastEditedAt == nil:
		return false, fmt.Errorf("GraphQL lastEditedAt of %s: the answer does not hold the field", node)
	}
	return string(n.LastEditedAt) != "null", nil
}

// prComment is an inline review comment (GET pulls/N/comments).
type prComment struct {
	Body      string        `json:"body"`
	HTMLURL   string        `json:"html_url"`
	NodeID    string        `json:"node_id"`
	CreatedAt string        `json:"created_at"`
	UpdatedAt string        `json:"updated_at"`
	User      *reviewAuthor `json:"user"`
	Assoc     string        `json:"author_association"`
}

type prReview struct {
	Body     string        `json:"body"`
	HTMLURL  string        `json:"html_url"`
	NodeID   string        `json:"node_id"`
	State    string        `json:"state"`
	CommitID string        `json:"commit_id"`
	User     *reviewAuthor `json:"user"`
	Assoc    string        `json:"author_association"`
}

// reviewPageLoop reads GET base+page until a short page, calling each on every item.
// A page that repeats the previous one is an error (a server ignoring `page`).
//
// Pages are offsets: a comment deleted between two page reads moves a later item
// onto a page already read, and it is never seen. A list of more than one page is
// therefore read again until two passes agree (same items, same order); it is
// UNREAD when they never agree. A list of one page is one request, so it cannot
// slide. An answer of JSON null is not a list.
func reviewPageLoop[T any](s *mergeState, base, what string, id func(T) string, each func(T)) error {
	var last []T
	for pass := 0; pass < maxListPasses; pass++ {
		all, pages, err := readPages[T](s, base, what, id)
		if err != nil {
			return err
		}
		if pages == 1 || (last != nil && sameIDs(last, all, id)) {
			for _, it := range all {
				each(it)
			}
			return nil
		}
		last = all
	}
	return fmt.Errorf("GET %s: the list kept changing between reads: UNREAD", what)
}

// maxListPasses bounds the re-reads of a changing multi-page list.
const maxListPasses = 4

func sameIDs[T any](a, b []T, id func(T) string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if id(a[i]) != id(b[i]) {
			return false
		}
	}
	return true
}

// hasNextLink says whether a Link header (RFC 8288) holds a rel="next" relation.
func hasNextLink(h http.Header) bool {
	for _, v := range h.Values("Link") {
		for _, part := range strings.Split(v, ",") {
			for _, param := range strings.Split(part, ";")[1:] {
				param = strings.ToLower(strings.ReplaceAll(strings.TrimSpace(param), `"`, ""))
				if param == "rel=next" || strings.HasPrefix(param, "rel=") && strings.Contains(" "+strings.TrimPrefix(param, "rel=")+" ", " next ") {
					return true
				}
			}
		}
	}
	return false
}

// readPages reads one pass over every page of a list.
func readPages[T any](s *mergeState, base, what string, id func(T) string) ([]T, int, error) {
	var all []T
	var prevFirst string
	for page := 1; page <= maxReviewPages; page++ {
		var items []T
		resp, err := s.a.Do(http.MethodGet, base+strconv.Itoa(page), nil)
		if err != nil {
			return nil, page, err
		}
		if resp.Status != http.StatusOK {
			return nil, page, fmt.Errorf("GET %s: HTTP %d", what, resp.Status)
		}
		if err := json.Unmarshal(resp.Body, &items); err != nil {
			return nil, page, fmt.Errorf("GET %s: answer is not what was asked for: %v", base+strconv.Itoa(page), err)
		}
		next := hasNextLink(resp.Header)
		if items == nil {
			return nil, page, fmt.Errorf("GET %s: the answer is not a list (null): UNREAD", what)
		}
		if len(items) > 0 {
			if first := id(items[0]); first != "" && first == prevFirst {
				return nil, page, fmt.Errorf("GET %s: page %d repeats page %d", what, page, page-1)
			}
			prevFirst = id(items[0])
		}
		all = append(all, items...)
		// Round 12: the server's own Link rel="next" is the authority on whether a
		// page is the last, not the page length. A short page that has a next page
		// is a server and a reader that disagree: UNREAD, never "the end".
		if len(items) < 100 {
			if next {
				return nil, page, fmt.Errorf("GET %s: page %d is short (%d items) but the Link header has rel=\"next\": UNREAD", what, page, len(items))
			}
			return all, page, nil
		}
	}
	return nil, maxReviewPages, fmt.Errorf("more than %d %s: the newest were not read", maxReviewPages*100, what)
}

// standsState says whether a review state supersedes the same reviewer's earlier
// ones on GitHub: APPROVED, CHANGES_REQUESTED and DISMISSED do, COMMENTED does not.
func standsState(state string) bool {
	switch strings.ToUpper(state) {
	case "APPROVED", "CHANGES_REQUESTED", "DISMISSED":
		return true
	}
	return false
}

// reviewURL returns the html_url of the LATEST approving comment of the pull
// request written by the token's own account (see verdictOf), and "" with a
// reason in why when there is none. Any verdict of that account that blocks the
// head vetoes whatever the order -- an issue comment, a pull request review body
// or a CHANGES_REQUESTED review on the head -- and why names its URL. A comment
// with no created_at/updated_at, or edited since it was posted, never approves.
func (s *mergeState) reviewURL(repo string, n int, head string) (url, why string, err error) {
	var found, vetoURL, vetoKind string
	var candidates []approvalCandidate
	var checks []editCheck
	veto := func(u, kind string) {
		if vetoURL == "" {
			if u == "" {
				u = "(a comment without a url)"
			}
			vetoURL, vetoKind = u, kind
		}
	}
	root := "repos/" + pathOf(strings.Split(repo, "/")...)
	older := s.olderHeads(root, n, head)
	err = reviewPageLoop(s, root+"/issues/"+strconv.Itoa(n)+"/comments?per_page=100&page=", "comments",
		func(c issueComment) string { return c.HTMLURL },
		func(c issueComment) {
			// Only the token's own account can APPROVE: the reviews are posted
			// through ghissue with that token, and anyone else who can comment
			// on a public repository could otherwise forge an approval. Round 13: a
			// negative verdict on the head of another account that can push (OWNER,
			// MEMBER, COLLABORATOR, or an association that cannot be read) vetoes.
			if c.User == nil || !strings.EqualFold(c.User.Login, s.me) {
				if vetoAssociation(c.Assoc) && verdictOf(c.Body, head, older) == blocks {
					veto(c.HTMLURL, "comment of another account")
				}
				return
			}
			// Round 12, fail closed: `user` names who CREATED the comment, and whoever
			// can write to the repository can edit the body afterwards, so an EDITED
			// comment of the account vetoes whatever it says now (an edited DEFECT
			// turned into an approval included). REST timestamps stop at the second:
			// an edit in the second of the posting is settled below against GraphQL's
			// lastEditedAt. Only the exact approval of the head is a candidate; the
			// only other comment tolerated is one BOUND to a provably older head.
			// Anything else, a verdict or prose, vetoes: no word list decides.
			v := verdictOf(c.Body, head, older)
			edited := c.CreatedAt == "" || c.CreatedAt != c.UpdatedAt
			switch {
			case v == blocks:
				veto(c.HTMLURL, "comment")
			case edited:
				veto(c.HTMLURL, "edited comment")
			case v == approves:
				if c.HTMLURL == "" {
					veto(c.HTMLURL, "comment without a url")
					return
				}
				candidates = append(candidates, approvalCandidate{url: c.HTMLURL, node: c.NodeID})
				checks = append(checks, editCheck{url: c.HTMLURL, node: c.NodeID, kind: "edited comment"})
			case v == aboutOlder:
				checks = append(checks, editCheck{url: c.HTMLURL, node: c.NodeID, kind: "edited comment"})
			case strings.TrimSpace(c.Body) != "":
				veto(c.HTMLURL, "comment that is neither the approval of the head nor bound to an older head")
			}
		})
	if err != nil {
		return "", "", err
	}
	standing := map[string]prReview{}
	err = reviewPageLoop(s, root+"/pulls/"+strconv.Itoa(n)+"/reviews?per_page=100&page=", "reviews",
		func(r prReview) string { return r.HTMLURL },
		func(r prReview) {
			if r.User == nil || !strings.EqualFold(r.User.Login, s.me) {
				// Round 14: a change request stays in force across later pushes until
				// it is dismissed or its reviewer submits a newer review, so another
				// account's standing state is its LATEST APPROVED, CHANGES_REQUESTED
				// or DISMISSED review (COMMENTED does not supersede), whatever its
				// commit. Decided below, after every page of every pass is read.
				if !vetoAssociation(r.Assoc) {
					return
				}
				if verdictOf(r.Body, head, older) == blocks {
					veto(r.HTMLURL, "review of another account")
				}
				if standsState(r.State) {
					key := ""
					if r.User != nil {
						key = strings.ToLower(r.User.Login)
					}
					standing[key] = r
				}
				return
			}
			// A review body can be edited and carries no updated_at, so it never
			// approves; it can only veto, by its text, by its state, or because
			// GraphQL says it was edited (round 12). A body that is neither the
			// approval of the head nor bound to an older head vetoes.
			v := verdictOf(r.Body, head, older)
			switch {
			case v == blocks || (strings.EqualFold(r.State, "CHANGES_REQUESTED") && strings.EqualFold(r.CommitID, head)):
				veto(r.HTMLURL, "review")
			case strings.TrimSpace(r.Body) == "":
			case v == approves || v == aboutOlder:
				checks = append(checks, editCheck{url: r.HTMLURL, node: r.NodeID, kind: "edited review"})
			default:
				veto(r.HTMLURL, "review that is neither the approval of the head nor bound to an older head")
			}
		})
	if err != nil {
		return "", "", err
	}
	for _, r := range standing {
		if strings.EqualFold(r.State, "CHANGES_REQUESTED") {
			veto(r.HTMLURL, "review of another account")
		}
	}
	// Inline review comments (GET pulls/N/comments, #discussion_r): ghmerge --review
	// accepts them as evidence (reviewgate.go:353), so one that blocks vetoes. They
	// are editable and never approve.
	err = reviewPageLoop(s, root+"/pulls/"+strconv.Itoa(n)+"/comments?per_page=100&page=", "inline comments",
		func(c prComment) string { return c.HTMLURL },
		func(c prComment) {
			if c.User == nil || !strings.EqualFold(c.User.Login, s.me) {
				if vetoAssociation(c.Assoc) && verdictOf(c.Body, head, older) == blocks {
					veto(c.HTMLURL, "inline comment of another account")
				}
				return
			}
			// Round 12: an inline comment of the account is read like an issue comment:
			// an edit (REST created_at/updated_at, or GraphQL for the same second)
			// vetoes, and so does anything but the approval of the head or a verdict
			// bound to an older head.
			v := verdictOf(c.Body, head, older)
			switch {
			case v == blocks:
				veto(c.HTMLURL, "inline comment")
			case c.CreatedAt == "" || c.CreatedAt != c.UpdatedAt:
				veto(c.HTMLURL, "edited inline comment")
			case strings.TrimSpace(c.Body) == "":
			case v == approves || v == aboutOlder:
				checks = append(checks, editCheck{url: c.HTMLURL, node: c.NodeID, kind: "edited inline comment"})
			default:
				veto(c.HTMLURL, "inline comment that is neither the approval of the head nor bound to an older head")
			}
		})
	if err != nil {
		return "", "", err
	}
	if vetoURL == "" {
		// Every comment of the account that is still standing must be unedited
		// (GraphQL lastEditedAt, round 12): an edited one vetoes, it is not skipped
		// in favour of an older approval. More of them than maxEditChecks cannot be
		// settled within the GraphQL budget, so the pull request is UNREAD.
		if len(checks) > maxEditChecks {
			return "", "", fmt.Errorf("%d comments of the account to check for edits (more than %d): UNREAD", len(checks), maxEditChecks)
		}
		for _, c := range checks {
			edited, err := s.commentEdited(c.node)
			if err != nil {
				return "", "", err
			}
			if edited {
				veto(c.url, c.kind)
				break
			}
		}
	}
	if vetoURL == "" && len(candidates) > 0 {
		// The newest approval is the one.
		found = candidates[len(candidates)-1].url
	}
	switch {
	case vetoURL != "":
		return "", fmt.Sprintf("head %s is vetoed by the %s %s", head, vetoKind, vetoURL), nil
	case found == "":
		return "", fmt.Sprintf("no unedited comment of the account approves head %s (first line: %s)", head, reviewLineFormat), nil
	}
	return found, "", nil
}

// olderHeads returns the predicate "sha is provably an older head of this pull
// request": a commit of the pull request (GET pulls/N/commits) or a head it had
// before a force push (issue events head_ref_force_pushed), other than head. It
// is read on the first use only. A list that cannot be read proves nothing: the
// predicate then says false for every SHA, so a body citing another SHA is read as
// being about the head (a veto), never the reverse.
func (s *mergeState) olderHeads(root string, n int, head string) func(string) bool {
	var known map[string]bool
	return func(sha string) bool {
		if known == nil {
			known = map[string]bool{}
			var heads []string
			if all, _, err := readPages[prCommit](s, root+"/pulls/"+strconv.Itoa(n)+"/commits?per_page=100&page=", "commits",
				func(c prCommit) string { return c.SHA }); err == nil {
				for _, c := range all {
					heads = append(heads, c.SHA)
				}
			}
			if all, _, err := readPages[issueEvent](s, root+"/issues/"+strconv.Itoa(n)+"/events?per_page=100&page=", "events",
				func(e issueEvent) string { return strconv.FormatInt(e.ID, 10) }); err == nil {
				for _, e := range all {
					if e.Event == "head_ref_force_pushed" {
						heads = append(heads, e.CommitID)
					}
				}
			}
			for _, h := range heads {
				if h = strings.ToLower(h); h != head && reHexSHA.MatchString(h) {
					known[h] = true
				}
			}
		}
		return known[strings.ToLower(sha)]
	}
}

type prCommit struct {
	SHA string `json:"sha"`
}

type issueEvent struct {
	ID       int64  `json:"id"`
	Event    string `json:"event"`
	CommitID string `json:"commit_id"`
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
			url, why, err := s.reviewURL(repo, it.Number, head)
			if err != nil {
				s.unread++
				s.stop(err)
				s.line(ref, "UNREAD", "review comments: %v", err)
				return
			}
			if url == "" {
				s.noReview++
				s.line(ref, "NO-REVIEW", "%s: %s", ref, why)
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
