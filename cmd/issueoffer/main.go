// Copyright (c) the go-fleettools authors.
// SPDX-License-Identifier: BSD-3-Clause

// Command issueoffer is a Stop hook that refuses a reply whose closing
// paragraph OFFERS to open an issue ("veux-tu que j'ouvre une issue ?", "shall
// I file an issue?").
//
// ⛔ Why. On 2026-12-15 the user said « moi c'est pas des issues que je veux
// c'est des PR ». On 2026-12-17 a session still ended a reply asking whether to
// publish a version "et que j'ouvre une issue pour le cas du descripteur".
// ghissue already gates the ACTION (--instead-of-pr); nothing gated the OFFER
// in prose, which is where the user is asked to approve the detour. The remedy
// is the work itself: a regression test and the fix, or a draft PR carrying a
// prototype.
//
// It judges only the LAST TWO paragraphs of the final reply of the turn, in French
// and English. A mention that is not an offer passes (issue #178 fermée, ferme
// l'issue #178, commented on fleettools#363, closes #12, the issue is that…).
// Negations are not parsed: "no need to open an issue" is refused too, and a
// false refusal costs one rewrite.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/go-fleettools/fleettools/internal/fleet"
	cli "github.com/go-fleettools/fleettools/internal/hcli"
	"github.com/go-fleettools/fleettools/internal/transcript"
	"github.com/go-hamadryad/hamadryad/cobra"
)

const longHelp = `Refuses a reply whose closing paragraph offers to open, create or file an
issue, in French or English. The work is to be done as a PR instead: a
regression test plus the fix, or a draft PR carrying a prototype. An issue
stays for what cannot be done now, and the reply then says why, on a line of
its own:

  issue, not PR: <reason>

(a non-empty reason, not the literal <reason>; there is no boolean and no
environment variable; a waiver inside a code block, a code span or a block
quote is a quotation and does not count).

An offer is a frame addressed to the user (shall I, I'll, want me to, let me,
je peux, que j'ouvre, veux-tu que je) followed by a verb of opening (open, file,
create, raise, submit, log; ouvrir, créer, déposer, soumettre; gerunds too) and
an indefinite issue: "the CI log shows an issue" is not an offer.

  issueoffer --transcript <file>   judge the last reply of a transcript
  issueoffer --hook                answer a Stop payload read on stdin
  issueoffer why [-n N]            print the last N refusals it logged

Wire it in the Stop hooks of ~/.claude/settings.json:

  command: ~/.local/bin/issueoffer --hook

Text inside quotation marks, « », inline code spans, fenced blocks and block
quotes is not read. Only the last two paragraphs are judged; negations are not
parsed. It allows whenever it cannot read, refuses at most --max-blocks times a
turn, and is always status 0 under --hook (a Stop hook that exits 2 BLOCKS the
reply). With no flag, a payload on stdin is judged as --hook would; from a
script, close stdin: issueoffer </dev/null.
Exit status otherwise: 0 clean, 1 a finding OR a question that could not be put.`

func main() {
	fleet.WarnIfStale(os.Stderr)
	cli.RunStopHook(RootCmd())
}

var stdinIsTerminal = func(f *os.File) bool {
	st, err := f.Stat()
	return err != nil || st.Mode()&os.ModeCharDevice != 0
}

var now = time.Now

// stateDir is the seam tests redirect.
var stateDir = func() (string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "fleettools", "issueoffer"), nil
}

// RootCmd builds the command.
func RootCmd() *cobra.Command {
	var tr string
	var hook bool
	var maxBlocks int
	c := cli.New("issueoffer [--transcript <file> | --hook | why]",
		"refuse a reply that offers to open an issue instead of doing the PR", longHelp)
	c.Flags().StringVar(&tr, "transcript", "", "transcript .jsonl to judge the last reply of")
	c.Flags().BoolVar(&hook, "hook", false, "read a Stop hook payload on stdin and answer the hook protocol")
	c.Flags().IntVar(&maxBlocks, "max-blocks", 2, "refuse at most this many times in one turn")
	c.RunE = func(cmd *cobra.Command, args []string) error {
		if cli.HelpRequested(cmd) {
			return nil
		}
		if tr == "" {
			if f, ok := cmd.InOrStdin().(*os.File); ok && !hook && stdinIsTerminal(f) {
				fmt.Fprintln(cli.Err(cmd), "issueoffer: allowing: no --transcript and no Stop payload on stdin; pass --transcript <file> or --hook")
				return nil
			}
			return runHook(cmd, maxBlocks)
		}
		r, err := replyOfFile(tr)
		if err != nil {
			return cli.Unanswerable("%v", err)
		}
		p, ok := judge(r.text)
		if !ok {
			fmt.Fprintln(cli.Out(cmd), "CLEAN")
			return nil
		}
		fmt.Fprintln(cli.Out(cmd), reason(p))
		return cli.Found("the closing paragraph offers to open an issue")
	}
	c.AddCommand(whyCmd())
	return c
}

// ------------------------------------------------------------ the reply

// reply is the final reply of the last turn.
type reply struct {
	anchor string // uuid of the user message that opened the turn
	uuid   string // uuid of the entry holding the text
	text   string
}

// scanTurn returns the last turn found in buf, and whether it was opened inside
// buf (a tail window can start in the middle of a turn).
func scanTurn(buf []byte) (r reply, opened bool, err error) {
	err = transcript.Scan(bytes.NewReader(buf), func(e transcript.Entry, m transcript.Message) {
		switch {
		case e.Type == "user" && transcript.IsUserTurn(e, m):
			r, opened = reply{anchor: e.UUID}, true
		case e.Type == "assistant" && !e.IsAPIErrorMessage:
			var parts []string
			for _, b := range transcript.Blocks(m.Content) {
				if b.Type == "text" && strings.TrimSpace(b.Text) != "" {
					parts = append(parts, b.Text)
				}
			}
			if len(parts) > 0 {
				r.uuid, r.text = e.UUID, strings.Join(parts, "\n")
			}
		}
	})
	return r, opened, err
}

var (
	// firstWindow is the size of the first tail read; it grows fourfold.
	firstWindow = int64(1 << 20)
	// maxTailBytes caps what is read into memory: a turn that does not open
	// inside it is not judged, and the hook allows.
	maxTailBytes = int64(64 << 20)
)

// replyOf reads a growing tail of r until the last turn's opening is inside it.
func replyOf(r io.ReaderAt, size int64) (reply, error) {
	for window := firstWindow; ; window *= 4 {
		off := max(size-window, 0)
		if size-off > maxTailBytes {
			return reply{}, fmt.Errorf("the last turn does not open within %d bytes of the transcript", maxTailBytes)
		}
		buf := make([]byte, size-off)
		if _, err := r.ReadAt(buf, off); err != nil && err != io.EOF {
			return reply{}, err
		}
		if off > 0 {
			// The window starts mid-line: drop that line.
			if i := bytes.IndexByte(buf, '\n'); i >= 0 {
				buf = buf[i+1:]
			} else {
				buf = nil
			}
		}
		rep, opened, err := scanTurn(buf)
		if err != nil {
			return reply{}, err
		}
		if opened || off == 0 {
			return rep, nil
		}
	}
}

// readerAt is a seam: tests wrap the file in a reader that fails after a few
// reads, so a loop that no longer ends is an assertion, not a hang.
var readerAt = func(f *os.File) io.ReaderAt { return f }

func replyOfFile(path string) (reply, error) {
	// A FIFO or a device would block os.Open for ever, and a hook that does not
	// answer blocks the session: only a regular file is read.
	if st, err := os.Stat(path); err == nil && !st.Mode().IsRegular() {
		return reply{}, fmt.Errorf("%s is not a regular file", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return reply{}, err
	}
	defer f.Close()
	st, err := fstat(f)
	if err != nil {
		return reply{}, err
	}
	return replyOf(readerAt(f), st.Size())
}

// fstat is the seam a test uses to make a stat fail.
var fstat = (*os.File).Stat

// reason is the text sent back to the model.
func reason(p string) string {
	return fmt.Sprintf("The closing paragraph of this reply offers to open an issue: %q\n"+
		"The user wants PRs, not issues (2026-12-15). Do the work as a PR now: a regression test plus the fix, or a draft PR carrying a prototype. "+
		"Keep an issue only for what cannot be done now, and then say WHY, on a line of its own in the reply: `issue, not PR: <reason>`. "+
		"Say it in your NEXT turn; the text already written cannot be edited.", clip(p, 300))
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// ------------------------------------------------------------ the hook

type stopPayload struct {
	SessionID      string `json:"session_id"`
	TranscriptPath string `json:"transcript_path"`
	AgentID        string `json:"agent_id"`

	StopHookActive       bool   `json:"stop_hook_active"`
	LastAssistantMessage string `json:"last_assistant_message"`
}

type hookAnswer struct {
	Decision string `json:"decision,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

func allow(cmd *cobra.Command, format string, a ...any) error {
	if format != "" {
		fmt.Fprintf(cli.Err(cmd), "issueoffer: allowing: "+format+"\n", a...)
	}
	return answer(cmd, hookAnswer{})
}

func answer(cmd *cobra.Command, a hookAnswer) error {
	b, _ := json.Marshal(a)
	fmt.Fprintln(cli.Out(cmd), string(b))
	return nil
}

// turnState is what is kept between two Stops of one turn.
type turnState struct {
	Anchor   string `json:"anchor"`
	Refusals int    `json:"refusals"`
}

var sessionRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,100}$`)

func statePath(session string) (string, bool) {
	if !sessionRE.MatchString(session) {
		return "", false
	}
	dir, err := stateDir()
	if err != nil || !filepath.IsAbs(dir) {
		return "", false
	}
	return filepath.Join(dir, "sessions", session+".json"), true
}

func runHook(cmd *cobra.Command, maxBlocks int) error {
	raw, err := io.ReadAll(io.LimitReader(cmd.InOrStdin(), 1<<20))
	if err != nil {
		return allow(cmd, "cannot read the hook payload: %v", err)
	}
	var p stopPayload
	if err := json.Unmarshal(raw, &p); err != nil {
		return allow(cmd, "the hook payload is not JSON: %v", err)
	}
	if p.TranscriptPath == "" && p.LastAssistantMessage == "" {
		return allow(cmd, "the hook payload names no transcript")
	}
	if p.AgentID != "" {
		return allow(cmd, "the payload is a subagent's")
	}
	// stop_hook_active is the protocol's own loop signal: the model is already
	// continuing because a Stop hook blocked. The sibling hooks stand down on it
	// (mergedcheck, statecheck, replystamp); the per-session count below bounds
	// the loop on its own too.
	if p.StopHookActive {
		return allow(cmd, "stop_hook_active: standing down")
	}
	var r reply
	if p.TranscriptPath != "" {
		var err error
		r, err = replyOfFile(p.TranscriptPath)
		if err != nil && p.LastAssistantMessage == "" {
			return allow(cmd, "%v", err)
		}
	}
	// The hooks reference (Stop input) gives last_assistant_message and says the
	// transcript "isn't guaranteed to include the final message at Stop time on
	// all versions": judge the message when it is there, and the transcript's
	// last reply only when it is not. The transcript still gives the turn anchor.
	if p.LastAssistantMessage != "" {
		r.text = p.LastAssistantMessage
	}
	para, ok := judge(r.text)
	if !ok {
		return allow(cmd, "")
	}
	// ⛔ IF IT CANNOT REMEMBER, IT MUST NOT REFUSE: a refusal it cannot count is
	// one it cannot stop.
	path, ok := statePath(p.SessionID)
	if !ok {
		return allow(cmd, "cannot keep state for this session, so cannot bound a refusal")
	}
	var st turnState
	if b, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(b, &st)
	}
	anchor := r.anchor
	if anchor == "" {
		anchor = "partial"
	}
	if st.Anchor != anchor {
		st = turnState{Anchor: anchor}
	}
	if st.Refusals >= maxBlocks {
		return allow(cmd, "already refused %d times this turn: standing down", st.Refusals)
	}
	st.Refusals++
	b, _ := json.Marshal(st)
	if os.MkdirAll(filepath.Dir(path), 0o755) != nil || os.WriteFile(path, b, 0o600) != nil {
		return allow(cmd, "cannot record the refusal, so cannot bound it")
	}
	pruneSessions(filepath.Dir(path), now())
	recordDeny(p.SessionID, p.TranscriptPath, r.uuid, para)
	return answer(cmd, hookAnswer{Decision: "block", Reason: reason(para)})
}

const (
	sessionMaxAge   = 7 * 24 * time.Hour
	sessionPruneMax = 50 // entries examined per run, so a Stop never walks a huge directory
)

// readDir is the seam a test uses to fail a read part-way.
var readDir = os.ReadDir

// pruneSessions removes the state files of sessions untouched for a week. It
// examines at most sessionPruneMax entries and never fails the caller.
func pruneSessions(dir string, at time.Time) {
	entries, err := readDir(dir)
	if err != nil {
		return // ReadDir may hand back the entries read so far: a failed read prunes nothing
	}
	for i, e := range entries {
		if i >= sessionPruneMax {
			return
		}
		info, err := e.Info()
		if err != nil || !e.Type().IsRegular() || filepath.Ext(e.Name()) != ".json" {
			continue
		}
		if at.Sub(info.ModTime()) > sessionMaxAge {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// ------------------------------------------------------------ the deny log

const maxLogBytes = 1 << 20

type denyRecord struct {
	Time       string `json:"time"`
	Session    string `json:"session"`
	Transcript string `json:"transcript"`
	UUID       string `json:"uuid"`
	Paragraph  string `json:"paragraph"`
}

// denyLogPath is "" when there is no state directory.
func denyLogPath() string {
	dir, err := stateDir()
	if err != nil || !filepath.IsAbs(dir) {
		return ""
	}
	return filepath.Join(dir, "denials.jsonl")
}

// recordDeny appends a record to the log; it never fails the caller.
func recordDeny(session, transcript, uuid, paragraph string) {
	path := denyLogPath()
	if path == "" {
		return
	}
	b, _ := json.Marshal(denyRecord{Time: now().Format(time.RFC3339), Session: session,
		Transcript: transcript, UUID: uuid, Paragraph: clip(paragraph, 300)})
	_ = appendLog(path, append(b, '\n'))
}

// appendLog is the seam a test uses to see whether a record was written.
var appendLog = appendLine

// appendLine appends b to the file at path, rotating it at maxLogBytes.
func appendLine(path string, b []byte) error {
	_ = os.MkdirAll(filepath.Dir(path), 0o755) // OpenFile reports what is still missing
	if fi, err := os.Stat(path); err == nil && fi.Size() >= maxLogBytes {
		_ = os.Rename(path, path+".1")
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	return errors.Join(err, f.Close())
}

func whyCmd() *cobra.Command {
	var n int
	c := &cobra.Command{
		Use:           "why",
		Short:         "print the last refusals this gate logged",
		SilenceUsage:  true,
		SilenceErrors: true,
		Args:          cobra.NoArgs,
	}
	c.Flags().IntVarP(&n, "n", "n", 5, "how many records")
	c.RunE = func(cmd *cobra.Command, args []string) error {
		path := denyLogPath()
		if path == "" {
			return cli.Unanswerable("no state directory to read the log from")
		}
		if _, err := os.Stat(path); err != nil {
			return cli.Unanswerable("no refusal logged yet: %v", err)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return cli.Unanswerable("%v", err)
		}
		lines := bytes.Split(bytes.TrimSpace(b), []byte{'\n'})
		if len(lines) > n {
			lines = lines[len(lines)-n:]
		}
		for _, l := range lines {
			var r denyRecord
			if json.Unmarshal(l, &r) != nil {
				fmt.Fprintf(cli.Out(cmd), "unreadable record: %.80s\n", l)
				continue
			}
			fmt.Fprintf(cli.Out(cmd), "%s session %s uuid %s\n  %q\n", r.Time, r.Session, r.UUID, r.Paragraph)
		}
		return nil
	}
	return c
}
