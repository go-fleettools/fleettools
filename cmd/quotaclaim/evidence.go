package main

import (
	"encoding/json"
	"regexp"
	"strings"
	"time"

	"github.com/go-fleettools/fleettools/internal/quotapat"
	"github.com/go-fleettools/fleettools/internal/transcript"
)

// What counts as evidence of a usage limit, and nothing else: an observation
// THIS turn produced, never a text that relays one.

// probeProgram returns "aiquota" or "quotapace" when a tool_use is EXACTLY a
// live measurement of the quota: a Bash whose whole command is `aiquota status`
// or `quotapace <words>`, with no sequence, pipe or redirection around it. A
// mention (a `cat` of a note, an Agent prompt saying "do not run aiquota"),
// `aiquota --version`, `aiquota status 2>&1; true` and
// `aiquota status || cat notes.md` are not one.
func probeProgram(name string, input json.RawMessage) string {
	if name != "Bash" {
		return ""
	}
	var in struct {
		Command string `json:"command"`
	}
	if json.Unmarshal(input, &in) != nil {
		return ""
	}
	// Whole words, exactly: a sequence, a pipe, a redirection or a substitution
	// is an extra word or a glued one, and neither equals `status`, `pace` or
	// `--json`.
	prog, args := "", []string(nil)
	if f := stdinClosed(strings.Fields(in.Command)); len(f) > 0 {
		prog, args = f[0], f[1:]
	}
	// The program is the bare name or the installed one, never a path that could
	// be a scratch copy (./aiquota, /tmp/x/aiquota).
	prog = strings.TrimPrefix(prog, "~/.local/bin/")
	switch {
	case prog == "aiquota" && len(args) == 1 && args[0] == "status":
		return prog
	case prog == "quotapace" && len(args) >= 1 && args[0] == "pace" &&
		(len(args) == 1 || len(args) == 2 && args[1] == "--json"):
		// `pace` is the report; `pace off` WRITES the switch and `pace status`
		// prints the switch only, and a path flag reads any file.
		return prog
	}
	return ""
}

// stdinClosed drops a trailing `</dev/null` (or `< /dev/null`) from the words of
// a command. Closing stdin is how this fleet spells every command, so a probe
// written `aiquota status </dev/null` was no probe and the gate refused a reply
// written from its fresh reading. It reads no file and hides no output, unlike
// `> /dev/null`, which stays a redirection that disqualifies the command.
func stdinClosed(f []string) []string {
	n := len(f)
	switch {
	case n >= 1 && f[n-1] == "</dev/null":
		return f[:n-1]
	case n >= 2 && f[n-2] == "<" && f[n-1] == "/dev/null":
		return f[:n-2]
	}
	return f
}

var (
	// aiquota status prints "measured <date> <time>" first and a "verdict:" line
	// last (cmd/aiquota of go-aiquota/tray).
	aiquotaMeasured = regexp.MustCompile(`(?m)\Ameasured (\d{4}-\d{2}-\d{2} \d{2}:\d{2}) \S+`)
	aiquotaVerdict  = regexp.MustCompile(`(?m)^verdict: (\S+)`)
	// quotapace pace prints a "used N% elapsed N%" line per window, then a stamp
	// line ending "(fresh)" or "(STALE, the hook allows)" (cmd/quotapace/report.go
	// of go-aiquota/tray). Only a fresh stamp is a measurement of now.
	// Whatever the state of the windows: the report is a live consultation.
	quotapaceUsed  = regexp.MustCompile(`(?m)\bused\s+[\d.]+%\s+elapsed\s+[\d.]+%`)
	quotapaceFresh = regexp.MustCompile(`(?m)^stamp: .*\(fresh\)\s*$`)
	// `pace --json`: the same two facts as fields.
	quotapaceJSONUsed  = regexp.MustCompile(`"state"\s*:\s*"\w+"`)
	quotapaceJSONFresh = regexp.MustCompile(`"stamp_fresh"\s*:\s*true`)
)

// maxMeasureAge is how old an aiquota measurement may be, against the moment its
// result was recorded, and still count as made by this probe.
const maxMeasureAge = 2 * time.Minute

// probeAnswered reports whether the output of a probe, recorded at `at`, has the
// success shape of its program and is a fresh reading: a version string, a usage
// text, an empty output, an UNKNOWN verdict, a zero time or a stale stamp
// measured nothing.
func probeAnswered(prog, out string, at time.Time) bool {
	out = strings.TrimSpace(out)
	switch prog {
	case "aiquota":
		// the padding makes [1] exist when nothing matched: "" is then no
		// verdict and no time, and a time that does not parse is the zero
		// time, years away from `at` (the zero `at` too).
		m := append(aiquotaMeasured.FindStringSubmatch(out), "", "")
		v := append(aiquotaVerdict.FindStringSubmatch(out), "", "")
		t, _ := time.ParseInLocation("2006-01-02 15:04", m[1], time.Local)
		// Any reading counts, EXHAUSTED or AVAILABLE: live state was consulted.
		// UNKNOWN is no reading and a zero time is no measurement.
		if !strings.EqualFold(v[1], "EXHAUSTED") && !strings.EqualFold(v[1], "AVAILABLE") || t.Year() < 2000 || at.Year() < 2000 {
			return false
		}
		d := at.Sub(t)
		return d <= maxMeasureAge && d >= -maxMeasureAge
	case "quotapace":
		return quotapaceUsed.MatchString(out) && quotapaceFresh.MatchString(out) ||
			quotapaceJSONUsed.MatchString(out) && quotapaceJSONFresh.MatchString(out)
	}
	return false
}

// failedLaunch is a tool whose own call can FAIL with a usage-limit error: a
// launch of work (a subagent, a message to one; not a Workflow, whose is_error can
// carry text its own script threw). Only an is_error
// result counts, never a result that relays an agent's old text ("agent stopped
// at 09:00: 429"), which is the very case this gate exists for. TaskOutput and
// Monitor relay what ran earlier; Read, Grep, Bash and the rest report the
// content of files, not the account.
func failedLaunch(name string) bool {
	switch name {
	case "Agent", "Task", "SendMessage":
		return true
	}
	return false
}

var (
	// apiWording is how the harness or the API words a failed call: a hook's
	// refusal and a user's rejection are is_error results too, and they echo the
	// model's own words ("weekly limit") or the user's.
	apiWording = regexp.MustCompile(`(?i)due to an API error|API error:|rate_limit_error|usage_limit_reached`)
	// notAnAPIResult is how a PreToolUse hook denial or a user rejection begins.
	notAnAPIResult = regexp.MustCompile(`(?i)^\s*(?:PreToolUse:|The user doesn't want to proceed|The tool use was rejected|\S+ hook error)`)
)

// launchLimit reports whether the is_error result of a launch is a usage-limit
// ERROR the API or the harness wrote, and not a hook's refusal or a rejection.
func launchLimit(s string) bool {
	return !notAnAPIResult.MatchString(s) && apiWording.MatchString(s) && quotapat.Evidence(s)
}

// harnessNotification reports whether a user entry was written by the harness
// as a task notification (turnOrigin and promptSource say so), and not typed or
// pasted by the user.
func harnessNotification(e transcript.Entry) bool {
	return e.TurnOrigin == "task_notification" && e.PromptSource == "system"
}

// attachmentPrompt returns the text of an attachment entry the harness queued as
// a task notification (commandMode task-notification), or "".
func attachmentPrompt(e transcript.Entry) string {
	var a struct {
		Type        string `json:"type"`
		Prompt      string `json:"prompt"`
		CommandMode string `json:"commandMode"`
	}
	if e.Type != "attachment" || json.Unmarshal(e.Attachment, &a) != nil {
		return ""
	}
	if a.Type != "queued_command" || a.CommandMode != "task-notification" {
		return ""
	}
	return a.Prompt
}

var (
	notifStatus  = regexp.MustCompile(`<status>\s*([^<]*?)\s*</status>`)
	notifSummary = regexp.MustCompile(`(?s)<summary>(.*?)</summary>`)
)

// apiErrorMarker is the harness's own wording of a failed agent. The title of the
// agent is written by the model and sits BEFORE it.
const apiErrorMarker = "failed: Agent terminated early due to an API error:"

// notificationLimit reports whether a task notification is a FAILURE whose ERROR
// carries a usage-limit error. The body of a notification is the agent's own
// report (a relay: <result>, the agent's title in the summary), so only the
// error the harness wrote after "terminated early due to an API error:" in the
// summary of a notification whose status is failed is read.
func notificationLimit(body string) bool {
	body = strings.TrimSpace(body)
	if !strings.HasPrefix(body, "<task-notification>") {
		return false
	}
	st := notifStatus.FindStringSubmatch(body)
	if st == nil || st[1] != "failed" {
		return false
	}
	summary := ""
	if sm := notifSummary.FindStringSubmatch(body); len(sm) > 1 {
		summary = sm[1]
	}
	i := strings.LastIndex(summary, apiErrorMarker)
	if i < 0 {
		return false
	}
	tail := summary[i+len(apiErrorMarker):]
	// A marker forged inside the title is followed by the title's closing quote
	// and the harness's own "failed:" suffix.
	if strings.Contains(tail, `" failed: `) {
		return false
	}
	return quotapat.Evidence(tail)
}
