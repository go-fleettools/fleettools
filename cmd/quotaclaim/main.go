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
// an is_error result of a launch (Agent, Task, SendMessage) worded as an API
// error that carries one (a hook denial or a user rejection is not one), a
// harness-written task notification whose status is failed and whose ERROR (not
// its result text) is one, or a Bash that is exactly `aiquota status` or
// `quotapace ...` (no sequence, pipe or redirection) whose fresh result has the
// program's shape, WHATEVER its verdict (live state was consulted; a real
// EXHAUSTED exits 1 and is recorded is_error, with a leading "Exit code 1"
// line). The gate does not judge whether a claim is true and parses no negation:
// a cap mention without evidence is refused, and a false refusal costs one
// probe. A deliberate forgery by the model is out of scope. Harness
// notifications and compaction summaries do not split the turn; an image-only
// user message does. Relayed or quoted text (a note
// read, an agent's old report, a pasted notification) is never evidence. A
// GitHub rate limit is another subject and is not evidence, nor a claim.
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

	"github.com/go-fleettools/fleettools/internal/fleet"
	cli "github.com/go-fleettools/fleettools/internal/hcli"
	"github.com/go-fleettools/fleettools/internal/quotapat"
	"github.com/go-fleettools/fleettools/internal/transcript"
	"github.com/go-hamadryad/hamadryad/cobra"
)

const longHelp = `Refuses a reply that cites a Claude usage limit or quota (5-hour, weekly, rate
limit, "Sonnet unavailable", "resets at", a 429) when the turn holds no fresh
evidence: a probe of any verdict (aiquota status, quotapace pace), a launch
that failed with the API wording, or a failed task notification. It does not
judge whether the claim is true and parses no negation.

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
limit. Text inside quotation marks, « », inline code spans and fenced blocks is
NOT read, so a claim written there passes. Negations, hedges, conditions and
questions are not parsed either: a false refusal costs one aiquota status. It allows whenever it cannot read or cannot count, refuses at most
--max-blocks times a turn, and is always status 0 under --hook.
With no flag at all, a Stop payload on stdin is judged as --hook would; anything
else prints a usage note on stderr only (stdout stays empty; the transcript was
NOT read) and exits 0, because a status other than 0 blocks a hook. That read
gives up after a few seconds, so a stdin that is never closed does not hang it;
from a script, close it: quotaclaim </dev/null.
Exit status otherwise: 0 clean, 1 a finding OR a question that could not be put
(never 2: a Stop hook that exits 2 BLOCKS the reply). A panic is recovered and
allows; a runtime fatal error (out of memory, a concurrent map write) and
SIGQUIT cannot be recovered and still exit 2.`

func main() {
	fleet.WarnIfStale(os.Stderr)
	serve(os.Args[1:], os.Stdout, os.Stderr, func() { cli.RunStopHook(RootCmd()) })
}

// serve answers a hook invocation itself: a command that fails under --hook
// still answers "{}", because a status other than 0 is a block.
func serve(args []string, stdout, stderr io.Writer, plain func()) {
	if !hookMode(args) && len(args) > 0 {
		plain()
		return
	}
	// A panic exits with status 2, which BLOCKS the session: under --hook it
	// is an allow too.
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(stderr, "quotaclaim: allowing: panic: %v\n", r)
			fmt.Fprintln(stdout, "{}")
		}
	}()
	if code := drive(RootCmd(), args, stdout, stderr); code != 0 {
		fmt.Fprintf(stderr, "quotaclaim: allowing: the command itself failed (status %d)\n", code)
		fmt.Fprintln(stdout, "{}")
	}
}

// drive is the seam a test makes panic.
var drive = cli.Drive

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
			return flagless(cmd, maxBlocks)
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
	opened bool
	texts  []text
	// evidence: a usage-limit error came back, which excuses every claim of the
	// turn. A probe excuses only the claims written AFTER it (probed, probeAt:
	// the index in texts of the first text it excuses), because a reply written
	// before it was written from nothing.
	evidence bool
	probed   bool
	probeAt  int
}

// excuses reports whether the evidence of the turn covers the text at index i.
func (t turn) excuses(i int) bool { return t.evidence || t.probed && i >= t.probeAt }

// unexcused keeps the findings the evidence of the turn does not cover.
func (t turn) unexcused(all []finding) []finding {
	var out []finding
	for _, f := range all {
		if !t.excuses(f.pos) {
			out = append(out, f)
		}
	}
	return out
}

// turnsOf scans a transcript and returns its turns in order.
func turnsOf(r io.Reader) ([]turn, error) {
	var turns []turn
	cur := &turn{}
	flush := func() { turns = append(turns, *cur) }
	names := map[string]string{}
	probes := map[string]string{}
	// probePos is where a probe's tool_use stands among the texts of the turn.
	probePos := map[string]int{}
	err := transcript.Scan(r, func(e transcript.Entry, m transcript.Message) {
		switch {
		case e.Type == "user" && userTurn(e, m) && (harnessNotification(e) || e.IsCompactSummary):
			// A task notification and the resume after a compaction are written by
			// the harness INSIDE the user's turn: they do not open one, and the 429
			// an earlier entry of the turn brought stays evidence.
			if harnessNotification(e) && notificationLimit(allText(m)) {
				cur.evidence = true
			}
		case e.Type == "user" && userTurn(e, m):
			flush()
			cur = &turn{anchor: e.UUID, opened: true}
		case e.Type == "attachment":
			if notificationLimit(attachmentPrompt(e)) {
				cur.evidence = true
			}
		case e.Type == "user":
			for _, b := range transcript.Blocks(m.Content) {
				switch b.Type {
				case "tool_result":
					s := transcript.ResultText(b)
					switch {
					case probes[b.ToolUseID] != "" && probeAnswered(probes[b.ToolUseID], probeBody(s, b.IsError), entryTime(e)):
						// the probe ran and answered in its own shape, whatever its
						// verdict: live state was consulted and the reply is then
						// written from it. A real EXHAUSTED aiquota exits 1, which
						// Claude Code records as an is_error result.
						if p := probePos[b.ToolUseID]; !cur.probed || p < cur.probeAt {
							cur.probed, cur.probeAt = true, p
						}
					case b.IsError && failedLaunch(names[b.ToolUseID]) && launchLimit(s):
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
			var parts, ids []string
			for _, b := range transcript.Blocks(m.Content) {
				switch b.Type {
				case "tool_use":
					if b.ID != "" {
						names[b.ID] = b.Name
					}
					// A fresh MEASUREMENT of the quota (aiquota, quotapace) is
					// the probe too, once its result comes back without an error.
					if b.ID != "" {
						if prog := probeProgram(b.Name, b.Input); prog != "" {
							probes[b.ID] = prog
							ids = append(ids, b.ID)
						}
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
			// the text of the entry that holds the tool_use came BEFORE its result
			for _, id := range ids {
				probePos[id] = len(cur.texts)
			}
		}
	})
	if err != nil {
		return []turn{{}}, err
	}
	flush()
	return turns, nil
}

// userTurn is transcript.IsUserTurn, plus a message made of an image only: the
// user spoke, and the evidence of the turn before is not this turn's.
func userTurn(e transcript.Entry, m transcript.Message) bool {
	if transcript.IsUserTurn(e, m) {
		return true
	}
	if e.IsMeta || m.Role != "user" {
		return false
	}
	image := false
	for _, b := range transcript.Blocks(m.Content) {
		switch b.Type {
		case "tool_result":
			return false
		case "image":
			image = true
		}
	}
	return image
}

// exitLine is the line Claude Code puts before the output of a command that
// exited with a status other than 0.
var exitLine = regexp.MustCompile(`\A\s*Exit code \d+\n`)

// probeBody is the output of a probe: the result of a failed command carries a
// leading "Exit code N" line that is not the program's.
func probeBody(s string, isError bool) string {
	if isError {
		return exitLine.ReplaceAllString(s, "")
	}
	return s
}

// entryTime is when an entry was recorded, or the zero time.
func entryTime(e transcript.Entry) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, e.Timestamp) // the zero time on error
	return t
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
	pos  int // the index of its text among the texts of the turn
	quotapat.Claim
}

// findingID names what a refusal has been given for: the entry's uuid, or, for
// an entry that has none, a hash of the sentence.
func findingID(uuid, sentence string) string {
	if uuid != "" {
		return uuid
	}
	h := sha256.Sum256([]byte(sentence))
	return hex.EncodeToString(h[:8])
}

// claims returns every claim of the turn, evidence or not, skipping the entries
// in skip (already refused).
func (t turn) claims(skip map[string]bool) []finding {
	var out []finding
	// Only the last maxTurnBytes of the turn are judged (the newest texts, the
	// oldest cut), so that a 64 MiB turn cannot outlast the hook's timeout.
	budget := maxTurnBytes
	first := len(t.texts)
	for first > 0 && budget > 0 {
		first--
		budget -= quotapat.Judged(len(t.texts[first].s))
	}
	for i, x := range t.texts[first:] {
		for _, c := range quotapat.Claims(x.s) {
			if skip[findingID(x.uuid, c.Sentence)] {
				continue
			}
			out = append(out, finding{x.uuid, first + i, c})
		}
	}
	return out
}

// maxTurnBytes is how much of a turn's text is judged: 4 x quotapat.MaxText,
// counted as the head plus the tail a text yields (quotapat.Judged), which
// measured well under the hook's 60 s timeout (see round9_test.go).
var maxTurnBytes = 4 * quotapat.MaxText

// judge is the verdict: nothing when a usage-limit error came back in the turn.
func (t turn) judge(skip map[string]bool) []finding {
	if t.evidence {
		return nil
	}
	return t.unexcused(t.claims(skip))
}

// fstat is the seam a test uses to make a stat fail.
var fstat = (*os.File).Stat

func lastTurnOfFile(path string) (turn, error) {
	// A FIFO or a device would block os.Open for ever, and a hook that does not
	// answer blocks the session: only a regular file is read.
	// (A missing file is not an error here: os.Open reports it below.)
	if st0, err := os.Stat(path); err == nil && !st0.Mode().IsRegular() {
		return turn{}, fmt.Errorf("%s is not a regular file", path)
	}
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
	b.WriteString("Probe first: run `aiquota status` (any verdict clears this), or SendMessage the stopped agent, or launch the work -- a fresh 429 IS the test -- then restate with what came back. Do not turn the old limit into a ceiling (fewer agents, a different model). Say it in your NEXT turn; the text already written cannot be edited.")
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

const usageNote = "no --transcript and no Stop payload on stdin; pass --transcript <file>, or --hook (the settings line should say `quotaclaim --hook`)"

// flagless answers an invocation with neither --transcript nor --hook. It is
// most likely a Stop hook whose settings line lacks --hook, so: a Stop payload
// on stdin is judged as --hook would; anything else is a usage note and an
// ALLOW, because a status other than 0 blocks a Stop hook and re-opens the turn.
func flagless(cmd *cobra.Command, maxBlocks int) error {
	if f, ok := cmd.InOrStdin().(*os.File); ok {
		if isTerminal(f) {
			return note(cmd, "%s", usageNote)
		}
	}
	raw, err := readWithin(cmd.InOrStdin(), flaglessWait)
	if err != nil || !looksLikeStopPayload(raw) {
		return note(cmd, "%s", usageNote)
	}
	return runHookPayload(cmd, raw, maxBlocks)
}

// note is the stderr line of an invocation that read no payload: stdout stays
// empty, because `{}` there answers a hook protocol nobody spoke.
func note(cmd *cobra.Command, format string, a ...any) error {
	fmt.Fprintf(cli.Err(cmd), "quotaclaim: allowing: "+format+"\n", a...)
	return nil
}

// flaglessWait bounds the flag-less read of stdin: Claude Code closes a hook's
// stdin, so only a stdin nobody closes ever waits this long.
var flaglessWait = 3 * time.Second

var errReadTimeout = errors.New("stdin not closed in time")

// readWithin reads at most 1 MiB from r, and gives up after d. The reader
// goroutine is left to the process exit.
func readWithin(r io.Reader, d time.Duration) ([]byte, error) {
	type result struct {
		raw []byte
		err error
	}
	ch := make(chan result, 1)
	go func() {
		raw, err := io.ReadAll(io.LimitReader(r, 1<<20))
		ch <- result{raw, err}
	}()
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case res := <-ch:
		return res.raw, res.err
	case <-t.C:
		return nil, errReadTimeout
	}
}

// isTerminal is the seam a test sets: a character device is not read, because
// a person typing at a prompt is not a hook.
var isTerminal = func(f *os.File) bool {
	st, err := f.Stat()
	return err != nil || st.Mode()&os.ModeCharDevice != 0
}

// looksLikeStopPayload is true for a JSON object naming a transcript_path or a
// hook_event_name.
func looksLikeStopPayload(raw []byte) bool {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return false
	}
	_, a := m["transcript_path"]
	_, b := m["hook_event_name"]
	return a || b
}

func runHook(cmd *cobra.Command, maxBlocks int) error {
	// On every call, not only on a refusal: a refusal is rare, a session file is
	// written on each one, and the listing of one small directory is cheap.
	if dir, err := stateDir(); err == nil {
		pruneSessions(filepath.Join(dir, "sessions"), sessionMaxAge)
	}
	raw, err := io.ReadAll(io.LimitReader(cmd.InOrStdin(), 1<<20))
	if err != nil {
		return allow(cmd, "cannot read the hook payload: %v", err)
	}
	return runHookPayload(cmd, raw, maxBlocks)
}

func runHookPayload(cmd *cobra.Command, raw []byte, maxBlocks int) error {
	var err error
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
		if len(t.judge(nil)) == 0 {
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
		st.Blocked = append(st.Blocked, findingID(f.uuid, f.Sentence))
	}
	b, _ := json.Marshal(st)
	if os.MkdirAll(filepath.Dir(path), 0o755) != nil || os.WriteFile(path, b, 0o600) != nil {
		return allow(cmd, "cannot record the refusal, so cannot bound it")
	}
	recordDeny(p.SessionID, p.TranscriptPath, fs)
	return answer(cmd, hookAnswer{Decision: "block", Reason: reason(fs)})
}

// sessionMaxAge is how long the state file of a session is kept: a turn's state
// matters for minutes, and one file per session would otherwise pile up.
const sessionMaxAge = 30 * 24 * time.Hour

// pruneSessions removes the *.json state files of dir not modified for maxAge.
// It never fails the caller.
func pruneSessions(dir string, maxAge time.Duration) {
	es, _ := os.ReadDir(dir) // a directory that cannot be read has nothing to prune
	for _, e := range es {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		if info, err := e.Info(); err == nil && now().Sub(info.ModTime()) > maxAge {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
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
				open := t.unexcused(all)
				if len(open) == 0 {
					excused++
					continue
				}
				refused++
				if show {
					for _, x := range open {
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
