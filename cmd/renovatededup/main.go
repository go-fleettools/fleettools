// renovatededup opens one pull request per repository to remove the Renovate
// preset that the repository applies twice (see renovatedup for the defect).
//
//	renovatededup --orgs go-crdt --max 20 --dry-run
//	renovatededup --orgs go-crdt --max 20
//
// It re-scans the organisations live, edits the first config file Renovate
// reads, and writes through the REST API with the fleet's token file: a branch
// from the default branch's head, the file on that branch, a pull request. It
// never writes to the default branch, never deletes a file (whether a
// repository without a config file is still processed depends on the
// requireConfig the organisation sets, which this tool does not read), and
// never rewrites JSON5.
//
// One PR costs three writes, and GitHub allows 500 content-generating requests
// an hour, so the ceiling is about 160 PRs an hour. Writes are serial and at
// least a second apart; a secondary rate limit makes the client wait at least a
// minute (or the retry-after it was given); the hourly budget is guarded down to
// the fleet's reserve. That is why --max is required and has no default.
//
// References (opened 2026-11-28):
//
//	https://docs.renovatebot.com/self-hosted-configuration/   (inheritConfig, requireConfig, onboarding)
//	https://docs.github.com/en/rest/using-the-rest-api/rate-limits-for-the-rest-api
package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"

	"github.com/go-fleettools/fleettools/internal/cli"
	"github.com/go-fleettools/fleettools/internal/fleet"
	"github.com/go-fleettools/fleettools/internal/ghclient"
	"github.com/go-fleettools/fleettools/internal/ghtoken"
	"github.com/go-fleettools/fleettools/internal/renovatecfg"
	"github.com/spf13/cobra"
)

const usageLine = "renovatededup --orgs ORG[,ORG...] --max N [--dry-run]"

const longHelp = `Opens one pull request per repository to remove the Renovate preset the
repository applies twice (the defect renovatedup reports).

When <org>/.github/config.js sets inheritConfig, Renovate merges the inherited
preset into every repository AND reads the repository's own config, so an
extends entry naming that preset applies it twice. This command removes exactly
those entries from the first config file Renovate reads, and nothing else: a
file that held only that extends keeps its $schema or becomes {}; in a file with
other settings the entry (or the extends key, once empty) is removed and every
other key, value, order and byte of formatting is kept. The file is NEVER
deleted (deleting it could change how Renovate treats the repository, under
whatever requireConfig the organisation sets: this command does not read it),
and JSON5 is skipped and reported, never rewritten.

Per repository, through the REST API with the token file (never gh):
  branch ` + branch + ` from the default branch's head,
  the file on that branch, then the pull request. Nothing is written to the
  default branch.

Skipped and reported: an archived repository or fork, a config that is not
strict JSON, a file where another preset comes before the duplicate entry
(removing it would change which setting wins: fix by hand), one with an open PR
from the branch ` + branch + `. A repository whose default branch or file moved
since the scan is skipped and counts as work left (exit 1). A branch of that
name at the scanned head (left by an interrupted run) is reused; one anywhere
else, with no open PR, is UNREAD and left alone.

--orgs and --max are REQUIRED and have no default: there is no all-organisations
run and no unbounded one. --max is the number of PRs to open this run; with
--dry-run it is the number planned. --dry-run only reads, and prints each
planned diff.

Pace: writes are serial and at least a second apart; GitHub's ceiling is about
160 PRs an hour (three writes each, 500 content-generating requests an hour).
A secondary rate limit is waited out (at least a minute, or the retry-after).
The run stops, saying how many PRs it opened, when the hourly budget reaches
the fleet's reserve.

Output: one line per repository, OPENED <url>, SKIP <reason> or UNREAD <reason>,
then a summary line.

Exit status: 0 everything found was done, 1 work left (the cap was reached, or a
repository changed under the run),
2 something was unread or refused (a failed scan or write, the budget reserve,
a missing flag) -- 2 outranks 1.

Then land them: "renovatededup merge --orgs ORG[,ORG...] --max N [--dry-run]"
merges the open pull requests from ` + branch + ` that this account opened, once
prwait says green (ghmerge merges and deletes the branch). See
"renovatededup merge --help".`

func main() {
	fleet.WarnIfStale(os.Stderr)
	cli.Run(RootCmd())
}

// api is what the command needs of GitHub; *ghclient.Client satisfies it, a
// test supplies a fake.
type api interface {
	Do(method, path string, payload any) (*ghclient.Response, error)
	GraphQL(query string, vars map[string]any) ([]byte, error)
}

type options struct {
	orgs   string
	max    int
	dryRun bool
}

// RootCmd builds the command. Tests drive it with SetArgs/SetOut/SetErr.
func RootCmd() *cobra.Command { return rootWith(realAPI) }

// readToken is the seam a test replaces: the real one reads the token file.
var readToken = ghtoken.Read

func realAPI() (api, error) {
	tok, err := readToken("")
	if err != nil {
		return nil, err
	}
	return ghclient.New(tok, fleet.DefaultReserve), nil
}

var (
	reOrg    = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?$`)
	reRepo   = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	reBranch = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)
)

func rootWith(newAPI func() (api, error)) *cobra.Command {
	var o options
	c := cli.New(usageLine,
		"Open one PR per repository removing the Renovate preset it applies twice", longHelp)
	f := c.Flags()
	f.StringVar(&o.orgs, "orgs", "", "comma-separated organisations to clean (REQUIRED, no default)")
	f.IntVar(&o.max, "max", 0, "number of PRs to open this run (REQUIRED, no default)")
	f.BoolVar(&o.dryRun, "dry-run", false, "read only: print each planned diff, write nothing")
	c.RunE = func(cmd *cobra.Command, args []string) error {
		if len(args) > 0 {
			return cli.Unanswerable("usage: %s", usageLine)
		}
		if !f.Changed("max") || o.max < 1 {
			return cli.Unanswerable("--max N is required, N >= 1 (no default: the hourly ceiling is about 160 PRs); usage: %s", usageLine)
		}
		orgs, err := parseOrgs(o.orgs)
		if err != nil {
			return cli.Unanswerable("%v", err)
		}
		a, err := newAPI()
		if err != nil {
			return cli.Unanswerable("%v", err)
		}
		return cli.FromStatus(run(a, orgs, o, cli.Out(cmd), cli.Err(cmd)))
	}
	c.AddCommand(mergeCmd(newAPI))
	return c
}

func parseOrgs(s string) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p == "" {
			continue
		}
		if !reOrg.MatchString(p) {
			return nil, fmt.Errorf("organisation %q: not a GitHub login", p)
		}
		if k := strings.ToLower(p); !seen[k] {
			seen[k] = true
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("--orgs is required and names no organisation (no default, no all-organisations run); usage: %s", usageLine)
	}
	return out, nil
}

// hit is one repository whose config duplicates the inherited preset.
type hit struct {
	org  string
	repo renovatecfg.Repo
	in   renovatecfg.Inherited
}

type state struct {
	a                       api
	o                       options
	out, errw               io.Writer
	opened, skipped, unread int
	workLeft                bool
	access                  int   // consecutive 401/403 answers
	stopped                 error // the budget reserve or a rate limit: no further call is safe
}

func run(a api, orgs []string, o options, out, errw io.Writer) int {
	s := &state{a: a, o: o, out: out, errw: errw}
	scanUnread := 0
	notScanned := 0
	for i, org := range orgs {
		if s.opened >= o.max || s.stopped != nil {
			notScanned = len(orgs) - i
			break
		}
		hits, err := s.scan(org)
		if err != nil {
			scanUnread++
			fmt.Fprintf(out, "%s  UNREAD  %v\n", org, err)
			if errors.Is(err, ghclient.ErrReserve) || isRateLimit(err) {
				s.stopped = err
			}
			continue
		}
		for _, h := range hits {
			if s.opened >= o.max {
				s.workLeft = true
				break
			}
			if s.stopped != nil {
				break
			}
			s.process(h)
		}
	}
	verb := "opened"
	if o.dryRun {
		verb = "planned"
	}
	fmt.Fprintf(out, "\n%d PR(s) %s, %d skipped, %d unread (%d scan(s) failed)", s.opened, verb, s.skipped, s.unread, scanUnread)
	if notScanned > 0 {
		s.workLeft = true
		fmt.Fprintf(out, ", %d organisation(s) not scanned", notScanned)
	}
	fmt.Fprintln(out)
	switch {
	case s.stopped != nil:
		fmt.Fprintf(errw, "renovatededup: stopped after %d PR(s) %s: %v\n", s.opened, verb, s.stopped)
		return 2
	case s.unread > 0 || scanUnread > 0:
		return 2
	case s.workLeft:
		fmt.Fprintf(out, "work left (cap of %d reached, or a repository changed under the run): run again after the hourly window\n", o.max)
		return 1
	}
	return 0
}

func isRateLimit(err error) bool {
	var r *ghclient.RateLimitError
	return errors.As(err, &r)
}

// scan reads one organisation live and returns its duplicates. An organisation
// that cannot be read to the end yields nothing to write.
func (s *state) scan(org string) ([]hit, error) {
	size := renovatecfg.PageSize
	fetch := func(org, cursor string, first int) ([]byte, error) {
		vars := map[string]any{"org": org, "first": first}
		if cursor != "" {
			vars["cursor"] = cursor
		}
		return s.a.GraphQL(renovatecfg.BuildQuery(true), vars)
	}
	var (
		hits   []hit
		cursor string
		in     renovatecfg.Inherited
	)
	for page := 0; page < maxPages; page++ {
		first := page == 0
		raw, err := renovatecfg.FetchShrinking(fetch, org, cursor, &size, s.out)
		if err != nil {
			return nil, err
		}
		p, err := renovatecfg.DecodePage(raw)
		if err != nil {
			return nil, err
		}
		o := p.Data.Organization
		if first {
			if p.NoGithub {
				fmt.Fprintf(s.out, "%s  no .github repository (nothing inherited)\n", org)
				return nil, nil
			}
			text := ""
			if o.Cfg != nil && o.Cfg.Object != nil && o.Cfg.Object.Text != nil {
				if o.Cfg.Object.IsTruncated {
					return nil, errors.New(".github/config.js is truncated")
				}
				text = *o.Cfg.Object.Text
			}
			var on bool
			if on, in, err = renovatecfg.ParseOrgConfig(text, org); err != nil {
				return nil, fmt.Errorf(".github/config.js: %w", err)
			}
			if !on {
				fmt.Fprintf(s.out, "%s  inheritConfig off (nothing inherited)\n", org)
				return nil, nil
			}
			fmt.Fprintf(s.out, "%s  inheritConfig on, inherited preset %s %s\n", org, in.Repo, in.File)
		}
		for _, n := range o.Repositories.Nodes {
			r := renovatecfg.ParseRepo(n, in)
			if r.Path == "" || (r.Err == nil && !r.Truncated && r.Kind == renovatecfg.None) {
				continue // no config of its own, or nothing duplicated
			}
			hits = append(hits, hit{org, r, in})
		}
		if !o.Repositories.PageInfo.HasNextPage {
			return hits, nil
		}
		if o.Repositories.PageInfo.EndCursor == "" {
			return nil, errors.New("GraphQL says another page exists but gave no cursor")
		}
		cursor = o.Repositories.PageInfo.EndCursor
	}
	return nil, fmt.Errorf("more than %d pages of repositories: refusing to follow a cursor that never ends", maxPages)
}

// maxPages bounds the pages read from one organisation (100 repositories each
// at the full page size): a server that keeps answering "another page" with a
// cursor that goes nowhere must end in an error, not in a loop.
const maxPages = 5000

func (s *state) line(full, tag, format string, a ...any) {
	fmt.Fprintf(s.out, "%s  %s  %s\n", full, tag, fmt.Sprintf(format, a...))
}

func (s *state) skip(full, format string, a ...any) {
	s.skipped++
	s.line(full, "SKIP", format, a...)
}

// maxAccessErrors is how many repositories in a row may answer 401/403 before
// the run stops: one is a repository the token cannot reach, three in a row is
// a token that lacks the scope, and going on would spend the budget on refusals.
const maxAccessErrors = 3

func (s *state) fail(full string, err error) {
	var ae *ghclient.AccessError
	switch {
	case errors.Is(err, ghclient.ErrReserve) || isRateLimit(err):
		s.stopped = err
	case errors.As(err, &ae):
		if s.access++; s.access >= maxAccessErrors {
			s.stopped = fmt.Errorf("%d repositories in a row refused the token: %w", s.access, err)
		}
	}
	s.unread++
	s.line(full, "UNREAD", "%v", err)
}

// pathOf escapes each segment of a repository path or branch name.
func pathOf(seg ...string) string {
	var parts []string
	for _, g := range seg {
		for _, p := range strings.Split(g, "/") {
			parts = append(parts, url.PathEscape(p))
		}
	}
	return strings.Join(parts, "/")
}

// read GETs a path and decodes a JSON answer of the wanted status into v. It
// reports the status, so a 404 can be told from an unread.
func (s *state) get(path string, v any) (int, error) {
	resp, err := s.a.Do(http.MethodGet, path, nil)
	if err != nil {
		return 0, err
	}
	if resp.Status == http.StatusOK && v != nil {
		if err := json.Unmarshal(resp.Body, v); err != nil {
			return resp.Status, fmt.Errorf("GET %s: answer is not what was asked for: %v", path, err)
		}
	}
	return resp.Status, nil
}

// refAnswer is the part of GET git/ref/heads/<name> this command reads.
type refAnswer struct {
	Object struct {
		Sha string `json:"sha"`
	} `json:"object"`
}

// retry is a skip that a later run can settle: the repository changed under
// this one, so there is work left (exit 1), not nothing to do (exit 0).
func (s *state) retry(full, format string, a ...any) {
	s.skip(full, format, a...)
	s.workLeft = true
}

func (s *state) process(h hit) {
	r := h.repo
	if !reRepo.MatchString(r.Name) {
		s.unread++
		s.line(h.org+"/"+r.Name, "UNREAD", "repository name %q is not one this command will put in a URL", r.Name)
		return
	}
	full := h.org + "/" + r.Name
	switch {
	case r.Archived:
		s.skip(full, "archived")
		return
	case r.Fork:
		s.skip(full, "fork")
		return
	case r.NoWorkflow:
		s.skip(full, "no workflow (no CI to gate a merge; the duplicate matches nothing)")
		return
	case r.Truncated:
		s.unread++
		s.line(full, "UNREAD", "%s: truncated or binary", r.Path)
		return
	case r.Err != nil:
		s.skip(full, "%s is not strict JSON, never rewritten (%v)", r.Path, r.Err)
		return
	case r.Head == "" || r.DefaultBranch == "" || !reBranch.MatchString(r.DefaultBranch):
		s.unread++
		s.line(full, "UNREAD", "no usable default branch head in the scan (%q, %q)", r.DefaultBranch, r.Head)
		return
	}
	edited, removed, err := renovatecfg.Edit(r.Text, h.in)
	if errors.Is(err, renovatecfg.ErrPrecedence) {
		s.skip(full, "%v", err)
		return
	}
	if err != nil {
		s.skip(full, "%s cannot be edited safely: %v", r.Path, err)
		return
	}

	repoPath := "repos/" + pathOf(h.org, r.Name)

	// 1. The default branch has not moved since the scan.
	var ref refAnswer
	st, err := s.get(repoPath+"/git/ref/heads/"+pathOf(r.DefaultBranch), &ref)
	switch {
	case err != nil:
		s.fail(full, err)
		return
	case st == http.StatusNotFound:
		s.skip(full, "default branch %s is gone", r.DefaultBranch)
		return
	case st != http.StatusOK:
		s.fail(full, fmt.Errorf("default branch ref: HTTP %d", st))
		return
	case ref.Object.Sha != r.Head:
		s.retry(full, "default branch %s moved since the scan (%.7s -> %.7s)", r.DefaultBranch, r.Head, ref.Object.Sha)
		return
	}

	// 2. No open PR from our branch, and no branch left behind.
	var prs []struct {
		HTMLURL string `json:"html_url"`
	}
	q := url.Values{"head": {h.org + ":" + branch}, "state": {"open"}}
	if st, err = s.get(repoPath+"/pulls?"+q.Encode(), &prs); err != nil {
		s.fail(full, err)
		return
	} else if st != http.StatusOK {
		s.fail(full, fmt.Errorf("listing pull requests: HTTP %d", st))
		return
	}
	if len(prs) > 0 {
		s.skip(full, "an open PR from %s exists: %s", branch, prs[0].HTMLURL)
		return
	}
	// A branch of ours at exactly the scanned head holds no commit: a run that
	// stopped between creating it and writing the file left it. It is reused.
	// Any other branch of that name has work on it: nothing here may judge it.
	reuse := false
	var mine refAnswer
	switch st, err = s.get(repoPath+"/git/ref/heads/"+branch, &mine); {
	case err != nil:
		s.fail(full, err)
		return
	case st == http.StatusOK && mine.Object.Sha == r.Head:
		reuse = true
	case st == http.StatusOK:
		s.unread++
		s.line(full, "UNREAD", "branch %s already exists at %.7s, not the scanned head, and has no open PR: left alone, resolve by hand", branch, mine.Object.Sha)
		return
	case st != http.StatusNotFound:
		s.fail(full, fmt.Errorf("branch %s: HTTP %d", branch, st))
		return
	}

	// 3. The file as the pinned commit has it: its blob sha is what the PUT needs.
	var file struct {
		Type     string `json:"type"`
		Encoding string `json:"encoding"`
		Content  string `json:"content"`
		Sha      string `json:"sha"`
	}
	st, err = s.get(repoPath+"/contents/"+pathOf(r.Path)+"?ref="+url.QueryEscape(r.Head), &file)
	switch {
	case err != nil:
		s.fail(full, err)
		return
	case st == http.StatusNotFound:
		s.skip(full, "%s is gone", r.Path)
		return
	case st != http.StatusOK || file.Type != "file" || file.Encoding != "base64" || file.Sha == "":
		s.fail(full, fmt.Errorf("%s: contents answer HTTP %d, type %q, encoding %q", r.Path, st, file.Type, file.Encoding))
		return
	}
	cur, derr := base64.StdEncoding.DecodeString(strings.NewReplacer("\n", "", "\r", "").Replace(file.Content))
	if derr != nil {
		s.fail(full, fmt.Errorf("%s: content is not base64: %v", r.Path, derr))
		return
	}
	if string(cur) != r.Text {
		s.retry(full, "%s differs from what the scan read", r.Path)
		return
	}

	kind := r.Kind.String()
	if s.o.dryRun {
		s.opened++
		s.access = 0
		s.line(full, "PLAN", "%s %s: remove %s", r.Path, kind, strings.Join(quoteAll(removed), ", "))
		fmt.Fprint(s.out, indent(miniDiff(r.Path, r.Text, edited)))
		return
	}

	// 4. Three writes, serial: the branch, the file on it, the pull request.
	commit, body := prText(h.org, h.in, r.Path, r.Kind, removed)
	var resp *ghclient.Response
	if !reuse {
		resp, err = s.a.Do(http.MethodPost, repoPath+"/git/refs", map[string]string{"ref": "refs/heads/" + branch, "sha": r.Head})
		switch {
		case err != nil:
			s.fail(full, err)
			return
		case resp.Status == http.StatusUnprocessableEntity:
			s.unread++
			s.line(full, "UNREAD", "branch %s appeared since it was looked for: left alone, run again", branch)
			return
		case resp.Status != http.StatusCreated:
			s.fail(full, fmt.Errorf("creating branch %s: HTTP %d", branch, resp.Status))
			return
		}
	}
	undo := func(err error) {
		// Our own branch, which nothing but this attempt put there: leave
		// the repository as it was found, so a rerun is not told "exists".
		_, derr := s.a.Do(http.MethodDelete, repoPath+"/git/refs/heads/"+branch, nil)
		if derr != nil {
			err = fmt.Errorf("%v; and the branch %s could not be removed: %v", err, branch, derr)
		}
		s.fail(full, err)
	}
	resp, err = s.a.Do(http.MethodPut, repoPath+"/contents/"+pathOf(r.Path), map[string]string{
		"message": commit,
		"content": base64.StdEncoding.EncodeToString([]byte(edited)),
		"sha":     file.Sha,
		"branch":  branch,
	})
	if err == nil && resp.Status != http.StatusOK && resp.Status != http.StatusCreated {
		err = fmt.Errorf("writing %s: HTTP %d: %s", r.Path, resp.Status, ellipsis(resp.Body))
	}
	if err != nil {
		undo(err)
		return
	}
	resp, err = s.a.Do(http.MethodPost, repoPath+"/pulls", map[string]any{
		"title": prTitle, "head": branch, "base": r.DefaultBranch, "body": body,
	})
	var pr struct {
		HTMLURL string `json:"html_url"`
	}
	if err == nil && resp.Status != http.StatusCreated {
		err = fmt.Errorf("opening the pull request: HTTP %d: %s", resp.Status, ellipsis(resp.Body))
	}
	if err == nil && (json.Unmarshal(resp.Body, &pr) != nil || pr.HTMLURL == "") {
		err = errors.New("the pull request was created but its answer has no html_url")
		// Created: leave the branch and the PR alone, and count it against
		// --max: a pull request exists, whatever its answer lacked.
		s.opened++
		s.fail(full, err)
		return
	}
	if err != nil {
		undo(err)
		return
	}
	s.opened++
	s.access = 0
	s.line(full, "OPENED", "%s", pr.HTMLURL)
}

func quoteAll(ss []string) []string {
	out := make([]string, len(ss))
	for i, s := range ss {
		out[i] = fmt.Sprintf("%q", s)
	}
	return out
}

func indent(s string) string {
	var b strings.Builder
	for _, l := range strings.Split(strings.TrimRight(s, "\n"), "\n") {
		b.WriteString("    " + l + "\n")
	}
	return b.String()
}

func ellipsis(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 200 {
		s = s[:200] + "..."
	}
	return s
}
