// Command mergedcheck refuses a reply that tells the user a pull request is
// merged when no tool call of that turn read the pull request's state from
// GitHub and found it MERGED.
//
// ⛔ A MERGE IS SAID FROM MEMORY MORE OFTEN THAN IT IS READ. On 2026-11-22 at
// 19:40 a session told the user a pull request was merged without having read
// it; the lesson was written and the recur ledger records the recurrence. A
// written lesson is not a gate, so this is the gate: a Stop hook, modelled on
// replystamp --hook and statecheck --hook, that reads the transcript and
// answers the hook protocol.
//
// # What it judges
//
// The text of the turn (every assistant text block after the user's last
// message). A sentence is a CLAIM when it carries "merged", "mergé(e)(s)" or
// "fusionné(e)(s)", unless it is a question, sits in code, a quotation or a
// block quote, is negated or hypothetical ("not merged yet", "pas encore
// fusionnée", "once merged", "sera fusionnée"), or uses the word as an
// adjective ("the merged result").
//
// The claim is bound to the pull request it NAMES: owner/repo#N, "PR 12",
// "pull request #12", ".../pull/12", or a bare #12 that is not an issue being
// closed. A claim naming no number is accepted only when the turn read exactly
// one pull request as MERGED.
//
// # What counts as a read
//
// A Bash call of the turn whose OUTPUT shows the state of THAT number:
// `gh pr view N --json state` (or `number,state`, `-q .state`, the text form),
// `gh pr list --json number,state`, `gh api repos/o/r/pulls/N`, and the output
// of ghmerge or ghrelease reporting the merge. `prwait` is NOT a read of the
// merge state. The latest read of a pull request wins: an OPEN read followed
// by a ghmerge that reports "merged" is a MERGED read.
//
// # Why it allows whenever it cannot read
//
// Same rule as the other hooks: a refusal is not a verdict. An unreadable
// transcript, a payload that names none, a subagent's payload, a session it
// cannot keep a count for: it says so on stderr and allows. A reply is refused
// once (by its last text's uuid), a Stop that follows a block stands down, and
// the exit status under --hook is always 0.
package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/go-fleettools/fleettools/internal/fleet"
	cli "github.com/go-fleettools/fleettools/internal/hcli"
	"github.com/go-fleettools/fleettools/internal/transcript"
	"github.com/go-hamadryad/hamadryad/cobra"
)

const longHelp = `Refuses a reply that says a pull request is merged without a read of it.

  mergedcheck --transcript <file>   judge the last turn of a transcript
  mergedcheck --hook                answer a Stop payload read on stdin

A reply that says "merged" / "fusionné(e)" about a pull request is allowed only
when, in the same turn (after the user's last message), a Bash call printed that
pull request's state and it was MERGED: gh pr view N --json state, gh pr list
--json number,state, gh api repos/o/r/pulls/N, ghget repos/o/r/pulls/N --field
merged (true), or ghmerge / ghrelease reporting
the merge. prwait is not a read of the merge state. The claim is bound to the
number named in the reply (N, owner/repo#N, PR N, .../pull/N); a claim naming
none needs exactly one pull request read as MERGED in the turn.

Scope: only a pull request named right next to a merge word is judged ("#N
merged", "PR #N merged", "#N est fusionnée", "merged #N", "the merged #N",
owner/repo#N or a PR URL in the same places). Allowed: a mention carrying an
explicit past date or a merge commit ("merged on 11-23 as 644d0aa", "mergé
(63d3d8e)"), and a mention that names no pull request. One merge a tool printed
without naming the pull request ("merged branch x deleted") excuses one claim.

Zero-evidence rule: a claim about #N is refused only when NO call of the turn
mentions that pull request (#N or pulls/N in a command or output, or N as an
argument of ghmerge, ghrelease, ghget, prwait, ghpr, gh pr). A pull request read
as OPEN is still refused, unless a merge command ran with N as an argument.

Not a claim: a question, code, a quotation, a block quote, a negation ("not
merged yet", "pas encore fusionnée"), a hypothesis ("once merged", "sera
fusionnée") or the adjective ("the merged result").

Wire it beside replystamp in the Stop hooks: ~/.local/bin/mergedcheck --hook

Like the other hooks it allows whatever it cannot read, refuses a given reply
once, stands down on stop_hook_active, and is always exit 0 under --hook.
Outside --hook: exit 0 allowed, 1 refused or the question could not be put
(never 2: a Stop hook reads 2 as BLOCK; a panic is recovered and exits 1; under
--hook it is recovered, logged on stderr and ALLOWED: "{}", exit 0). A
runtime fatal error (out of memory, a concurrent map write) and SIGQUIT cannot
be recovered and still exit 2.`

func main() {
	serve(os.Args[1:], os.Stdout, os.Stderr, func() {
		fleet.WarnIfStale(os.Stderr) // not in hook mode: it is a network call
		cli.RunStopHook(RootCmd())
	})
}

// serve answers a hook invocation itself, and hands anything else to plain. A
// command that fails under --hook still answers "{}": a status other than 0 is
// a block.
func serve(args []string, stdout, stderr io.Writer, plain func()) {
	if !hookMode(args) {
		plain()
		return
	}
	if code := cli.Drive(RootCmd(), args, stdout, stderr); code != 0 {
		fmt.Fprintf(stderr, "mergedcheck: allowing: the command itself failed (status %d)\n", code)
		fmt.Fprintln(stdout, "{}")
	}
}

// hookMode reads --hook from the raw argv, before cobra: a malformed flag must
// not become the exit status 2 a Stop hook reads as a block. An unparseable
// value still means "hook"; only an explicit false does not.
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

// stdin and stateDir are the seams the tests move.
var stdin io.Reader = os.Stdin

var stateDir = func() (string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "fleettools", "mergedcheck"), nil
}

// RootCmd builds the command.
func RootCmd() *cobra.Command {
	var tr string
	var hook, show bool
	var sweepDir string
	var last, sample int
	var seed int64
	c := cli.New("mergedcheck [--transcript <file> | --hook]",
		"refuse a reply that says a pull request is merged without a read of it", longHelp)
	c.Flags().StringVar(&tr, "transcript", "", "transcript .jsonl to judge the last turn of")
	c.Flags().BoolVar(&hook, "hook", false, "read a Stop hook payload on stdin and answer the hook protocol")
	c.Flags().StringVar(&sweepDir, "sweep", "", "judge EVERY turn of the newest transcripts in this directory (read-only) and count the refusals")
	c.Flags().IntVar(&last, "last", 50, "with --sweep: how many of the newest transcripts")
	c.Flags().BoolVar(&show, "show", false, "with --sweep: print each refused turn")
	c.Flags().IntVar(&sample, "sample", 0, "with --sweep: print this many refused turns drawn at random (seeded)")
	c.Flags().Int64Var(&seed, "seed", 1, "with --sample: the seed of the draw")
	c.RunE = func(cmd *cobra.Command, args []string) error {
		if hook {
			return runHook(cmd)
		}
		if sweepDir != "" {
			return sweep(cmd, sweepDir, last, show, sample, seed)
		}
		if tr == "" {
			return cli.Unanswerable("no transcript: pass --transcript <file>, or --hook to read a Stop payload on stdin")
		}
		t, err := lastTurnOfFile(tr)
		if err != nil {
			return cli.Unanswerable("%v", err)
		}
		why := t.judge()
		if why == "" {
			fmt.Fprintln(cli.Out(cmd), "CLEAN")
			return nil
		}
		fmt.Fprintln(cli.Out(cmd), why)
		return cli.Found("the reply says a pull request is merged with no read of it in the turn")
	}
	return c
}

// ------------------------------------------------------------ the transcript

// turn is the last turn of a session: what the assistant said and what its
// Bash calls printed.
type turn struct {
	text     string // every text block of the turn, one per line
	lastUUID string // the uuid of the last text-bearing entry
	calls    []call
}

// maxTail bounds how much of a transcript is read: the turn is at the end.
const maxTail = 32 << 20

func lastTurnOfFile(path string) (turn, error) {
	f, err := os.Open(path)
	if err != nil {
		return turn{}, err
	}
	defer f.Close()
	var r io.Reader = f
	// A file longer than maxTail is read from its last maxTail bytes; a shorter
	// one cannot be seeked that far back and is read whole.
	if pos, err := f.Seek(-maxTail, io.SeekEnd); err == nil && pos > 0 {
		// The first line of the window is cut in the middle: drop it.
		br := bufio.NewReader(f)
		_, _ = br.ReadBytes('\n')
		r = br
	}
	t, sawUser, err := turnOf(r)
	if err != nil {
		return turn{}, err
	}
	if !sawUser {
		return turn{}, fmt.Errorf("no turn the user took in the last %d MiB of the transcript", maxTail>>20)
	}
	if t.text == "" {
		return turn{}, fmt.Errorf("no reply text after the last turn the user took")
	}
	return t, nil
}

// turnOf reads the transcript and returns its last turn. ⛔ A turn starts at a
// genuine user entry (a tool_result is not one); a usage-limit message and a
// subagent's entries are not the session's replies.
func turnOf(r io.Reader) (t turn, sawUser bool, err error) {
	return turnsOf(r, nil)
}

// turnsOf is turnOf that also hands every COMPLETED earlier turn to done (the
// sweep judges all of them, the hook only the last).
func turnsOf(r io.Reader, done func(turn)) (t turn, sawUser bool, err error) {
	pending := map[string]int{} // tool_use id -> index in t.calls
	var texts []string
	err = transcript.Scan(r, func(e transcript.Entry, m transcript.Message) {
		switch {
		case e.Type == "user" && transcript.IsUserTurn(e, m):
			if sawUser && done != nil {
				done(t)
			}
			t, texts, sawUser = turn{}, nil, true
			pending = map[string]int{}
		case e.Type == "user":
			for _, b := range transcript.Blocks(m.Content) {
				if b.Type != "tool_result" {
					continue
				}
				if i, ok := pending[b.ToolUseID]; ok {
					t.calls[i].output = transcript.ResultText(b)
				}
			}
		case e.Type == "assistant" && !e.IsAPIErrorMessage:
			for _, b := range transcript.Blocks(m.Content) {
				switch {
				case b.Type == "text" && strings.TrimSpace(b.Text) != "":
					texts = append(texts, b.Text)
					t.lastUUID = e.UUID
				case b.Type == "tool_use" && b.Name == "Bash":
					var in struct {
						Command string `json:"command"`
					}
					_ = json.Unmarshal(b.Input, &in)
					pending[b.ID] = len(t.calls)
					t.calls = append(t.calls, call{command: in.Command})
				}
			}
		}
		t.text = strings.Join(texts, "\n")
	})
	return t, sawUser, err
}

// ------------------------------------------------------------ the verdict

// judge returns why the turn's text must be refused, or "" when it may stand.
func (t turn) judge() string {
	claims := claimsIn(t.text)
	// The latest read of each pull request wins.
	var reads []read
	for _, c := range t.calls {
		reads = append(reads, readsOf(c)...)
	}
	latest := func(want ref) (read, bool) {
		for i := len(reads) - 1; i >= 0; i-- {
			if reads[i].ref.matches(want) {
				return reads[i], true
			}
		}
		return read{}, false
	}

	var claimed []ref
	seen := map[ref]bool{}
	for _, c := range claims {
		for _, r := range c.refs {
			if !seen[r] {
				seen[r] = true
				claimed = append(claimed, r)
			}
		}
	}
	// Every claim names a pull request next to the merge word (claimsIn drops
	// the others), so `claimed` is never empty.
	quote := ""
	for _, c := range claims {
		quote = clip(c.sentence, 140)
		break
	}
	anon := 0
	for _, c := range t.calls {
		if anonymousMerge(c) {
			anon++
		}
	}
	var problems []string
	for _, want := range claimed {
		r, ok := latest(want)
		switch {
		case !ok:
			if weakMerged(t.calls, want) || mentioned(t.calls, want.number) {
				continue // zero-evidence rule: any call naming the PR allows the claim
			}
			if anon > 0 {
				anon-- // a merge the output did not name excuses one claim
				continue
			}
			problems = append(problems, fmt.Sprintf("%s: no call of this turn read its state.\n%s", label(want), howToRead(want)))
		case r.state != "MERGED" && mergeCommandNames(t.calls, want.number):
			// read OPEN, then a merge command for the same number ran
		case r.state != "MERGED":
			problems = append(problems, fmt.Sprintf("%s: this turn read it (%s) and GitHub said %s, not MERGED.", label(want), r.via, r.state))
		}
	}
	if len(problems) == 0 {
		return ""
	}
	return fmt.Sprintf("The reply says a pull request is merged (%q), but no call of this turn mentions it as merged (the gate refuses only a claim with zero evidence: any call naming the pull request, by #N, pulls/N or as an argument of a PR tool, allows it; an OPEN read refuses unless a merge command named it):\n- %s\nA merge is read, not remembered: a ghmerge/ghrelease that printed \"merged\", or a ghget repos/<owner/repo>/pulls/<N> --field merged that printed true, in THIS turn. prwait is not a read of the merge state.",
		quote, strings.Join(problems, "\n- "))
}

// mentioned reports whether any call names pull request n: "#n" or
// "pulls/n" in its command or output, or n as an argument of a PR tool.
func mentioned(calls []call, n int) bool {
	s := strconv.Itoa(n)
	text := regexp.MustCompile(`#` + s + `\b|\bpulls?/` + s + `\b`)
	arg := regexp.MustCompile(`\b(?:ghmerge|ghrelease|ghget|prwait|ghpr|gh pr \w+)\b[^\n|;&]*\b` + s + `\b`)
	for _, c := range calls {
		if text.MatchString(c.command) || text.MatchString(c.output) || arg.MatchString(c.command) {
			return true
		}
	}
	return false
}

// mergeCommandNames: a merge command (ghmerge, ghrelease, gh pr merge) ran
// with n as an argument.
func mergeCommandNames(calls []call, n int) bool {
	re := regexp.MustCompile(`\b(?:ghmerge|ghrelease|gh pr merge)\b[^\n|;&]*\b` + strconv.Itoa(n) + `\b`)
	for _, c := range calls {
		if re.MatchString(c.command) {
			return true
		}
	}
	return false
}

// weakMerged: a pull request no call read by name, but whose number a call
// named in its command and whose output ended on MERGED.
func weakMerged(calls []call, want ref) bool {
	for _, c := range calls {
		for _, r := range weakReadsOf(c) {
			if want.repo != "" && !strings.Contains(strings.ToLower(c.command), want.repo) {
				continue // a claim naming its repository needs the call to name it too
			}
			if r.ref.matches(want) {
				return true
			}
		}
	}
	return false
}

func label(r ref) string {
	if r.repo != "" {
		return fmt.Sprintf("%s#%d", r.repo, r.number)
	}
	return fmt.Sprintf("#%d", r.number)
}

func howToRead(r ref) string {
	n, repo := "<N>", "<owner/repo>"
	if r.number > 0 {
		n = strconv.Itoa(r.number)
	}
	if r.repo != "" {
		repo = r.repo
	}
	return fmt.Sprintf("Read it: ghget repos/%s/pulls/%s --field merged   (true = merged; then restate the claim, or correct it)", repo, n)
}

func clip(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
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
		fmt.Fprintf(cli.Err(cmd), "mergedcheck: allowing: "+format+"\n", a...)
	}
	return answer(cmd, hookAnswer{})
}

func answer(cmd *cobra.Command, a hookAnswer) error {
	b, _ := json.Marshal(a)
	fmt.Fprintln(cli.Out(cmd), string(b))
	return nil
}

func runHook(cmd *cobra.Command) error {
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
	why := t.judge()
	if why == "" {
		return allow(cmd, "")
	}
	// ⛔ IF IT CANNOT REMEMBER, IT MUST NOT REFUSE: a refusal it cannot count is
	// one it cannot stop.
	path, ok := statePath(p.SessionID)
	if !ok {
		return allow(cmd, "cannot keep state for this session, so cannot bound a refusal")
	}
	if p.StopHookActive {
		return allow(cmd, "this Stop follows a block, and the reply is already written: standing down")
	}
	id := t.lastUUID
	if id == "" {
		h := sha256.Sum256([]byte(t.text))
		id = hex.EncodeToString(h[:8])
	}
	if b, _ := os.ReadFile(path); strings.TrimSpace(string(b)) == id {
		return allow(cmd, "already refused this reply: standing down for it")
	}
	if os.MkdirAll(filepath.Dir(path), 0o755) != nil || os.WriteFile(path, []byte(id+"\n"), 0o644) != nil {
		return allow(cmd, "cannot record the refusal, so cannot bound it")
	}
	return answer(cmd, hookAnswer{Decision: "block", Reason: why})
}

func statePath(session string) (string, bool) {
	if session == "" || strings.ContainsAny(session, `/\.`) {
		return "", false
	}
	dir, err := stateDir()
	if err != nil {
		return "", false
	}
	return filepath.Join(dir, session+".last"), true
}
