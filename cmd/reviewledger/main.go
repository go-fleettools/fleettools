// Copyright (c) the go-fleettools authors.
// SPDX-License-Identifier: BSD-3-Clause

// Command reviewledger lets ghmerge/ghrelease check a record of which agent
// POSTED a review comment: a different agent than the caller, of type reviewer
// or security. It records the poster, not the reviewer, and it attests rather
// than proves: agent_id and agent_type come from the harness hook input, and
// STEP 0 (capturing real hook input) has not been run.
//
// Every agent posts to GitHub as the same user, so GitHub cannot say. The
// harness can: a hook's stdin carries session_id, agent_id and agent_type.
//
//	reviewledger --hook   PostToolUse(Bash): record each ghissue comment that
//	                      holds a Verdict line; PreToolUse(Bash): refuse a
//	                      ghmerge/ghrelease --review whose comment has no signed
//	                      record by another agent of an accepted type.
//	reviewledger --capture   write the raw stdin to a durable file (STEP 0:
//	                      the forgeability test; combine with --hook to keep
//	                      working). reviewledger --inspect <file>... judges them.
//
// See the package comment of internal/reviewledger for what the signature does
// and does not protect.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/go-fleettools/fleettools/internal/fleet"
	"github.com/go-fleettools/fleettools/internal/ghclient"
	"github.com/go-fleettools/fleettools/internal/ghtoken"
	cli "github.com/go-fleettools/fleettools/internal/hcli"
	rl "github.com/go-fleettools/fleettools/internal/reviewledger"
	"github.com/go-hamadryad/hamadryad/cobra"
)

var (
	stdin io.Reader = os.Stdin
	now             = time.Now
	// newKeys and newFetcher are the seams the tests replace.
	newKeys    = func() rl.KeyStore { exe, _ := os.Executable(); return rl.Keychain{Exe: exe} }
	newFetcher = func() (Fetcher, error) { return ghFetcher{}, nil }
)

// drive is the seam for the hook-mode run.
var drive = cli.Drive

func main() {
	entry(os.Args[1:], os.Stdout, os.Stderr, func() {
		// Not in hook mode: this runs around Bash calls, and the staleness
		// check is a network round trip.
		fleet.WarnIfStale(os.Stderr)
		cli.Run(RootCmd())
	})
}

// entry runs the command in hook mode, where the status belongs to the
// protocol (always 0), or calls plain.
func entry(args []string, out, errw io.Writer, plain func()) {
	if !hookMode(args) {
		plain()
		return
	}
	if code := drive(RootCmd(), args, out, errw); code != 0 {
		reason := fmt.Sprintf("NOT judged: the command itself failed (status %d)", code)
		fmt.Fprintf(errw, "reviewledger: %s\n", reason)
		// Not judged is not allowed: the protocol's status is 0, so the refusal
		// travels as the deny a PreToolUse hook reads.
		if err := deny(out, reason); err != nil {
			fmt.Fprintf(errw, "reviewledger: the refusal could not be written: %v\n", err)
		}
	}
}

func hookMode(args []string) bool {
	for _, a := range args {
		name, value, _ := strings.Cut(a, "=")
		if name == "--hook" || name == "-hook" {
			b, err := strconv.ParseBool(value)
			return err != nil || b
		}
	}
	return false
}

const long = `reviewledger records WHO posted each review comment, from the hook input the
harness writes (agent_id, agent_type), and refuses a merge or release whose
--review comment was not posted by a different agent of type reviewer or
security, for the pull request the command merges. Every comment needs a signed
record, whatever its GitHub login; whatever cannot be read refuses.

  reviewledger --hook       PostToolUse / PreToolUse payload on stdin
  reviewledger --capture    keep the raw stdin under the user config dir
  reviewledger --inspect F  print the identity fields of captured files

Exit status outside --hook: 0 ok, 1 a finding, 2 the question could not be put.
Under --hook the status is always 0 and a refusal travels as JSON on stdout.`

// RootCmd builds the command.
func RootCmd() *cobra.Command {
	var hook, capture, inspect bool
	root := cli.New("reviewledger [file...]", "Record which agent posted a review comment", long)
	root.RunE = func(cmd *cobra.Command, args []string) error {
		if inspect {
			return inspectFiles(cmd, args)
		}
		if !hook && !capture {
			return cli.Unanswerable("nothing to do: name --hook, --capture or --inspect")
		}
		in, raw, perr := rl.ReadHook(stdin)
		if capture {
			dir, err := rl.CaptureDir()
			if err == nil {
				var name string
				if name, err = rl.Capture(dir, raw, now()); err == nil {
					fmt.Fprintf(cli.Err(cmd), "reviewledger: captured %d bytes to %s\n", len(raw), name)
				}
			}
			if err != nil {
				fmt.Fprintf(cli.Err(cmd), "reviewledger: capture FAILED: %v\n", err)
			}
		}
		if !hook {
			return nil
		}
		if perr != nil {
			fmt.Fprintf(cli.Err(cmd), "reviewledger: NOT judged: payload unreadable: %v\n", perr)
			// A PostToolUse payload gates nothing (a merge without its record
			// refuses); any other, or one whose event cannot be told, refuses.
			if rl.EventHint(raw) == "PostToolUse" {
				return nil
			}
			return deny(cli.Out(cmd), "NOT judged: hook payload unreadable: "+perr.Error())
		}
		// A payload that does not say which tool ran what is not judged, and
		// says so, under ANY event: if the harness renames a field, the gate
		// must not open without a word.
		// A named lifecycle event (Stop, SessionStart...) that carries neither a
		// tool nor a command is not a tool call: nothing to judge, nothing missing.
		lifecycle := contains(lifecycleEvents, in.EventName) && in.ToolName == "" && in.ToolInput.Command == ""
		// (an event name outside lifecycleEvents is not trusted to be one: a
		// harness that renamed the event AND the fields would open the gate)
		if why := missing(in); why != "" && !lifecycle {
			fmt.Fprintf(cli.Err(cmd), "reviewledger: NOT judged: %s\n", why)
			if in.EventName == "PostToolUse" { // gates nothing: the missing record refuses the merge
				return nil
			}
			return deny(cli.Out(cmd), "NOT judged: "+why)
		}
		switch in.EventName {
		case "PostToolUse":
			return post(cmd, in)
		case "PreToolUse":
			return pre(cmd, in)
		}
		// An event this hook does not judge itself (a missing or misspelt
		// hook_event_name, or a lifecycle one) is refused when its Bash command
		// cannot be judged or names --review. `null` and `{}` never get here:
		// missing() refuses them above.
		urls, _, uerr := rl.ReviewURLs(in.ToolInput.Command)
		if in.ToolName == "Bash" && uerr != nil {
			fmt.Fprintf(cli.Err(cmd), "reviewledger: NOT judged: %v\n", uerr)
			return deny(cli.Out(cmd), "NOT judged: "+uerr.Error())
		}
		if in.ToolName == "Bash" && len(urls) > 0 {
			fmt.Fprintf(cli.Err(cmd), "reviewledger: NOT judged: unknown hook event %q\n", in.EventName)
			return deny(cli.Out(cmd), fmt.Sprintf("NOT judged: unknown hook event %q on a command that names --review", in.EventName))
		}
		return nil
	}
	f := root.Flags()
	f.BoolVar(&hook, "hook", false, "read a PreToolUse/PostToolUse payload on stdin")
	f.BoolVar(&capture, "capture", false, "write the raw stdin to a durable file (forgeability test)")
	f.BoolVar(&inspect, "inspect", false, "print the identity fields of captured files")
	return root
}

func inspectFiles(cmd *cobra.Command, files []string) error {
	if len(files) == 0 {
		return cli.Unanswerable("name at least one captured file")
	}
	for _, p := range files {
		raw, err := os.ReadFile(p)
		if err != nil {
			return cli.Unanswerable("%v", err)
		}
		m, err := rl.Fields(raw)
		if err != nil {
			return cli.Unanswerable("%s: %v", p, err)
		}
		fmt.Fprintf(cli.Out(cmd), "%s\n", p)
		for _, k := range []string{"hook_event_name", "tool_name", "session_id", "agent_id", "agent_type", "transcript_path"} {
			fmt.Fprintf(cli.Out(cmd), "  %-16s %s\n", k, m[k])
		}
	}
	return nil
}

// maxBody bounds the body file the hook reads.
const maxBody = 1 << 20

// post records a ghissue comment that holds a Verdict line.
func post(cmd *cobra.Command, in rl.HookInput) error {
	errw := cli.Err(cmd)
	if in.ToolName != "Bash" {
		return nil
	}
	path, ok, perr := rl.GhissueBodyFile(in.ToolInput.Command)
	if perr != nil {
		fmt.Fprintf(errw, "reviewledger: NOT recorded: %v\n", perr)
		return nil
	}
	if !ok {
		return nil
	}
	urls := rl.CommentURLs(in.Stdout())
	var comment string
	if len(urls) == 1 {
		comment = urls[0]
	} else {
		fmt.Fprintf(errw, "reviewledger: NOT recorded: ghissue printed %d comment URL(s), need exactly 1 (ghissue must print it)\n", len(urls))
		return nil
	}
	path, err := rl.ResolveBodyFile(path, in.Cwd)
	if err != nil {
		fmt.Fprintf(errw, "reviewledger: NOT recorded: %v\n", err)
		return nil
	}
	local, err := readBody(path)
	if err != nil || len(local) > maxBody {
		fmt.Fprintf(errw, "reviewledger: NOT recorded: body file unreadable or over %d bytes\n", maxBody)
		return nil
	}
	if !rl.HasVerdictLine(local) {
		return nil
	}
	repo, n, id, ok := rl.ParseCommentURL(comment)
	if !ok {
		fmt.Fprintf(errw, "reviewledger: NOT recorded: %q is not a comment URL\n", comment)
		return nil
	}
	// The record binds the comment AS GITHUB STORES IT: ghissue may append to
	// the file's text (the private-path waiver stamp), so a hash of the file
	// would never match the comment the merge gate reads back.
	body, err := storedBody(repo, id)
	if err != nil {
		fmt.Fprintf(errw, "reviewledger: NOT recorded: comment unreadable after posting: %v\n", err)
		return nil
	}
	if len(body) > maxBody || !strings.HasPrefix(norm(body), norm(local)) || !rl.HasVerdictLine(body) {
		fmt.Fprintf(errw, "reviewledger: NOT recorded: the stored comment is not the body file ghissue was given (or is over %d bytes)\n", maxBody)
		return nil
	}
	heads := rl.HeadSHAs(body)
	if len(heads) == 0 {
		fmt.Fprintf(errw, "reviewledger: NOT recorded: the body names no full 40-hex head SHA\n")
		return nil
	}
	key, err := newKeys().Key(true)
	if err != nil {
		fmt.Fprintf(errw, "reviewledger: NOT recorded: %v\n", err)
		return nil
	}
	rec := rl.Sign(key, rl.Record{
		V: rl.Version, URL: comment, Repo: repo, Number: n, Heads: heads,
		SessionID: in.SessionID, AgentID: in.AgentID, AgentType: in.AgentType,
		Time: now().UTC().Format(time.RFC3339), BodySHA256: rl.BodyHash(body),
	})
	lp, err := rl.LedgerPath()
	if err == nil {
		err = rl.Ledger{Path: lp}.Append(rec)
	}
	if err != nil {
		fmt.Fprintf(errw, "reviewledger: NOT recorded: %v\n", err)
		return nil
	}
	fmt.Fprintf(errw, "reviewledger: recorded %s as agent_type=%q\n", comment, in.AgentType)
	return nil
}

// storedBody reads the comment back from GitHub (GET returns `body` as
// stored: https://docs.github.com/en/rest/issues/comments).
func storedBody(repo, id string) ([]byte, error) {
	fe, err := newFetcher()
	if err != nil {
		return nil, err
	}
	_, body, err := fe.Comment(repo, id)
	return body, err
}

// norm makes the line ends and the edges of a text comparable: GitHub is free
// to store CRLF, and ghissue may append after the file's last line.
func norm(s []byte) string {
	return strings.TrimSpace(strings.ReplaceAll(string(s), "\r\n", "\n"))
}

// readBody reads at most maxBody+1 bytes of path, so the caller can tell
// "over the bound" without reading a large file whole.
func readBody(path string) ([]byte, error) {
	// A failed Open leaves f nil, whose Read and Close both report
	// os.ErrInvalid: the joined error carries the Open failure first.
	f, oerr := os.Open(path)
	b, rerr := io.ReadAll(io.LimitReader(f, maxBody+1))
	return b, errors.Join(oerr, rerr, f.Close())
}

// Fetcher is what the gate asks GitHub.
type Fetcher interface {
	Comment(repo, id string) (author string, body []byte, err error)
	PRHead(repo string, n int) (string, error)
}

// pre refuses ghmerge/ghrelease --review without an independent signed record
// for the pull request the command merges.
func pre(cmd *cobra.Command, in rl.HookInput) error {
	if in.ToolName != "Bash" {
		return nil
	}
	// Not gated, or gated without --review (ghmerge's own rule): no URLs.
	urls, _, uerr := rl.ReviewURLs(in.ToolInput.Command)
	if uerr != nil {
		return deny(cli.Out(cmd), "NOT judged: "+uerr.Error())
	}
	if len(urls) == 0 {
		return nil
	}
	repo, n, err := rl.MergeTarget(in.ToolInput.Command)
	if err != nil {
		return deny(cli.Out(cmd), "NOT judged: "+err.Error())
	}
	for _, u := range urls {
		if reason := judge(u, rl.Caller{AgentID: in.AgentID}, repo, n, cli.Err(cmd)); reason != "" {
			return deny(cli.Out(cmd), reason)
		}
	}
	return nil
}

// lifecycleEvents are the Claude Code hook events that are not tool calls.
var lifecycleEvents = []string{"Stop", "SubagentStop", "SubagentStart", "SessionStart", "SessionEnd",
	"UserPromptSubmit", "Notification", "PreCompact"}

func contains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

// missing names what a payload lacks for its command to be judged, "" when it
// holds a Bash command or names another tool. A tool_name that is Bash in
// another spelling, or another tool that carries a command, is not guessed.
func missing(in rl.HookInput) string {
	switch {
	case in.ToolName == "":
		return "the hook payload has no tool_name (absent, empty or renamed): no command can be judged"
	case in.ToolName == "Bash" && in.ToolInput.Command == "":
		return `the hook payload has no tool_input.command (absent, empty or renamed) for tool_name "Bash"`
	case in.ToolName != "Bash" && strings.EqualFold(in.ToolName, "bash"):
		return fmt.Sprintf(`tool_name %q is not "Bash" but reads like it: renamed? no command is judged`, in.ToolName)
	case in.ToolName != "Bash" && in.ToolInput.Command != "":
		return fmt.Sprintf(`tool_name %q is not "Bash" but the payload carries a tool_input.command`, in.ToolName)
	}
	return ""
}

// deny writes the PreToolUse refusal. It is also how a run that could not
// judge says so: "NOT judged" is a refusal, never a silence.
func deny(w io.Writer, reason string) error {
	out := map[string]any{"hookSpecificOutput": map[string]string{
		"hookEventName":            "PreToolUse",
		"permissionDecision":       "deny",
		"permissionDecisionReason": "reviewledger: " + reason,
	}}
	return json.NewEncoder(w).Encode(out)
}

// judge returns "" to allow and a reason to refuse, for a --review url given to
// a command that merges repo#n. Fail closed: whatever it cannot read refuses,
// because "NOT judged" is not "independent". Every comment, whatever its
// GitHub login, needs a signed record: the login says nothing about the agent.
func judge(url string, caller rl.Caller, repo string, n int, errw io.Writer) string {
	urepo, un, id, ok := rl.ParseCommentURL(url)
	if !ok {
		return fmt.Sprintf("--review %q is not a GitHub comment URL", url)
	}
	if !strings.EqualFold(urepo, repo) || un != n {
		return fmt.Sprintf("%s is a comment on %s#%d, but this command merges %s#%d", url, urepo, un, repo, n)
	}
	fe, err := newFetcher()
	if err != nil {
		return "NOT judged: " + err.Error()
	}
	_, body, err := fe.Comment(urepo, id)
	if err != nil {
		return "NOT judged: comment unreadable: " + err.Error()
	}
	lp, err := rl.LedgerPath()
	if err != nil {
		return "NOT judged: " + err.Error()
	}
	recs, bad, err := rl.Ledger{Path: lp}.Read()
	if err != nil {
		return "NOT judged: ledger unreadable: " + err.Error()
	}
	var note string
	if bad > 0 {
		note = fmt.Sprintf(" (%d ledger line(s) unreadable and ignored)", bad)
		fmt.Fprintf(errw, "reviewledger: %d ledger line(s) unreadable and ignored\n", bad)
	}
	key, err := newKeys().Key(false)
	if err != nil {
		return "NOT judged: " + err.Error()
	}
	head, err := fe.PRHead(repo, n)
	if err != nil {
		return "NOT judged: PR head unreadable: " + err.Error()
	}
	if err := rl.Verify(key, recs, url, rl.Facts{Repo: repo, Number: n, PRHead: head, CommentBody: body}, caller); err != nil {
		return fmt.Sprintf("%s: %v%s", url, err, note)
	}
	return ""
}

// ghFetcher asks the REST API with the token file.
type ghFetcher struct {
	tokenFile string // "" is ~/.github-token
	base      string // "" is api.github.com; a test points it at a local server
}

func (g ghFetcher) get(path string, v any) error {
	tok, err := ghtoken.Read(g.tokenFile)
	if err != nil {
		return err
	}
	c := ghclient.New(tok, 100)
	if g.base != "" {
		c.Base = g.base
	}
	r, err := c.Do("GET", path, nil)
	if err != nil {
		return err
	}
	if r.Status != 200 {
		return fmt.Errorf("GET %s: status %d", path, r.Status)
	}
	return json.Unmarshal(r.Body, v)
}

func (g ghFetcher) Comment(repo, id string) (string, []byte, error) {
	var c struct {
		Body string
		User struct{ Login string }
	}
	err := g.get("repos/"+repo+"/issues/comments/"+id, &c)
	return c.User.Login, []byte(c.Body), err
}

func (g ghFetcher) PRHead(repo string, n int) (string, error) {
	var p struct{ Head struct{ SHA string } }
	err := g.get(fmt.Sprintf("repos/%s/pulls/%d", repo, n), &p)
	return p.Head.SHA, err
}
