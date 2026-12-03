package main

import (
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/go-fleettools/fleettools/internal/cli"
	"github.com/spf13/cobra"
)

// The authoritative judgment of a push is git's own pre-push hook: it receives
// the exact refs and object names being sent, whatever the spelling that
// produced them (cd dir && gitpush, git -C dir push, an alias, --all, --no-verify
// is the one flag that skips it). Spec: https://git-scm.com/docs/githooks#_pre_push
// -- the hook gets the remote name and URL as arguments and, on stdin, one line
// per ref: <local ref> SP <local oid> SP <remote ref> SP <remote oid> LF; a
// non-zero exit aborts the push. The PreToolUse hook (hookMode) is only an early
// advisory in front of it.

// prePushBudget bounds the whole judgment of one push. git's pre-push has no
// timeout of its own, so it is longer than the PreToolUse hook's; one spent is
// NOT JUDGED, so refused.
var prePushBudget = 2 * time.Minute

const prePushHelp = `The git pre-push hook: judges every ref git is about to push, whatever spelling
produced the push, and exits 1 (the push is aborted) when one is refused.

    budgetgate pre-push <remote-name> <remote-url>      refs on stdin, as githooks(5)

stdin: one line per ref, "<local ref> <local oid> <remote ref> <remote oid>". A
local oid of all zeros is a deletion (allowed, nothing is sent); a remote oid of
all zeros is a new branch (judged against origin/HEAD, main and master and the
branch's upstream); otherwise the remote's tip, when this clone has it, is a base
too. The judgment is the PreToolUse hook's (one core): only NEW findings count,
and whatever cannot be judged is refused with its reason.

Exit status: 0 allowed, 1 refused or not judged or a usage error. Never 2.
Everything is said on stderr, which git shows.

BUDGETGATE_SKIP="<reason>" waives THIS push (stamped on stderr). The reason needs
at least 3 non-blank characters; empty, blanks, 1 and x waive nothing. git push --no-verify skips every
pre-push hook: only a server-side check can stop that.`

// prePushCmd is the pre-push subcommand.
func prePushCmd() *cobra.Command {
	c := cli.New("pre-push <remote-name> <remote-url>",
		"Judge the refs git is about to push (the git pre-push hook)", prePushHelp)
	usage := func(msg string) error {
		fmt.Fprintln(c.ErrOrStderr(), "⛔ budgetgate pre-push: "+msg)
		return cli.FromStatus(1) // a usage error is 1, never 2; and the push is aborted
	}
	c.SetFlagErrorFunc(func(_ *cobra.Command, err error) error { return usage(err.Error()) })
	c.RunE = func(cmd *cobra.Command, args []string) error {
		if len(args) != 2 {
			return usage("usage: budgetgate pre-push <remote-name> <remote-url> (refs on stdin): nothing was judged")
		}
		v, set := os.LookupEnv(skipEnv)
		return cli.FromStatus(prePush(cli.Err(cmd), cmd.InOrStdin(), ".", set, v))
	}
	return c
}

// maxPrePushLines bounds the refs of one push that are read.
const maxPrePushLines = 10000

// refUpdate is one line of the pre-push stdin.
type refUpdate struct{ localRef, localOID, remoteRef, remoteOID string }

// isZeroOID: the all-zero object name git uses for "no object" (SHA-1 or SHA-256).
func isZeroOID(s string) bool {
	return (len(s) == 40 || len(s) == 64) && strings.Trim(s, "0") == ""
}

// isOID: a full hexadecimal object name, SHA-1 or SHA-256.
func isOID(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	return strings.Trim(s, "0123456789abcdef") == ""
}

// parsePrePush reads the stdin of a pre-push hook. A line that is not four
// fields with two object names is an error: the refs cannot be known, so the
// push cannot be judged.
func parsePrePush(r io.Reader) ([]refUpdate, error) {
	b, err := io.ReadAll(io.LimitReader(r, maxPayload+1))
	if err != nil {
		return nil, fmt.Errorf("could not read the pushed refs: %w", err)
	}
	if len(b) > maxPayload {
		return nil, fmt.Errorf("the list of pushed refs is over %d bytes", maxPayload)
	}
	var out []refUpdate
	for _, line := range strings.Split(string(b), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		f := strings.Fields(line)
		if len(f) != 4 || !isOID(f[1]) || !isOID(f[3]) {
			return nil, fmt.Errorf("unreadable pre-push line %q", short(line))
		}
		if len(out) == maxPrePushLines {
			return nil, fmt.Errorf("more than %d pushed refs", maxPrePushLines)
		}
		out = append(out, refUpdate{f[0], f[1], f[2], f[3]})
	}
	return out, nil
}

// prePush judges every ref update on stdin from the repository at dir, and
// returns the exit status of the hook: 0 allow, 1 refuse. Everything is said on
// errOut (git shows the hook's stderr). skipVal, set when BUDGETGATE_SKIP is in
// the environment, is the override: valid only with a reason (skipReason).
//
// FAIL CLOSED, exactly as the PreToolUse hook: whatever cannot be judged is a
// refusal that names it (judgeRev, unjudgedVerdict), the waiver stamps instead.
func prePush(errOut io.Writer, stdin io.Reader, dir string, skipSet bool, skipVal string) int {
	skip := ""
	if skipSet {
		var ok bool
		if skip, ok = skipReason(skipVal); !ok {
			skip = ""
			fmt.Fprintln(errOut, skipRefusal)
		}
	}
	judgeUntil = time.Now().Add(prePushBudget)
	defer func() { judgeUntil = time.Time{} }()
	var refused, notes []string
	// say records one verdict. where names the pushed ref in a refusal.
	say := func(where, r, n string) {
		if r != "" {
			refused = append(refused, "push of "+where+":\n"+r)
		}
		if n != "" {
			notes = append(notes, n)
		}
	}
	updates, err := parsePrePush(stdin)
	if err != nil {
		r, n := unjudgedVerdict(dir, []string{err.Error()}, skip)
		say("(unknown refs)", r, n)
		return prePushReport(errOut, refused, notes)
	}
	top, err := gitIn(dir, "rev-parse", "--show-toplevel")
	if err != nil && len(updates) > 0 { // git runs the hook inside a repository: this is an error
		r, n := unjudgedVerdict(dir, []string{err.Error()}, skip)
		say("(unknown repository)", r, n)
		return prePushReport(errOut, refused, notes)
	}
	top = strings.TrimSpace(top)
	judged := map[string]bool{} // an object pushed to several refs is judged once
	for _, u := range updates {
		where := u.localRef + " -> " + u.remoteRef
		if isZeroOID(u.localOID) { // a deletion sends no commit
			continue
		}
		s, err := gitIn(top, "rev-parse", "--verify", "--quiet", u.localOID+"^{commit}")
		switch {
		case err == nil:
		case exitCode(err) == 1: // not a commit (a tag of a tree or a blob): nothing to judge
			notes = append(notes, "budgetgate: NOT JUDGED push of "+where+": "+u.localOID+" is not a commit; allowed")
			continue
		default:
			r, n := unjudgedVerdict(top, []string{err.Error()}, skip)
			say(where, r, n)
			continue
		}
		rev := strings.TrimSpace(s)
		upstream := ""
		if b, ok := strings.CutPrefix(u.localRef, "refs/heads/"); ok {
			upstream = b
		}
		// the remote's tip, when this clone has it, is a base too: what the remote
		// already holds is not what this push brings. A new branch (zero) has none.
		var extra []string
		if !isZeroOID(u.remoteOID) {
			if _, err := gitIn(top, "cat-file", "-e", u.remoteOID+"^{commit}"); err == nil {
				extra = append(extra, u.remoteOID)
			}
		}
		key := rev + "|" + upstream + "|" + strings.Join(extra, ",")
		if judged[key] {
			continue
		}
		judged[key] = true
		r, n := safeJudgeRev(top, rev, upstream, skip, extra...)
		say(where, r, n)
	}
	return prePushReport(errOut, refused, notes)
}

// prePushReport prints the verdict and returns the hook's exit status.
func prePushReport(errOut io.Writer, refused, notes []string) int {
	if len(notes) > 0 {
		fmt.Fprintln(errOut, strings.Join(notes, "\n"))
	}
	if len(refused) == 0 {
		return 0
	}
	fmt.Fprintln(errOut, "⛔ budgetgate pre-push: this push is refused.\n\n"+strings.Join(refused, "\n\n"))
	return 1
}

// judgeRevFn is a variable so that a test can make the judge fail.
var judgeRevFn = judgeRev

// safeJudgeRev is judgeRev that turns a panic into an unjudged verdict.
func safeJudgeRev(top, rev, ref, skip string, extra ...string) (r, n string) {
	defer func() {
		if p := recover(); p != nil {
			r, n = unjudgedVerdict(top, []string{fmt.Sprintf("the judge failed: %v", p)}, skip)
		}
	}()
	return judgeRevFn(top, rev, ref, skip, extra...)
}
