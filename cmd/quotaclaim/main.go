// Command quotaclaim is a Stop hook that refuses a reply in which the assistant
// cites a Claude usage limit (a 5-hour or weekly limit, "Sonnet unavailable",
// "resets at ...", a 429) unless a usage-limit error actually came back IN THE
// SAME TURN.
//
// ⛔ Why. A limit is a PAST state: the 429 describes the instant it was emitted,
// and the plan, the quota or the organisation change between two turns. Five
// times (the fourth and fifth on 2026-11-28) the assistant told the user a
// limit that was hours old, never re-probed, and once turned it into a ceiling
// on parallelism nobody asked for. modelgate already refuses a model-waiver that
// cites a limit without `probe: <HH:MM> <result>`; this guards the PROSE, where
// the same belief went through the message instead of the waiver.
//
// The turn is everything after the last real user message. The evidence is only
// what THIS turn observed: an API error entry that carries a usage-limit error,
// an is_error result of a launch (Agent, SendMessage, Task*, Workflow, Monitor)
// that carries one, a task notification that does, or a Bash whose first word is
// aiquota/quotapace and whose result is not an error. Relayed or quoted text (a
// note read, an agent's old report) is never evidence. A GitHub rate limit is
// another subject and is not evidence, nor a claim.
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-fleettools/fleettools/internal/cli"
	"github.com/go-fleettools/fleettools/internal/fleet"
	"github.com/go-fleettools/fleettools/internal/quotapat"
	"github.com/go-fleettools/fleettools/internal/transcript"
	"github.com/spf13/cobra"
)

const longHelp = `Refuses a reply that cites a Claude usage limit or quota (5-hour, weekly, rate
limit, "Sonnet unavailable", "resets at", a 429) when no usage-limit error came
back in the same turn.

  quotaclaim --transcript <file>   judge the last turn of a transcript
  quotaclaim --hook                answer a Stop payload read on stdin
  quotaclaim sweep [--last N] [--show] [dir]
                                   replay the gate over the N newest transcripts
                                   under dir (default ~/.claude/projects)
  quotaclaim why [-n N]            print the last N refusals it logged

Wire it in the Stop hooks of ~/.claude/settings.json:

  command: ~/.local/bin/quotaclaim --hook

A refusal says: probe first (SendMessage the stopped agent, or launch the work:
a fresh 429 is the test), then restate. A GitHub API rate limit is not a Claude
limit; a quotation, a code block or a sentence about the gates themselves is not
a claim. It allows whenever it cannot read or cannot count, refuses at most
--max-blocks times a turn, and is always status 0 under --hook.
Exit status otherwise: 0 clean, 1 a finding, 2 the question could not be put.`

func main() {
	fleet.WarnIfStale(os.Stderr)
	serve(os.Args[1:], os.Stdout, os.Stderr, func() { cli.Run(RootCmd()) })
}

// serve answers a hook invocation itself: a command that fails under --hook
// still answers "{}", because a status other than 0 is a block.
func serve(args []string, stdout, stderr io.Writer, plain func()) {
	if !hookMode(args) {
		plain()
		return
	}
	if code := cli.Drive(RootCmd(), args, stdout, stderr); code != 0 {
		fmt.Fprintf(stderr, "quotaclaim: allowing: the command itself failed (status %d)\n", code)
		fmt.Fprintln(stdout, "{}")
	}
}

func hookMode(args []string) bool {
	for _, a := range args {
		name, value, _ := strings.Cut(a, "=")
		if name != "--hook" && name != "-hook" {
			continue
		}
		if on, err := strconv.ParseBool(value); err != nil || on {
			return true
		}
	}
	return false
}

var stdin io.Reader = os.Stdin

var now = time.Now

// stateDir is the seam tests redirect.
var stateDir = func() (string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "fleettools", "quotaclaim"), nil
}

// RootCmd builds the command.
func RootCmd() *cobra.Command {
	var tr string
	var hook bool
	var maxBlocks int
	c := cli.New("quotaclaim [--transcript <file> | --hook | sweep | why]",
		"refuse a reply that cites a Claude usage limit no 429 of the turn backs", longHelp)
	c.Flags().StringVar(&tr, "transcript", "", "transcript .jsonl to judge the last turn of")
	c.Flags().BoolVar(&hook, "hook", false, "read a Stop hook payload on stdin and answer the hook protocol")
	c.Flags().IntVar(&maxBlocks, "max-blocks", 2, "refuse at most this many times in one turn")
	c.RunE = func(cmd *cobra.Command, args []string) error {
		if cli.HelpRequested(cmd) {
			return nil
		}
		if hook {
			return runHook(cmd, maxBlocks)
		}
		if tr == "" {
			return cli.Unanswerable("no transcript: pass --transcript <file>, or --hook to read a Stop payload on stdin")
		}
		t, err := lastTurnOfFile(tr)
		if err != nil {
			return cli.Unanswerable("%v", err)
		}
		fs := t.judge(nil)
		if len(fs) == 0 {
			fmt.Fprintln(cli.Out(cmd), "CLEAN")
			return nil
		}
		fmt.Fprintln(cli.Out(cmd), reason(fs))
		return cli.Found("the reply cites a Claude usage limit that no error of the turn backs")
	}
	c.AddCommand(sweepCmd(), whyCmd())
	return c
}

// ------------------------------------------------------------ the turn

type text struct{ uuid, s string }

// turn is what a judgement needs of one user turn.
type turn struct {
	anchor string
	// opened is false for the first, partial turn of a tail window.
	opened   bool
	texts    []text
	evidence bool
}

// isProbe reports whether a tool_use is a live measurement of the quota: a Bash
// whose command's FIRST word is aiquota or quotapace. A mention (a `cat` of a
// note about aiquota, an Agent prompt saying "do not run aiquota") is not one.
func isProbe(name string, input json.RawMessage) bool {
	if name != "Bash" {
		return false
	}
	var in struct {
		Command string `json:"command"`
	}
	if json.Unmarshal(input, &in) != nil {
		return false
	}
	first := strings.TrimSpace(in.Command)
	if i := strings.IndexAny(first, " \t\n;&|"); i >= 0 {
		first = first[:i]
	}
	switch filepath.Base(first) {
	case "aiquota", "quotapace":
		return true
	}
	return false
}

// failedLaunch is a tool whose own call can FAIL with a usage-limit error: a
// launch of work (a subagent, a message to one, a workflow, a task). Only an
// is_error result counts, never a result that relays an agent's old text
// ("agent stopped at 09:00: 429"), which is the very case this gate exists for.
// Read, Grep, Bash and the rest report the content of files, not the account.
func failedLaunch(name string) bool {
	switch name {
	case "Agent", "SendMessage", "Workflow", "Monitor":
		return true
	}
	return strings.HasPrefix(name, "Task")
}

func isNotification(e transcript.Entry, s string) bool {
	return e.TurnOrigin == "task_notification" || strings.Contains(s, "<task-notification")
}

// turnsOf scans a transcript and returns its turns in order.
func turnsOf(r io.Reader) ([]turn, error) {
	var turns []turn
	cur := &turn{}
	flush := func() { turns = append(turns, *cur) }
	names := map[string]string{}
	probes := map[string]bool{}
	err := transcript.Scan(r, func(e transcript.Entry, m transcript.Message) {
		switch {
		case e.Type == "user" && transcript.IsUserTurn(e, m):
			flush()
			cur = &turn{anchor: e.UUID, opened: true}
			if all := allText(m); isNotification(e, all) && quotapat.Evidence(all) {
				cur.evidence = true
			}
		case e.Type == "attachment":
			if s := string(e.Attachment); isNotification(e, s) && quotapat.Evidence(s) {
				cur.evidence = true
			}
		case e.Type == "user":
			for _, b := range transcript.Blocks(m.Content) {
				switch b.Type {
				case "tool_result":
					s := transcript.ResultText(b)
					switch {
					case probes[b.ToolUseID] && !b.IsError:
						// the probe ran and answered: the claim is then read.
						cur.evidence = true
					case b.IsError && failedLaunch(names[b.ToolUseID]) && quotapat.Evidence(s):
						cur.evidence = true
					}
				case "text":
					if isNotification(e, b.Text) && quotapat.Evidence(b.Text) {
						cur.evidence = true
					}
				}
			}
		case e.Type == "assistant":
			if e.IsAPIErrorMessage {
				// The API itself answered; only a USAGE-limit answer counts,
				// not a 500 or an overload.
				if quotapat.Evidence(allText(m)) {
					cur.evidence = true
				}
				return
			}
			var parts []string
			for _, b := range transcript.Blocks(m.Content) {
				switch b.Type {
				case "tool_use":
					if b.ID != "" {
						names[b.ID] = b.Name
					}
					// A fresh MEASUREMENT of the quota (aiquota, quotapace) is
					// the probe too, once its result comes back without an error.
					if b.ID != "" && isProbe(b.Name, b.Input) {
						probes[b.ID] = true
					}
				case "text":
					if strings.TrimSpace(b.Text) != "" {
						parts = append(parts, b.Text)
					}
				}
			}
			if len(parts) > 0 {
				cur.texts = append(cur.texts, text{e.UUID, strings.Join(parts, "\n")})
			}
		}
	})
	if err != nil {
		return []turn{{}}, err
	}
	flush()
	return turns, nil
}

func allText(m transcript.Message) string {
	var parts []string
	for _, b := range transcript.Blocks(m.Content) {
		if b.Type == "text" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// finding is a claim and the entry that made it.
type finding struct {
	uuid string
	quotapat.Claim
}

// claims returns every claim of the turn, evidence or not, skipping the entries
// in skip (already refused).
func (t turn) claims(skip map[string]bool) []finding {
	var out []finding
	for _, x := range t.texts {
		if skip[x.uuid] {
			continue
		}
		for _, c := range quotapat.Claims(x.s) {
			out = append(out, finding{x.uuid, c})
		}
	}
	return out
}

// judge is the verdict: nothing when a usage-limit error came back in the turn.
func (t turn) judge(skip map[string]bool) []finding {
	if t.evidence {
		return nil
	}
	return t.claims(skip)
}

// fstat is the seam a test uses to make a stat fail.
var fstat = (*os.File).Stat

func lastTurnOfFile(path string) (turn, error) {
	f, err := os.Open(path)
	if err != nil {
		return turn{}, err
	}
	defer f.Close()
	st, err := fstat(f)
	if err != nil {
		return turn{}, err
	}
	return lastTurn(f, st.Size())
}

// firstWindow is the size of the first tail read; it grows fourfold.
var firstWindow = int64(1 << 20)

func lastTurn(f io.ReaderAt, size int64) (turn, error) {
	// Read a tail and grow it until the turn's opening entry is inside it.
	window := firstWindow
	for try := 0; try < maxWindows; try++ {
		off := size - window
		window *= 4
		if off < 0 {
			off = 0
		}
		if size-off > maxTailBytes {
			return turn{}, fmt.Errorf("the last turn does not open within %d bytes of the transcript", maxTailBytes)
		}
		buf := make([]byte, size-off)
		if _, err := f.ReadAt(buf, off); err != nil && err != io.EOF {
			return turn{}, err
		}
		if off > 0 {
			// The window starts mid-line: drop that line.
			if i := bytes.IndexByte(buf, '\n'); i >= 0 {
				buf = buf[i+1:]
			} else {
				buf = nil
			}
		}
		ts, err := turnsOf(bytes.NewReader(buf))
		if err != nil {
			return turn{}, err
		}
		last := ts[len(ts)-1]
		if last.opened || off == 0 {
			if !last.opened && len(last.texts) == 0 {
				return turn{}, fmt.Errorf("the transcript holds no turn")
			}
			return last, nil
		}
	}
	return turn{}, errors.New("the last turn does not open inside any window")
}

// maxWindows bounds the number of growths.
const maxWindows = 12

// maxTailBytes caps what is read into memory, as statecheck does (64 MiB): a
// turn that does not open inside it is not judged, and the hook allows.
var maxTailBytes = int64(64 << 20)

// reason is the text sent back to the model.
func reason(fs []finding) string {
	var b strings.Builder
	b.WriteString("This reply cites a Claude usage limit or quota, and no usage-limit error (429, \"hit your ... limit\", rate_limit_error) came back in THIS turn. A limit is a PAST state: the 429 describes the instant it was emitted, and the plan, the quota or the organisation change between turns (memory feedback-test-before-declaring-blocked, recurrences x4 and x5, 2026-11-28).\n")
	for i, f := range fs {
		if i == 3 {
			fmt.Fprintf(&b, "... and %d more.\n", len(fs)-3)
			break
		}
		fmt.Fprintf(&b, "- %q\n", clip(f.Sentence, 200))
	}
	b.WriteString("Probe first: SendMessage the stopped agent, or launch the work -- a fresh 429 IS the test -- then restate with what came back. Do not turn the old limit into a ceiling (fewer agents, a different model). Say it in your NEXT turn; the text already written cannot be edited.")
	return b.String()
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
	StopHookActive bool   `json:"stop_hook_active"`
	AgentID        string `json:"agent_id"`
}

type hookAnswer struct {
	Decision string `json:"decision,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

func allow(cmd *cobra.Command, format string, a ...any) error {
	if format != "" {
		fmt.Fprintf(cli.Err(cmd), "quotaclaim: allowing: "+format+"\n", a...)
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
	Anchor string `json:"anchor"`
	// Refusals counts the refusals of the turn, one per refusal however many
	// sentences it quoted; Blocked holds the entries already refused.
	Refusals int      `json:"refusals"`
	Blocked  []string `json:"blocked"`
}

var sessionRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,100}$`)

func statePath(session string) (string, bool) {
	if !sessionRE.MatchString(session) {
		return "", false
	}
	dir, err := stateDir()
	if err != nil {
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
	if p.TranscriptPath == "" {
		return allow(cmd, "the hook payload names no transcript")
	}
	if p.AgentID != "" {
		return allow(cmd, "the payload is a subagent's")
	}
	t, err := lastTurnOfFile(p.TranscriptPath)
	if err != nil {
		return allow(cmd, "%v", err)
	}
	if t.evidence {
		return allow(cmd, "")
	}
	// ⛔ IF IT CANNOT REMEMBER, IT MUST NOT REFUSE: a refusal it cannot count is
	// one it cannot stop.
	path, ok := statePath(p.SessionID)
	if !ok {
		if len(t.claims(nil)) == 0 {
			return allow(cmd, "")
		}
		return allow(cmd, "cannot keep state for this session, so cannot bound a refusal")
	}
	var st turnState
	if b, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(b, &st)
	}
	anchor := t.anchor
	if anchor == "" {
		anchor = "partial"
	}
	if st.Anchor != anchor {
		st = turnState{Anchor: anchor}
	}
	skip := map[string]bool{}
	for _, u := range st.Blocked {
		skip[u] = true
	}
	fs := t.judge(skip)
	if len(fs) == 0 {
		return allow(cmd, "")
	}
	if st.Refusals >= maxBlocks {
		return allow(cmd, "already refused %d times this turn: standing down", st.Refusals)
	}
	st.Refusals++
	for _, f := range fs {
		id := f.uuid
		if id == "" {
			h := sha256.Sum256([]byte(f.Sentence))
			id = hex.EncodeToString(h[:8])
		}
		st.Blocked = append(st.Blocked, id)
	}
	b, _ := json.Marshal(st)
	if os.MkdirAll(filepath.Dir(path), 0o755) != nil || os.WriteFile(path, b, 0o600) != nil {
		return allow(cmd, "cannot record the refusal, so cannot bound it")
	}
	recordDeny(p.SessionID, p.TranscriptPath, fs)
	return answer(cmd, hookAnswer{Decision: "block", Reason: reason(fs)})
}

// ------------------------------------------------------------ the deny log

const maxLogBytes = 1 << 20

type denyRecord struct {
	Time       string   `json:"time"`
	Session    string   `json:"session"`
	Transcript string   `json:"transcript"`
	UUID       string   `json:"uuid"`
	Sentences  []string `json:"sentences"`
	Patterns   []string `json:"patterns"`
}

// denyLogPath is "" when there is no state directory.
func denyLogPath() string {
	dir, err := stateDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "denials.jsonl")
}

// recordDeny appends a record to the log; it never fails the caller.
func recordDeny(session, transcript string, fs []finding) {
	if path := denyLogPath(); path != "" {
		_ = appendLine(path, denyLine(session, transcript, fs))
	}
}

func denyLine(session, transcript string, fs []finding) []byte {
	rec := denyRecord{Time: now().Format(time.RFC3339), Session: session, Transcript: transcript}
	for _, f := range fs {
		if rec.UUID == "" {
			rec.UUID = f.uuid
		}
		rec.Sentences = append(rec.Sentences, clip(f.Sentence, 300))
		rec.Patterns = append(rec.Patterns, f.Pattern)
	}
	b, _ := json.Marshal(rec)
	return append(b, '\n')
}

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
			fmt.Fprintf(cli.Out(cmd), "%s session %s uuid %s\n", r.Time, r.Session, r.UUID)
			for _, s := range r.Sentences {
				fmt.Fprintf(cli.Out(cmd), "  %q\n", s)
			}
		}
		return nil
	}
	return c
}

// ------------------------------------------------------------ the sweep

func sweepCmd() *cobra.Command {
	var last int
	var show bool
	c := &cobra.Command{
		Use:           "sweep [dir]",
		Short:         "replay the gate over old transcripts and count refusals",
		SilenceUsage:  true,
		SilenceErrors: true,
		Args:          cobra.MaximumNArgs(1),
	}
	c.Flags().IntVar(&last, "last", 50, "how many of the newest transcripts to replay")
	c.Flags().BoolVar(&show, "show", false, "print every refused sentence")
	c.RunE = func(cmd *cobra.Command, args []string) error {
		dir := ""
		if len(args) == 1 {
			dir = args[0]
		} else {
			home, err := os.UserHomeDir()
			if err != nil {
				return cli.Unanswerable("%v", err)
			}
			dir = filepath.Join(home, ".claude", "projects")
		}
		files, err := newest(dir, last)
		if err != nil {
			return cli.Unanswerable("%v", err)
		}
		if len(files) == 0 {
			return cli.Unanswerable("no transcript under %s", dir)
		}
		var turnsN, withText, refused, excused, unreadable int
		out := cli.Out(cmd)
		for _, f := range files {
			fh, err := os.Open(f)
			if err != nil {
				unreadable++
				continue
			}
			ts, err := turnsOf(fh)
			fh.Close()
			if err != nil {
				unreadable++
				continue
			}
			for _, t := range ts {
				turnsN++
				if len(t.texts) > 0 {
					withText++
				}
				all := t.claims(nil)
				if len(all) == 0 {
					continue
				}
				if t.evidence {
					excused++
					continue
				}
				refused++
				if show {
					for _, x := range all {
						fmt.Fprintf(out, "%s\t%s\n", filepath.Base(f), clip(x.Sentence, 240))
					}
				}
			}
		}
		fmt.Fprintf(out, "transcripts %d, unreadable %d, turns %d, with text %d, refused %d, excused by a usage-limit error %d\n",
			len(files), unreadable, turnsN, withText, refused, excused)
		return nil
	}
	return c
}

// newest returns the n most recently modified top-level transcripts of every
// project directory under dir (subagent files live deeper and are skipped).
func newest(dir string, n int) ([]string, error) {
	matches, err := filepath.Glob(filepath.Join(dir, "*", "*.jsonl"))
	if err != nil {
		return nil, err
	}
	type fm struct {
		path string
		mod  time.Time
	}
	var all []fm
	for _, m := range matches {
		if st, err := os.Stat(m); err == nil {
			all = append(all, fm{m, st.ModTime()})
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].mod.After(all[j].mod) })
	var out []string
	for i := 0; i < len(all) && i < n; i++ {
		out = append(out, all[i].path)
	}
	return out, nil
}
