package main

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/go-fleettools/fleettools/internal/quotapat"
	"github.com/go-fleettools/fleettools/internal/transcript"
)

// What counts as evidence of a usage limit, and nothing else: an observation
// THIS turn produced, never a text that relays one.

// shellMeta is every character that lets a command do something else than the
// one program named: a sequence, a pipe, a redirection, a substitution, a
// subshell, a quote or an escape.
const shellMeta = ";&|<>`$()\n\r\\\"'{}*?"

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
	cmd := strings.TrimSpace(in.Command)
	if strings.ContainsAny(cmd, shellMeta) {
		return ""
	}
	prog, args := "", []string(nil)
	if f := strings.Fields(cmd); len(f) > 0 {
		prog, args = filepath.Base(f[0]), f[1:]
	}
	switch {
	case prog == "aiquota" && len(args) == 1 && args[0] == "status":
		return prog
	case prog == "quotapace":
		return prog
	}
	return ""
}

var (
	// aiquota status prints "measured <date> <time>" first and a "verdict:" line
	// last (cmd/aiquota of go-aiquota/tray).
	aiquotaMeasured = regexp.MustCompile(`(?m)\Ameasured \d{4}-\d{2}-\d{2} \d{2}:\d{2}`)
	aiquotaVerdict  = regexp.MustCompile(`(?m)^verdict: \S+`)
	// quotapace prints a "used N% elapsed N%" line per window, then a stamp and
	// a gate line (cmd/quotapace/report.go of go-aiquota/tray).
	quotapaceShape = regexp.MustCompile(`(?m)\bused\s+[\d.]+%\s+elapsed\s+[\d.]+%|^gate: |^stamp: `)
)

// probeAnswered reports whether the output of a probe has the success shape of
// its program: a version string, a usage text or an empty output measured
// nothing.
func probeAnswered(prog, out string) bool {
	out = strings.TrimSpace(out)
	switch prog {
	case "aiquota":
		return aiquotaMeasured.MatchString(out) && aiquotaVerdict.MatchString(out)
	case "quotapace":
		return quotapaceShape.MatchString(out)
	}
	return false
}

// failedLaunch is a tool whose own call can FAIL with a usage-limit error: a
// launch of work (a subagent, a message to one, a workflow). Only an is_error
// result counts, never a result that relays an agent's old text ("agent stopped
// at 09:00: 429"), which is the very case this gate exists for. TaskOutput and
// Monitor relay what ran earlier; Read, Grep, Bash and the rest report the
// content of files, not the account.
func failedLaunch(name string) bool {
	switch name {
	case "Agent", "Task", "SendMessage", "Workflow":
		return true
	}
	return false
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

const apiErrorMarker = "due to an API error:"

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
	return quotapat.Evidence(summary[i+len(apiErrorMarker):])
}
