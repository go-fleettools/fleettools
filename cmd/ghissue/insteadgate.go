package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
)

// The instead-of-a-pull-request gate on posted text.
//
// Twice the same mistake: findings written up as an issue, or as a comment on
// someone else's tracker, when the work that settles them is a pull request
// (user, 2026-11-22: "les issues ne résolvent rien"; 2026-11-23: "encore une
// fois les PR m'intéressent plus que les issues"). A lesson that recurs becomes
// a gate, so text posted through ghissue (a comment, or --new) needs
// --instead-of-pr "<kind>: <detail>".
//
// ⛔ The reason is a member of a CLOSED set of kinds, not free text. Free text
// was the hole: on 2026-12-18 `--instead-of-pr "tracking-issue progress summary
// of four merged PRs, no code change"` let a status recap go to an issue, the
// very thing the flag exists to stop (#428 took any non-empty string). The kinds
// below are the only things that cannot be a pull request; those that name a
// pull request or issue are READ from GitHub with the token file, and an
// unreadable ref is refused, naming why.
//
// Unlike the other waivers the reason is NOT added to the GitHub text: it is
// for the caller, printed on stderr beside the posted URL, so it is not
// stamped and the privacy scan of the body (#333) is neither bypassed nor made
// later. close, reopen, edit and delete post no new text and are not covered.

// maxInsteadText bounds --instead-of-pr: a line, not a body.
const maxInsteadText = 500

// refNeed says what a kind's <o/r#N> reference must be on GitHub.
type refNeed int

const (
	refNone     refNeed = iota // no reference
	refOpen                    // an open issue or pull request
	refOpenPR                  // an open pull request
	refMergedPR                // a merged pull request
)

// insteadKinds is the closed set, in the order the refusal lists them.
var insteadKinds = []struct {
	name string
	need refNeed
	what string
}{
	{"review", refOpenPR, "a review verdict on an OPEN pull request: review: <o/r#N>"},
	{"blocked", refOpen, "blocked on an OPEN issue or pull request: blocked: <o/r#N>"},
	{"decision", refNone, "a question for the user: decision[: <question>]"},
	{"answer", refNone, "a reply to a question asked on that issue: answer[: <detail>]"},
	{"upstream", refNone, "a report to a repository the fleet does not own: upstream[: <repo>]"},
	{"close-note", refMergedPR, "a note on a MERGED pull request: close-note: <o/r#N>"},
}

// recapWords mark a reason that is a status recap in disguise.
var recapWords = []string{"progress", "status", "summary", "recap"}

const recapRefusal = "a status recap belongs in the PR body or the reply; open the next PR instead"

// insteadReason is a parsed --instead-of-pr.
type insteadReason struct {
	Kind        string
	need        refNeed
	Owner, Repo string
	Num         int
	Detail      string
}

func (r insteadReason) String() string {
	if r.Detail == "" {
		return r.Kind
	}
	return r.Kind + ": " + r.Detail
}

func insteadRefusal(why string) error {
	var b strings.Builder
	b.WriteString("refused: findings go into a PULL REQUEST, not an issue or a comment: a regression test plus the fix,\n")
	b.WriteString("  or a draft PR carrying a prototype. " + why + "\n")
	b.WriteString("  --instead-of-pr \"<kind>: <detail>\" takes one of these kinds, and nothing else:\n")
	for _, k := range insteadKinds {
		b.WriteString("      " + k.name + " — " + k.what + "\n")
	}
	b.WriteString("  (the reason is printed for you with the posted URL; it is NOT added to the GitHub text.)")
	return errors.New(b.String())
}

// parseInsteadReason checks the shape only; refs are read by confirmInstead.
func parseInsteadReason(reason string) (insteadReason, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return insteadReason{}, insteadRefusal("If this text really cannot be a pull request, say which kind it is.")
	}
	if err := oneLine("--instead-of-pr", reason); err != nil {
		return insteadReason{}, err
	}
	head, detail, _ := strings.Cut(reason, ":")
	kind := strings.ToLower(strings.TrimSpace(head))
	detail = strings.TrimSpace(detail)
	for _, k := range insteadKinds {
		if k.name != kind {
			continue
		}
		r := insteadReason{Kind: k.name, need: k.need, Detail: detail}
		if k.need == refNone {
			return r, nil
		}
		owner, repo, num, err := parseRef(detail)
		if err != nil {
			return insteadReason{}, fmt.Errorf("--instead-of-pr %s: want %q: %w", k.name, k.name+": <owner/repo#N>", err)
		}
		r.Owner, r.Repo, r.Num = owner, repo, num
		return r, nil
	}
	why := "The text before the first colon is not a kind."
	low := strings.ToLower(reason)
	for _, w := range recapWords {
		if strings.Contains(low, w) {
			why += " " + recapRefusal + "."
			break
		}
	}
	return insteadReason{}, insteadRefusal(why)
}

// parseRef reads "owner/repo#N", and nothing around it.
func parseRef(s string) (owner, repo string, num int, err error) {
	rp, n, ok := strings.Cut(s, "#")
	if !ok {
		return "", "", 0, fmt.Errorf("%q is not owner/repo#N", s)
	}
	if owner, repo, err = splitRepo(rp); err != nil {
		return "", "", 0, err
	}
	if num, err = strconv.Atoi(n); err != nil || num <= 0 {
		return "", "", 0, fmt.Errorf("%q: the number %q is not a positive integer", s, n)
	}
	return owner, repo, num, nil
}

// gateInsteadOfPR returns the parsed reason, or the refusal.
func gateInsteadOfPR(reason string) (insteadReason, error) {
	return parseInsteadReason(reason)
}

// confirmInstead reads the reference of a ref kind from GitHub with the token
// file and refuses what is not in the state the kind requires. Anything it
// cannot read (401, 403, 404, 5xx, a timeout) is a refusal that says why: an
// unread answer is not a yes.
func confirmInstead(r insteadReason, base, tokFile string) error {
	if r.need == refNone {
		return nil
	}
	if err := checkBase(base); err != nil {
		return err
	}
	tok, err := readToken(tokFile)
	if err != nil {
		return err
	}
	url := issueURL(base, r.Owner, r.Repo, r.Num)
	if r.need == refOpenPR || r.need == refMergedPR {
		url = fmt.Sprintf("%s/repos/%s/%s/pulls/%d", strings.TrimRight(base, "/"), r.Owner, r.Repo, r.Num)
	}
	ref := fmt.Sprintf("%s/%s#%d", r.Owner, r.Repo, r.Num)
	b, err := do(newClient(), http.MethodGet, url, tok, nil, http.StatusOK)
	if err != nil {
		return fmt.Errorf("--instead-of-pr %s: refused, %s could not be read: %w", r.Kind, ref, err)
	}
	var got struct {
		State  string `json:"state"`
		Merged bool   `json:"merged"`
	}
	if err := json.Unmarshal(b, &got); err != nil {
		return fmt.Errorf("--instead-of-pr %s: refused, the reply for %s is not JSON: %w", r.Kind, ref, err)
	}
	switch r.need {
	case refMergedPR:
		if !got.Merged {
			return fmt.Errorf("--instead-of-pr %s: refused, %s is not a merged pull request (state %q)", r.Kind, ref, got.State)
		}
	default:
		if got.State != "open" {
			return fmt.Errorf("--instead-of-pr %s: refused, %s is not open (state %q)", r.Kind, ref, got.State)
		}
	}
	return nil
}

// reportInsteadOfPR prints the reason beside what was posted.
func reportInsteadOfPR(errOut io.Writer, url string, reason insteadReason) {
	fmt.Fprintf(errOut, "posted: %s\n  instead of a pull request because: %s\n", url, reason)
}
