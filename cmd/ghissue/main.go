// Command ghissue posts one comment to a GitHub issue or pull request, and can
// close or reopen it in the same pass, after showing which issue and which
// account it is about to speak for. With --new it opens an issue instead.
//
// --new exists because `gh issue create` was the one tracker write the fleet
// had no program for, so on 2026-11-08 three issues were opened by hand while
// the standing rule said every GitHub write goes through a fleet program. A
// rule with a hole in its toolbox is followed until the hole is reached.
//
// It exists for the same reason bzcomment does, one host over: so a session can
// write to a tracker without the token ever passing through a URL, an argument
// vector, the environment or a log. The token is read from a 0600 file and sent
// only in the Authorization header.
//
// It also exists because the body of a report is PROSE, and prose does not
// belong on a command line. A shell that builds `--body "$(cat file)"` hands the
// whole text to the argument vector, where every quote, backtick and dollar in
// it is the shell's business before it is GitHub's; `--body-file` reads the
// bytes and sends them.
//
// References (read 2026-11-07):
//
//	https://docs.github.com/en/rest/issues/comments  POST /repos/{owner}/{repo}/issues/{issue_number}/comments, body field "body"
//	https://docs.github.com/en/rest/issues/issues    PATCH /repos/{owner}/{repo}/issues/{issue_number}, "state" (open|closed) and "state_reason" (completed|not_planned|duplicate|reopened|null, ignored unless state changes)
//	                                                 POST /repos/{owner}/{repo}/issues, "title" (required) and "body"; 201 with "number" and "html_url"
//	                                                 PATCH also takes "title" and "body" (read 2026-11-08), which --edit uses
//	https://docs.github.com/en/rest/issues/labels    POST /repos/{owner}/{repo}/issues/{n}/labels adds (200, returns the labels); DELETE .../labels/{name} removes one (200, 404 if absent, returns the remaining labels) (read 2026-11-08)
//	https://docs.github.com/en/rest/repos/repos     GET /repos/{owner}/{repo}, "full_name", "html_url", "has_issues"
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/go-fleettools/fleettools/internal/cli"
	"github.com/go-fleettools/fleettools/internal/fleet"
	"github.com/go-fleettools/fleettools/internal/ghtoken"
	"github.com/go-fleettools/fleettools/internal/privgate"
	"github.com/spf13/cobra"
)

const (
	maxBody     = 64 << 10 // bytes read from the body file
	maxResponse = 1 << 20  // bytes read from any response
	maxTitle    = 256      // GitHub's own limit on an issue title, in characters
	timeout     = 30 * time.Second
	apiBase     = "https://api.github.com"
)

const longHelp = `Posts a comment to a GitHub issue or pull request, and can close or reopen it.
With --new, opens an issue instead:

  ghissue <owner/repo> --new --title "<title>" --body-file <file>

It shows the repository before sending, refuses one whose issues are turned
off, and prints the new issue's number and URL as GitHub reports them.
--new is a flag rather than "leave the number out" on purpose: a forgotten
number must not turn a comment into a new issue.

The token is read only from a file (default ~/.github-token, which must be a
regular file readable by its owner alone) and is sent only in the Authorization
header — never in a URL, an argument or the environment.

The comment body comes from a FILE. A report is prose, and prose on a command
line is the shell's business before it is GitHub's.

--close marks the issue closed; --reason sets why (completed, not_planned or
duplicate; GitHub ignores it unless the state changes). --reopen is its inverse.
Either may be given without a body file, which changes the state and says
nothing. --dry-run prints the issue and the exact comment and sends nothing.

--edit changes an existing issue instead of commenting on it:

  ghissue <owner/repo> <number> --edit [--title T] [--body-file F]
          [--add-label L]... [--remove-label L]...

--body-file REPLACES the whole body (the comment path appends a comment; here
the file is the new body, so start from the current text). It shows the issue
first, with its labels, and prints the title and labels the API reports after.
Refused: --edit with --close/--reopen/--reason/--new, nothing to change, a
label both added and removed, a label to remove that the issue does not carry.
Adding a label the repository lacks creates it; adding one already present is
a no-op on GitHub's side.

--comment <id> with --edit changes one existing COMMENT instead of the issue:

  ghissue <owner/repo> --edit --comment <id> --body-file <file>

A comment id is unique within the repository, so no issue number is given and
one is refused — a line carrying both names two different objects. --body-file
REPLACES the comment's text; the comment, its author and its current first line
are shown before anything is sent, and the body the API reports back is compared
with what was sent, because a 200 says the request was accepted and only the
text says it landed.

⛔ AN EDIT IS A CORRECTION, NEVER A RETRACTION. GitHub keeps every previous
version under "edited", so text that should not have been published stays
readable to anyone who opens that menu. The command says so every time. A
comment carries no title and no labels, so --title, --add-label and
--remove-label are refused with it.

--delete destroys an issue PERMANENTLY, which REST cannot do — it is GitHub's
deleteIssue mutation, and it needs admin rights on the repository:

  ghissue <owner/repo> <number> --delete --confirm <owner/repo#number>

The reference is retyped because there is no undo and no second chance to see
the number: the comments, the cross-references and the edit history go with the
issue. It shows what it is about to delete first, refuses a pull request (GitHub
does not delete those), and reads GraphQL's errors, which arrive behind an HTTP
200. It exists because an edit does NOT undo a published disclosure.

--delete --comment <id> removes one comment PERMANENTLY, edit history included
(REST DELETE, 204), which --edit --comment cannot do:

  ghissue <owner/repo> --delete --comment <id> --confirm <owner/repo>#comment-<id>

It prints the author and first line, refuses without the retyped reference, and
after the 204 reads the id again and requires a 404.

⛔ THE PULL-REQUEST GATE. Posting text (a comment, or --new) is REFUSED unless
--instead-of-pr "<kind>: <detail>" is given: findings go into a PR (a
regression test plus the fix, or a draft PR carrying a prototype), and issues
resolve nothing. The kind is one of a CLOSED set, no default:

  review: <o/r#N>      a review verdict on a PR that is OPEN
  blocked: <o/r#N>     blocked on an issue or PR that is OPEN
  decision             a question for the user
  answer               a reply to a question asked on that issue
  upstream             a report to a repository the fleet does not own
  close-note: <o/r#N>  a note on a PR that is MERGED

A reference is read from GitHub with the token file; one that cannot be read
(401, 403, 404, 5xx, timeout) or is in the wrong state is REFUSED. Progress,
status, summary and recap are not kinds: a status recap belongs in the PR body
or the reply; open the next PR instead. The reason is printed on stderr with
the posted URL and is NOT added to the GitHub text. --close, --reopen without
text, --edit and --delete are not covered.

⛔ THE GATE. Every body and title this command sends is scanned first, and one
that names a person's own file system — a home directory, the account name
inside it, or a project or document name taken from the path, each of them also
on its own — is REFUSED before the token is read. Three issues were filed on
2026-11-09 carrying all four, and editing them afterwards did not undo it: the
forge keeps the original under "edited". Fix the file with privscan --fix,
look at it with privscan --show, or, if the path IS the subject, pass
--allow-private-path "<why>" — a reason, never a boolean, and it is APPENDED to
what gets published, so a waiver is made in public. No waiver covers a TITLE: a
title cannot carry the reason and is republished in every listing and
notification an edit never reaches.

⛔ THE BIT-PARITY GATE. A body that defers or declines a performance change
BECAUSE it would break bit identity is refused (fleet decision 2026-11-11,
go-fft/fft#121: bit identity is a porting step, never the contract), unless it
cites a measured error bound; --parity-waiver "<why>" is stamped into the
text, and no waiver covers a title. See paritycheck --help.

Exit status: 0 done, 2 refused or failed.`

// newClient is replaced by tests, which need to trust an httptest TLS server.
// Redirects are never followed: a redirect would carry the token header to
// wherever it points.
var newClient = func() *http.Client {
	return &http.Client{
		Timeout: timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func main() {
	fleet.WarnIfStale(os.Stderr)
	cli.Run(RootCmd())
}

// RootCmd builds the command; tests drive it with SetArgs/SetOut/SetErr.
func RootCmd() *cobra.Command {
	var (
		base      string
		tokFile   string
		bodyFile  string
		reason    string
		title     string
		dryRun    bool
		doClose   bool
		doReopen  bool
		doNew     bool
		doEdit    bool
		addLab    []string
		remLab    []string
		waiver    string
		doDelete  bool
		confirm   string
		prior     string
		priorWv   string
		parityWv  string
		commentI  int64
		insteadPR string
	)
	cmd := &cobra.Command{
		Use:          "ghissue <owner/repo> <number> | <owner/repo> --new --title <t> --body-file <f>",
		Short:        "Comment on, close or reopen a GitHub issue, or open a new one",
		Long:         longHelp,
		Args:         cobra.RangeArgs(1, 2),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			o := opts{
				base: base, tokFile: tokFile, bodyFile: bodyFile, reason: reason,
				title: title, dryRun: dryRun, doClose: doClose, doReopen: doReopen,
				addLabels: addLab, removeLabels: remLab,
				edit: doEdit, waiver: waiver, confirm: confirm,
				priorArt: prior, priorWaiver: priorWv, parityWaiver: parityWv,
				commentID: commentI,
			}
			// ⛔ A comment is addressed by its OWN id, so it is dispatched before
			// the three issue acts rather than folded into --edit's argument
			// check: --comment with an issue number is a line whose author meant
			// one of two different objects.
			if commentI != 0 {
				if doNew {
					return errors.New("--comment addresses an existing comment; --new opens an issue")
				}
				if doDelete {
					return runDeleteComment(cmd, args, o)
				}
				return runEditComment(cmd, args, o)
			}
			// ⛔ The three acts are named separately and checked against each
			// other rather than ordered by precedence: --delete beside --edit is
			// a line whose author meant one of them, and guessing which is how a
			// destructive act happens by default.
			if n := count(doNew, doEdit, doDelete); n > 1 {
				return errors.New("--new opens an issue, --edit changes one and --delete destroys one; give one")
			}
			if doDelete {
				return runDelete(cmd, args, o)
			}
			// ⛔ Posting text (a comment, or --new) needs a reason it is not a
			// pull request; see insteadgate.go. --edit, --close and --reopen
			// without text are not covered.
			if doNew || (!doEdit && bodyFile != "") {
				r, err := gateInsteadOfPR(insteadPR)
				if err != nil {
					return err
				}
				if err := confirmInstead(r, base, tokFile); err != nil {
					return err
				}
				o.insteadOfPR = r
			}
			if doNew {
				if len(addLab)+len(remLab) > 0 {
					return errors.New("--add-label and --remove-label apply to --edit")
				}
				return runNew(cmd, args, o)
			}
			if doEdit {
				if len(args) != 2 {
					return errors.New("--edit wants <owner/repo> <number>")
				}
				return runEdit(cmd, args, o)
			}
			if title != "" {
				return errors.New("--title applies to --new and --edit; a comment has no title")
			}
			if len(addLab)+len(remLab) > 0 {
				return errors.New("--add-label and --remove-label apply to --edit")
			}
			if len(args) != 2 {
				return errors.New("want <owner/repo> <number>, or --new to open an issue")
			}
			return run(cmd, args, o)
		},
	}
	f := cmd.Flags()
	f.StringVar(&base, "base", apiBase, "API base URL (https; the host must be api.github.com or in --allow-host)")
	f.StringArrayVar(&allowHosts, "allow-host", nil, "a GitHub Enterprise Server host the token may be sent to (repeatable)")
	f.StringVar(&tokFile, "token-file", "", "file holding the token (default ~/.github-token)")
	f.StringVar(&bodyFile, "body-file", "", "file holding the comment body")
	f.StringVar(&reason, "reason", "", "why it is closed: completed, not_planned or duplicate")
	f.BoolVar(&dryRun, "dry-run", false, "print what would be sent and send nothing")
	f.BoolVar(&doClose, "close", false, "close the issue after commenting")
	f.BoolVar(&doReopen, "reopen", false, "reopen the issue after commenting")
	f.BoolVar(&doNew, "new", false, "open a new issue (with --title and --body-file)")
	f.StringVar(&title, "title", "", "title of the new issue (--new) or the new title (--edit)")
	f.BoolVar(&doEdit, "edit", false, "edit an existing issue: --title, --body-file (REPLACES the body), --add-label, --remove-label")
	f.StringArrayVar(&addLab, "add-label", nil, "label to add (--edit; repeatable)")
	f.StringArrayVar(&remLab, "remove-label", nil, "label to remove (--edit; repeatable)")
	// ⛔ A REASON, not a boolean, and no default. A boolean waiver is one
	// keystroke and gets passed by reflex; a reason has to be written, and
	// writing it is the moment to notice there is nothing to write. It also
	// STAMPS — the reason is appended to the published text, so a waiver is a
	// statement made in public rather than a switch flicked in private.
	f.StringVar(&waiver, "allow-private-path", "",
		"why this text must name a private file system; the reason is APPENDED to what is published")
	f.BoolVar(&doDelete, "delete", false,
		"delete the issue PERMANENTLY (with --confirm <owner/repo#number>)")
	f.StringVar(&confirm, "confirm", "",
		"the reference retyped, which --delete requires: there is no undo and no second chance to see the number")
	// The prior-art gate on --new (priorgate.go): a REASON each, stamped into
	// the published body, for the same reason as --allow-private-path.
	f.StringVar(&prior, "prior-art", "",
		"--new after a priorart run that found something: what you read and why this issue is not a duplicate (STAMPED into the issue on a repository you can push to; printed for you elsewhere)")
	f.StringVar(&priorWv, "prior-art-waiver", "",
		"--new without a recent priorart run: why (STAMPED into the issue on a repository you can push to; printed for you elsewhere)")
	// The bit-parity gate (paritygate.go): a REASON, stamped into the published
	// text, like the two above.
	f.StringVar(&parityWv, "parity-waiver", "",
		"why this text may defer a performance change because it breaks bit identity (STAMPED into the text)")
	f.StringVar(&insteadPR, "instead-of-pr", "",
		"required to post text (a comment, or --new): \"<kind>: <detail>\", kind one of review: <o/r#N> (open PR), blocked: <o/r#N> (open), decision, answer, upstream, close-note: <o/r#N> (merged PR); refs are read from GitHub; printed on stderr, NOT added to the GitHub text")
	f.Int64Var(&commentI, "comment", 0,
		"with --edit: the id of an existing comment whose body --body-file REPLACES (no issue number; an edit does not retract)")
	return cmd
}

type opts struct {
	base, tokFile, bodyFile, reason, title string
	dryRun, doClose, doReopen              bool
	addLabels, removeLabels                []string
	edit                                   bool
	// waiver is the reason given for publishing a reference to a private file
	// system. Empty means the gate refuses; see privgate.go.
	waiver string
	// confirm is the reference retyped to authorise --delete; see delete.go.
	confirm string
	// priorArt and priorWaiver answer the prior-art gate on --new; see
	// priorgate.go.
	priorArt, priorWaiver string
	// parityWaiver answers the bit-parity gate; see paritygate.go.
	parityWaiver string
	// commentID names one existing comment to edit, by its own id; see
	// comment.go. Zero means the command is about an issue.
	commentID int64
	// insteadOfPR is the reason posted text is not a pull request; see
	// insteadgate.go. Printed on stderr, never published.
	insteadOfPR insteadReason
}

// count says how many of the acts were asked for.
func count(bs ...bool) int {
	n := 0
	for _, b := range bs {
		if b {
			n++
		}
	}
	return n
}

// runNew opens one issue. Everything that can be refused locally is refused
// before the token is read, and the repository is shown before the POST: the
// repository name is the only thing typed that decides who gets notified.
func runNew(cmd *cobra.Command, args []string, o opts) error {
	out := cmd.OutOrStdout()
	if len(args) != 1 {
		return errors.New("--new takes <owner/repo> only: the number is GitHub's to give")
	}
	if o.doClose || o.doReopen || o.reason != "" {
		return errors.New("--new opens an issue; --close, --reopen and --reason act on an existing one")
	}
	owner, repo, err := splitRepo(args[0])
	if err != nil {
		return err
	}
	title, err := checkTitle(o.title, o.waivers())
	if err != nil {
		return err
	}
	if o.bodyFile == "" {
		// An issue with no body is a title nobody can act on; the comment path
		// refuses an empty body for the same reason.
		return errors.New("--new needs --body-file: an issue says what and why")
	}
	body, err := readBody(o.bodyFile, o.waivers())
	if err != nil {
		return err
	}
	// The prior-art gate, before anything is read from the network: a
	// duplicate is refused locally. Whether the stamp is PUBLISHED depends on
	// whose repository it is, which only the repository read below can say.
	stamp, err := priorArtStamp(owner+"/"+repo, o.priorArt, o.priorWaiver)
	if err != nil {
		return err
	}
	if err := checkBase(o.base); err != nil {
		return err
	}
	tok, err := readToken(o.tokFile)
	if err != nil {
		return err
	}
	c := newClient()

	r, err := getRepo(c, o.base, tok, owner, repo)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "%s  %s\n", r.FullName, r.HTMLURL)
	if !r.HasIssues {
		return fmt.Errorf("%s has issues turned off", r.FullName)
	}
	body = withPriorArtStamp(out, r, body, stamp)
	if o.dryRun {
		fmt.Fprintf(out, "\n-- new issue, NOT sent --\ntitle: %s\n\n%s\n", title, body)
		return nil
	}
	iss, err := postIssue(c, o.base, tok, owner, repo, title, body)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "created: %s#%d %s\n", r.FullName, iss.Number, iss.HTMLURL)
	reportInsteadOfPR(cmd.ErrOrStderr(), iss.HTMLURL, o.insteadOfPR)
	return nil
}

// checkTitle refuses a title GitHub would refuse, and one that spans lines: a
// newline in a title is a body pasted into the wrong flag.
func checkTitle(t string, w waivers) (string, error) {
	t = strings.TrimSpace(t)
	switch {
	case t == "":
		return "", errors.New("--new needs --title")
	case strings.ContainsAny(t, "\r\n"):
		return "", errors.New("--title: one line; the rest belongs in --body-file")
	case len([]rune(t)) > maxTitle:
		return "", fmt.Errorf("--title: over %d characters", maxTitle)
	}
	if err := privgate.Title(t, w.private); err != nil {
		return "", err
	}
	if err := gateParityTitle(t); err != nil {
		return "", err
	}
	return t, nil
}

type repoInfo struct {
	FullName  string `json:"full_name"`
	HTMLURL   string `json:"html_url"`
	HasIssues bool   `json:"has_issues"`
	// Permissions is what the token may do here. GitHub sends it only to an
	// authenticated caller; nil means the reply did not say.
	Permissions *struct {
		Push bool `json:"push"`
	} `json:"permissions"`
}

// ours reports whether the token can push to the repository: the fleet's own
// repositories, as opposed to someone else's project we file an issue on.
func (r repoInfo) ours() bool {
	return r.Permissions != nil && r.Permissions.Push
}

// withPriorArtStamp appends the prior-art stamp to a new issue's body on a
// repository we can push to, and only there.
//
// The stamp is a statement made in public on purpose (priorgate.go), but the
// public it is meant for is the fleet. On someone else's project it is our
// tooling's bookkeeping printed into their tracker: yaml/go-yaml#513 went out
// ending with "Prior art: `priorart` "…" at … CET reported prior art; checked:
// …", which its maintainers can neither use nor act on, and which an edit does
// not erase (GitHub keeps the original under "edited"). There the gate still
// RAN, before any request; the stamp is printed for the caller instead. When
// the reply does not say what the token may do, the stamp is withheld too: a
// line missing from our own issue costs less than one published on theirs.
func withPriorArtStamp(out io.Writer, r repoInfo, body, stamp string) string {
	if r.ours() {
		return strings.TrimRight(body, "\n") + "\n\n" + stamp + "\n"
	}
	why := "no push access: someone else's repository"
	if r.Permissions == nil {
		why = "the reply did not say what this token may do"
	}
	fmt.Fprintf(out, "prior-art stamp NOT published (%s):\n  %s\n", why, stamp)
	return body
}

func getRepo(c *http.Client, base, tok, owner, repo string) (repoInfo, error) {
	var r repoInfo
	url := fmt.Sprintf("%s/repos/%s/%s", strings.TrimRight(base, "/"), owner, repo)
	b, err := do(c, http.MethodGet, url, tok, nil, http.StatusOK)
	if err != nil {
		return r, err
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return r, fmt.Errorf("repository: %w", err)
	}
	if r.FullName == "" {
		return r, errors.New("repository: the reply carried no name")
	}
	return r, nil
}

func postIssue(c *http.Client, base, tok, owner, repo, title, body string) (issue, error) {
	var iss issue
	payload, err := json.Marshal(map[string]string{"title": title, "body": body})
	if err != nil {
		return iss, err
	}
	url := fmt.Sprintf("%s/repos/%s/%s/issues", strings.TrimRight(base, "/"), owner, repo)
	b, err := do(c, http.MethodPost, url, tok, payload, http.StatusCreated)
	if err != nil {
		return iss, err
	}
	if err := json.Unmarshal(b, &iss); err != nil {
		return iss, fmt.Errorf("new issue: %w", err)
	}
	if iss.Number == 0 || iss.HTMLURL == "" {
		return iss, errors.New("new issue: accepted with no number or URL, so nothing proves it landed")
	}
	return iss, nil
}

var closeReasons = map[string]bool{"completed": true, "not_planned": true, "duplicate": true}

func run(cmd *cobra.Command, args []string, o opts) error {
	out := cmd.OutOrStdout()
	owner, repo, err := splitRepo(args[0])
	if err != nil {
		return err
	}
	num, err := strconv.Atoi(args[1])
	if err != nil || num <= 0 {
		return fmt.Errorf("issue number: %q is not a positive number", args[1])
	}
	if o.doClose && o.doReopen {
		return errors.New("--close and --reopen are opposites; give one")
	}
	if o.reason != "" {
		if !o.doClose {
			// Silently ignoring it is how a caller comes to believe a reason was
			// recorded. GitHub ignores state_reason unless the state changes, so
			// the refusal says what the API would have done quietly.
			return errors.New("--reason applies to --close; without it GitHub ignores the reason")
		}
		if !closeReasons[o.reason] {
			return fmt.Errorf("--reason %q: want completed, not_planned or duplicate", o.reason)
		}
	}
	if err := checkBase(o.base); err != nil {
		return err
	}

	var body string
	if o.bodyFile != "" {
		if body, err = readBody(o.bodyFile, o.waivers()); err != nil {
			return err
		}
	}
	if body == "" && !o.doClose && !o.doReopen {
		return errors.New("nothing to do: give --body-file, --close or --reopen")
	}

	tok, err := readToken(o.tokFile)
	if err != nil {
		return err
	}
	c := newClient()

	// The issue is shown BEFORE anything is sent, because the number is the only
	// thing the caller typed and a wrong one is indistinguishable from a right
	// one until its title is on the screen.
	iss, err := getIssue(c, o.base, tok, owner, repo, num)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "%s/%s#%d [%s] %s\n", owner, repo, iss.Number, iss.State, iss.Title)
	fmt.Fprintf(out, "  %s\n", iss.HTMLURL)

	if o.dryRun {
		if body != "" {
			fmt.Fprintf(out, "\n-- comment (%d bytes), NOT sent --\n%s\n", len(body), body)
		}
		switch {
		case o.doClose:
			fmt.Fprintf(out, "would close it (reason %q)\n", o.reason)
		case o.doReopen:
			fmt.Fprintln(out, "would reopen it")
		}
		return nil
	}

	if body != "" {
		url, err := postComment(c, o.base, tok, owner, repo, num, body)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "commented: %s\n", url)
		reportInsteadOfPR(cmd.ErrOrStderr(), url, o.insteadOfPR)
	}
	if o.doClose || o.doReopen {
		state := "closed"
		if o.doReopen {
			state = "open"
		}
		now, err := setState(c, o.base, tok, owner, repo, num, state, o.reason)
		if err != nil {
			return err
		}
		// What the API SAYS the state is now, not what we asked for: a PATCH that
		// is accepted and ignored looks exactly like one that worked.
		fmt.Fprintf(out, "state: %s\n", now)
	}
	return nil
}

func splitRepo(s string) (owner, repo string, err error) {
	owner, repo, ok := strings.Cut(strings.TrimSpace(s), "/")
	if !ok || !repoName(owner) || !repoName(repo) {
		return "", "", fmt.Errorf("repository %q: want owner/repo, each part only letters, digits, '.', '_' or '-'", s)
	}
	return owner, repo, nil
}

// repoName reports whether s is safe as one URL path segment of a repository
// reference: non-empty, only [A-Za-z0-9._-], and not "." or "..". Anything
// else (?, #, %, space, /) would let a crafted argument rewrite the request path.
func repoName(s string) bool {
	if s == "" || s == "." || s == ".." {
		return false
	}
	for _, r := range s {
		ok := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '-'
		if !ok {
			return false
		}
	}
	return true
}

// readBody reads the comment, refusing an empty one: a comment with no text is
// a notification to everyone watching that says nothing — and refusing one that
// names a person's own file system, which is privgate.go.
//
// ⛔ The waiver is a PARAMETER and not a package variable: every path through
// this command reads its text here, so a body cannot be read without the
// compiler asking the caller what to do about a disclosure. A gate reached by
// remembering to call it is not a gate.
func readBody(path string, w waivers) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("body file: %w", err)
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxBody+1))
	if err != nil {
		return "", fmt.Errorf("body file: %w", err)
	}
	if len(b) > maxBody {
		return "", fmt.Errorf("body file: over %d bytes", maxBody)
	}
	if strings.TrimSpace(string(b)) == "" {
		return "", errors.New("body file: empty")
	}
	s, err := privgate.Body(string(b), w.private)
	if err != nil {
		return "", err
	}
	return gateParityBody(s, w.parity)
}

// readToken is ghtoken.Read: the token from a file only its owner may read.
var readToken = ghtoken.Read

type issue struct {
	Number  int    `json:"number"`
	State   string `json:"state"`
	Title   string `json:"title"`
	HTMLURL string `json:"html_url"`
	// NodeID is what --delete needs: REST has no endpoint that deletes an
	// issue, and the GraphQL mutation that does takes a node ID.
	NodeID      string `json:"node_id"`
	PullRequest *struct {
		URL string `json:"url"`
	} `json:"pull_request"`
	Labels []struct {
		Name string `json:"name"`
	} `json:"labels"`
}

func getIssue(c *http.Client, base, tok, owner, repo string, num int) (issue, error) {
	var iss issue
	b, err := do(c, http.MethodGet, issueURL(base, owner, repo, num), tok, nil, http.StatusOK)
	if err != nil {
		return iss, err
	}
	if err := json.Unmarshal(b, &iss); err != nil {
		return iss, fmt.Errorf("issue: %w", err)
	}
	if iss.Number == 0 {
		return iss, errors.New("issue: the reply carried no number")
	}
	return iss, nil
}

func postComment(c *http.Client, base, tok, owner, repo string, num int, body string) (string, error) {
	payload, err := json.Marshal(map[string]string{"body": body})
	if err != nil {
		return "", err
	}
	b, err := do(c, http.MethodPost, issueURL(base, owner, repo, num)+"/comments", tok, payload, http.StatusCreated)
	if err != nil {
		return "", err
	}
	var got struct {
		HTMLURL string `json:"html_url"`
	}
	if err := json.Unmarshal(b, &got); err != nil {
		return "", fmt.Errorf("comment: %w", err)
	}
	if got.HTMLURL == "" {
		return "", errors.New("comment: accepted with no URL, so nothing proves it landed")
	}
	return got.HTMLURL, nil
}

func setState(c *http.Client, base, tok, owner, repo string, num int, state, reason string) (string, error) {
	m := map[string]string{"state": state}
	if reason != "" {
		m["state_reason"] = reason
	}
	payload, err := json.Marshal(m)
	if err != nil {
		return "", err
	}
	b, err := do(c, http.MethodPatch, issueURL(base, owner, repo, num), tok, payload, http.StatusOK)
	if err != nil {
		return "", err
	}
	var got issue
	if err := json.Unmarshal(b, &got); err != nil {
		return "", fmt.Errorf("state: %w", err)
	}
	if got.State == "" {
		return "", errors.New("state: the reply did not say what the state is now")
	}
	return got.State, nil
}

func issueURL(base, owner, repo string, num int) string {
	return fmt.Sprintf("%s/repos/%s/%s/issues/%d", strings.TrimRight(base, "/"), owner, repo, num)
}

// do sends one request and insists on the status the caller expects. The body
// of a failure is included: GitHub says why in it, and a bare status code sends
// the reader to the wrong cause.
func do(c *http.Client, method, url, tok string, payload []byte, want int) ([]byte, error) {
	var rdr io.Reader
	if payload != nil {
		rdr = bytes.NewReader(payload)
	}
	req, err := http.NewRequest(method, url, rdr)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != want {
		return nil, fmt.Errorf("%s %s: %s: %s", method, url, resp.Status, firstLine(string(b)))
	}
	return b, nil
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 300 {
		s = s[:300] + "…"
	}
	return strings.TrimSpace(s)
}

// isTestBase allows an httptest server's http:// base, and nothing else.
