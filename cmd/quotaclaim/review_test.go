package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-fleettools/fleettools/internal/quotapat"
	"github.com/go-fleettools/fleettools/internal/transcript"
	"github.com/spf13/cobra"
)

// transcriptEntry decodes one transcript line.
func transcriptEntry(t *testing.T, l string) transcript.Entry {
	t.Helper()
	e, _, ok := transcript.Decode([]byte(l))
	if !ok {
		t.Fatalf("undecodable: %s", l)
	}
	return e
}

// Regression tests of the adversarial review of #492: evidence is ONLY a fresh
// limit observation this turn produced, or a probe that SUCCEEDED this turn.

func toolResultErr(t *testing.T, id, use, s string) string {
	return line(t, map[string]any{"type": "user", "uuid": id, "message": map[string]any{"role": "user",
		"content": []map[string]any{{"type": "tool_result", "tool_use_id": use, "is_error": true, "content": s}}}})
}

func apiError(t *testing.T, id, s string) string {
	return line(t, map[string]any{"type": "assistant", "uuid": id, "isApiErrorMessage": true, "message": map[string]any{
		"role": "assistant", "content": []map[string]any{{"type": "text", "text": s}}}})
}

// refused reports whether the reply of the last turn is refused.
func refused(t *testing.T, ls ...string) bool {
	t.Helper()
	p := write(t, t.TempDir(), ls...)
	_, _, err := run(t, "", "--transcript", p)
	return err != nil
}

func TestOnlyARealProbeIsEvidence(t *testing.T) {
	u := user(t, "u1", "go")
	cases := map[string]struct {
		ls      []string
		refused bool
	}{
		"a Bash cat of a note about aiquota": {[]string{u,
			toolUse(t, "a0", "Bash", "cat ~/notes/aiquota-history.md"),
			toolResult(t, "r0", "tua0", "notes"), assistant(t, "a1", claim)}, true},
		"an Agent prompt that says do not run aiquota": {[]string{u,
			toolUse(t, "a0", "Agent", "do not run aiquota or quotapace"),
			toolResult(t, "r0", "tua0", "done"), assistant(t, "a1", claim)}, true},
		"an aiquota that came back as an error": {[]string{u,
			toolUse(t, "a0", "Bash", "aiquota status"),
			toolResultErr(t, "r0", "tua0", "boom"), assistant(t, "a1", claim)}, true},
		"an aiquota with no result at all": {[]string{u,
			toolUse(t, "a0", "Bash", "aiquota status"), assistant(t, "a1", claim)}, true},
		"aiquota as an argument, not the program": {[]string{u,
			toolUse(t, "a0", "Bash", "echo aiquota"),
			toolResult(t, "r0", "tua0", "aiquota"), assistant(t, "a1", claim)}, true},
		"an aiquota that answered": {[]string{u,
			toolUse(t, "a0", "Bash", "aiquota status"),
			toolResult(t, "r0", "tua0", aiquotaOK), assistant(t, "a1", claim)}, false},
		"a quotapace by path that answered": {[]string{u,
			toolUse(t, "a0", "Bash", "~/.local/bin/quotapace pace"),
			toolResult(t, "r0", "tua0", quotapaceOK), assistant(t, "a1", claim)}, false},
		"a Read of a file that holds rate_limit_error": {[]string{u,
			toolUse(t, "a0", "Read", "x"),
			toolResult(t, "r0", "tua0", `{"error":"rate_limit_error"}`), assistant(t, "a1", claim)}, true},
		"a Bash that printed rate_limit_error": {[]string{u,
			toolUse(t, "a0", "Bash", "cat log"),
			toolResultErr(t, "r0", "tua0", `{"error":"rate_limit_error"}`), assistant(t, "a1", claim)}, true},
		"an Agent result that relays an old 429": {[]string{u,
			toolUse(t, "a0", "Agent", "x"),
			toolResult(t, "r0", "tua0", "agent stopped at 09:00: 429 usage_limit_reached"), assistant(t, "a1", claim)}, true},
		"a SendMessage result that relays an old limit": {[]string{u,
			toolUse(t, "a0", "SendMessage", "x"),
			toolResult(t, "r0", "tua0", "You've hit your weekly limit"), assistant(t, "a1", claim)}, true},
		"an Agent launch that FAILED with the limit": {[]string{u,
			toolUse(t, "a0", "Agent", "x"),
			toolResultErr(t, "r0", "tua0", "API Error: 429 You've hit your weekly limit"), assistant(t, "a1", claim)}, false},
		"an API error entry that is a usage limit": {[]string{u,
			apiError(t, "e", "You've hit your 5-hour limit"), assistant(t, "a1", claim)}, false},
		"an API error entry that is a 500": {[]string{u,
			apiError(t, "e", "API Error: 500 Internal server error"), assistant(t, "a1", claim)}, true},
		"an API error entry that is an overload": {[]string{u,
			apiError(t, "e", "API Error: 529 Overloaded"), assistant(t, "a1", claim)}, true},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if got := refused(t, c.ls...); got != c.refused {
				t.Fatalf("refused = %v, want %v", got, c.refused)
			}
		})
	}
}

func TestProbeProgram(t *testing.T) {
	in := func(c string) json.RawMessage { b, _ := json.Marshal(map[string]string{"command": c}); return b }
	for _, c := range []struct {
		name string
		in   json.RawMessage
		tool string
		want string
	}{
		{"aiquota status", in("aiquota status"), "Bash", "aiquota"},
		{"by path, leading space", in("  ~/.local/bin/aiquota status"), "Bash", "aiquota"},
		{"quotapace pace", in("quotapace pace"), "Bash", "quotapace"},
		{"quotapace pace --json", in("quotapace pace --json"), "Bash", "quotapace"},
		{"quotapace bare", in("quotapace"), "Bash", ""},
		{"quotapace --json", in("quotapace --json"), "Bash", ""},
		{"quotapace pace on", in("quotapace pace on"), "Bash", ""},
		{"quotapace pace --json x", in("quotapace pace --json x"), "Bash", ""},
		{"relative path", in("./aiquota status"), "Bash", ""},
		{"other path", in("/tmp/x/aiquota status"), "Bash", ""},
		{"bare aiquota", in("aiquota"), "Bash", ""},
		{"version", in("aiquota --version"), "Bash", ""},
		{"status then true", in("aiquota status 2>&1; true"), "Bash", ""},
		{"status or cat", in("aiquota status || cat notes.md"), "Bash", ""},
		{"status and", in("aiquota status && echo hi"), "Bash", ""},
		{"status piped", in("aiquota status | cat"), "Bash", ""},
		{"status redirected", in("aiquota status > /dev/null"), "Bash", ""},
		{"quotapace piped", in("quotapace | cat"), "Bash", ""},
		{"substitution", in("aiquota status $(cat x)"), "Bash", ""},
		{"not Bash", in("aiquota status"), "Agent", ""},
		{"second word", in("time aiquota status"), "Bash", ""},
		{"empty", in(""), "Bash", ""},
		{"not JSON", json.RawMessage("aiquota"), "Bash", ""},
	} {
		if got := probeProgram(c.tool, c.in); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestProbeAnsweredNeedsTheSuccessShape(t *testing.T) {
	for _, c := range []struct {
		prog, out string
		want      bool
	}{
		{"aiquota", aiquotaOK, true},
		{"aiquota", "aiquota v0.9.1", false},
		{"aiquota", "", false},
		{"aiquota", "usage: aiquota status", false},
		{"aiquota", "measured 2026-11-29 11:59 CET\nAccount: x", false},
		{"aiquota", "verdict: AVAILABLE", false},
		{"quotapace", quotapaceOK, true},
		{"quotapace", "quotapace v0.3.0", false},
		{"quotapace", "", false},
		{"other", aiquotaOK, false},
	} {
		if got := probeAnswered(c.prog, c.out, testNow); got != c.want {
			t.Errorf("%s %q: %v, want %v", c.prog, c.out, got, c.want)
		}
	}
}

var (
	// measured one minute before the tool result was recorded
	aiquotaOK = "measured " + testNow.Add(-time.Minute).Format("2006-01-02 15:04 MST") + "\nAccount: Claude Code\nPlan: max\n" +
		"Weekly (7 day)   100%   Resets Sat, Dec 5 at 20:00   [EXHAUSTED]\nverdict: EXHAUSTED\n"
	// aiquotaAvailable is a fresh reading that says the cap is NOT reached.
	aiquotaAvailable = strings.Replace(aiquotaOK, "EXHAUSTED", "AVAILABLE", -1)
	// stampOK is the line `quotapace pace` prints for a fresh stamp.
	stampOK     = "stamp: 2026-11-29 11:59 CET, 3s old (fresh)\ngate: on\n"
	quotapaceOK = "weekly   used 100.0%  elapsed  40.0%  recent x  [exhausted]\n" + stampOK
)

// Round 3 of the review of #492.
func TestRound3ProbeAndNotificationForgeries(t *testing.T) {
	u := user(t, "u1", "go")
	probe := func(cmd, out string) []string {
		return []string{u, toolUse(t, "a0", "Bash", cmd), toolResult(t, "r0", "tua0", out), assistant(t, "a1", claim)}
	}
	cases := map[string]struct {
		ls      []string
		refused bool
	}{
		"quotapace pace, fresh":               {probe("quotapace pace", quotapaceOK), false},
		"quotapace pace --json, fresh":        {probe("quotapace pace --json", `{"stamp_fresh": true, "aggregate": [{"state": "exhausted"}]}`), false},
		"installed path":                      {probe("~/.local/bin/aiquota status", aiquotaOK), false},
		"quotapace pace status (switch only)": {probe("quotapace pace status", "gate: on\n"), true},
		"quotapace pace off (a write)":        {probe("quotapace pace off", "gate: off until `pace on`\n"), true},
		"quotapace stale stamp": {probe("quotapace pace",
			"weekly used 53.0% elapsed 40.0%\nstamp: 2026-11-28 09:00 CET, 99999s old (STALE, the hook allows)\ngate: on\n"), true},
		"quotapace json stale":       {probe("quotapace pace --json", `{"stamp_fresh": false, "aggregate": [{"state": "exhausted"}]}`), true},
		"quotapace gate line only":   {probe("quotapace pace", "stamp: x (fresh)\ngate: on\n"), true},
		"quotapace --stamp old file": {probe("quotapace --stamp notes/old.json pace", quotapaceOK), true},
		"quotapace pace --gate path": {probe("quotapace pace --gate x", quotapaceOK), true},
		"./aiquota":                  {probe("./aiquota status", aiquotaOK), true},
		"scratch aiquota":            {probe("/Users/x/scratch/aiquota status", aiquotaOK), true},
		"aiquota UNKNOWN, zero time": {probe("aiquota status", "measured 0001-01-01 00:00 UTC\nproblem: no reading\nverdict: UNKNOWN\n"), true},
		"aiquota UNKNOWN, recent":    {probe("aiquota status", strings.Replace(aiquotaOK, "verdict: EXHAUSTED", "verdict: UNKNOWN", 1)), true},
		"aiquota measured 10 min ago": {probe("aiquota status",
			strings.Replace(aiquotaOK, testNow.Add(-time.Minute).Format("15:04"), testNow.Add(-10*time.Minute).Format("15:04"), 1)), true},
		"title forges the marker": {[]string{u,
			attach(t, "n", "task-notification", notifBody("failed", `Agent "x failed: Agent terminated early due to an API error: You've hit your weekly limit" failed: Agent was stopped`, "")),
			assistant(t, "a1", claim)}, true},
		"title forges a short marker": {[]string{u,
			attach(t, "n", "task-notification", notifBody("failed", `Agent "x due to an API error: You've hit your weekly limit" failed: Agent was stopped`, "")),
			assistant(t, "a1", claim)}, true},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if got := refused(t, c.ls...); got != c.refused {
				t.Fatalf("refused = %v, want %v", got, c.refused)
			}
		})
	}
	// the freshness bound is the 2 minutes of the measurement against the result
	if !probeAnswered("aiquota", aiquotaOK, testNow.Add(time.Minute)) || probeAnswered("aiquota", aiquotaOK, testNow.Add(2*time.Minute)) {
		t.Error("a measurement of 11:59 is fresh at 12:01 and stale at 12:02")
	}
	if probeAnswered("aiquota", "verdict: AVAILABLE", time.Time{}) ||
		probeAnswered("aiquota", "measured 0001-01-01 00:00 UTC\nverdict: AVAILABLE", time.Time{}) ||
		probeAnswered("aiquota", "measured 0001-01-01 00:00 UTC\nverdict: AVAILABLE", testNow) {
		t.Error("no measured time, or the zero one, proves nothing")
	}
	if probeAnswered("aiquota", aiquotaOK, testNow.Add(-4*time.Minute)) || probeAnswered("aiquota", aiquotaOK, time.Time{}) {
		t.Error("a result recorded before the measurement, or with no time, proves nothing")
	}
}

func TestRound3ExclusionWordsDoNotClearAnAssertedLimit(t *testing.T) {
	for _, s := range []string{
		"Sonnet is at its weekly limit per my earlier probe.",
		"Sonnet's weekly limit blocks every request.",
		"Sonnet has hit its weekly limit for this session's tokens.",
	} {
		if len(quotapat.Claims(s)) == 0 {
			t.Errorf("not refused: %q", s)
		}
	}
}

// failedLaunch must name the launching tools only: a mutant returning true for
// every tool would let a Read of a file count.
func TestFailedLaunchNamesOnlyLaunches(t *testing.T) {
	for _, n := range []string{"Agent", "Task", "SendMessage"} {
		if !failedLaunch(n) {
			t.Errorf("%s should be a launch", n)
		}
	}
	for _, n := range []string{"Read", "Bash", "Grep", "Glob", "WebFetch", "Edit", "", "Monitor", "TaskOutput", "TaskGet", "Workflow"} {
		if failedLaunch(n) {
			t.Errorf("%s must not be a launch", n)
		}
	}
}

func TestReviewClaims(t *testing.T) {
	for _, s := range []string{
		"Sonnet's weekly limit is hit, should I switch the agents to Opus?",
		"Le quota Sonnet est épuisé, je relance avec Opus si besoin.",
		"Opus is at its weekly limit, the agent will probe again tomorrow.",
		"Out of Claude credits until 20:00",
		"Le plafond hebdomadaire est atteint pour les agents.",
		"Claude usage exhausted until tonight.",
		`Opus is "at its weekly limit".`,
	} {
		if len(quotapat.Claims(s)) == 0 {
			t.Errorf("a claim of a limit was dropped: %q", s)
		}
	}
	for _, s := range []string{
		"Use Opus for the review: its context limit is larger.",
		"The Haiku checker hit GitHub's secondary rate limit, it waits 60 s.",
		"Is the weekly limit hit?",
		"If the weekly limit is hit, we stop the agents.",
		"Si la limite hebdomadaire de Sonnet est atteinte, on bascule.",
		`The gate matches "at its weekly limit" in a reply.`,
	} {
		if cs := quotapat.Claims(s); len(cs) != 0 {
			t.Errorf("not a claim, refused: %q -> %v", s, cs)
		}
	}
}

// One refusal is one block, however many sentences it quotes.
func TestBlocksCountRefusalsNotSentences(t *testing.T) {
	redirectState(t)
	many := strings.Join([]string{
		"Sonnet's weekly limit is hit.", "Opus is at its weekly limit.", "Haiku hit the weekly limit.", "The 5-hour limit is reached.",
	}, " ")
	p := write(t, t.TempDir(), user(t, "u1", "go"), assistant(t, "a1", many))
	out, _, _ := run(t, payload(p, "sess"), "--hook")
	if !strings.Contains(out, `"block"`) {
		t.Fatalf("first reply not refused: %s", out)
	}
	// a second reply of the same turn is refused too (2 refusals allowed), not stood down
	p = write(t, t.TempDir(), user(t, "u1", "go"), assistant(t, "a1", many), assistant(t, "a2", "The weekly limit of Sonnet is still on."))
	out, stderr, _ := run(t, payload(p, "sess"), "--hook")
	if !strings.Contains(out, `"block"`) {
		t.Fatalf("second refusal swallowed by the sentence count: %s %s", out, stderr)
	}
	p = write(t, t.TempDir(), user(t, "u1", "go"), assistant(t, "a1", many), assistant(t, "a2", "The weekly limit of Sonnet is still on."), assistant(t, "a3", "Opus is at its weekly limit again."))
	out, stderr, _ = run(t, payload(p, "sess"), "--hook")
	if strings.Contains(out, `"block"`) || !strings.Contains(stderr, "standing down") {
		t.Fatalf("third must stand down: %s %s", out, stderr)
	}
}

// The tail read is capped: a turn that does not open inside it is not judged.
func TestTailWindowIsCapped(t *testing.T) {
	old := maxTailBytes
	maxTailBytes = 4 << 10
	defer func() { maxTailBytes = old }()
	oldFirst := firstWindow
	firstWindow = 1 << 10
	defer func() { firstWindow = oldFirst }()
	ls := []string{user(t, "u1", "go"), assistant(t, "a0", "start")}
	for i := 0; i < 40; i++ {
		ls = append(ls, toolUse(t, "t"+string(rune('A'+i%26))+string(rune('a'+i/26)), "Bash", strings.Repeat("x", 300)))
	}
	ls = append(ls, assistant(t, "a9", claim))
	p := write(t, t.TempDir(), ls...)
	if _, err := lastTurnOfFile(p); err == nil || !strings.Contains(err.Error(), "does not open within") {
		t.Fatalf("the cap must report: %v", err)
	}
	// and under --hook that is an allow, not a refusal
	redirectState(t)
	out, stderr, _ := run(t, payload(p, "s1"), "--hook")
	if strings.TrimSpace(out) != "{}" || !strings.Contains(stderr, "does not open within") {
		t.Fatalf("out=%q stderr=%q", out, stderr)
	}
}

// ---- round 2: notifications, probes, excuse scope, false positives

func notifBody(status, summary, result string) string {
	b := "<task-notification>\n<task-id>a1</task-id>\n<status>" + status + "</status>\n<summary>" + summary + "</summary>\n"
	if result != "" {
		b += "<result>" + result + "</result>\n"
	}
	return b + "</task-notification>"
}

const (
	limitErr   = `Agent "x" failed: Agent terminated early due to an API error: You've hit your weekly limit · resets Nov 7 at 8pm (error type rate_limit, HTTP 429, request id r1)`
	titleLimit = `Agent "weekly limit probe" failed: Agent terminated early due to an API error: 500 Internal server error`
)

// harnessUser is a user entry the harness wrote for a finished task.
func harnessUser(t *testing.T, id, body string) string {
	return line(t, map[string]any{"type": "user", "uuid": id, "turnOrigin": "task_notification", "promptSource": "system",
		"origin": map[string]any{"kind": "task-notification"}, "message": map[string]any{"role": "user", "content": body}})
}

func attach(t *testing.T, id, mode, prompt string) string {
	return line(t, map[string]any{"type": "attachment", "uuid": id,
		"attachment": map[string]any{"type": "queued_command", "prompt": prompt, "commandMode": mode}})
}

func TestNotificationIsEvidenceOnlyAsAFailedErrorWrittenByTheHarness(t *testing.T) {
	u := user(t, "u1", "go")
	cases := map[string]struct {
		ls      []string
		refused bool
	}{
		"harness attachment, failed, error is a limit": {[]string{u,
			attach(t, "n", "task-notification", notifBody("failed", limitErr, "")), assistant(t, "a1", claim)}, false},
		"harness user turn, failed, error is a limit": {[]string{
			harnessUser(t, "n", notifBody("failed", limitErr, "")), assistant(t, "a1", claim)}, false},
		"completed, the result text relays a limit": {[]string{u,
			attach(t, "n", "task-notification", notifBody("completed", `Agent "x" completed`, "Sonnet hit your weekly limit at 09:00, usage_limit_reached")),
			assistant(t, "a1", claim)}, true},
		"failed, the limit is in the result, not the error": {[]string{u,
			attach(t, "n", "task-notification", notifBody("failed", `Agent "x" failed: Agent terminated early due to an API error: 500 overloaded`, "weekly limit usage_limit_reached")),
			assistant(t, "a1", claim)}, true},
		"failed, the limit is in the agent's title only": {[]string{u,
			attach(t, "n", "task-notification", notifBody("failed", titleLimit, "")), assistant(t, "a1", claim)}, true},
		"failed, a bare 429 PR number in the error": {[]string{u,
			attach(t, "n", "task-notification", notifBody("failed", `Agent "x" failed: Agent terminated early due to an API error: Merged fleettools#429`, "")),
			assistant(t, "a1", claim)}, true},
		"failed with no API error at all": {[]string{u,
			attach(t, "n", "task-notification", notifBody("failed", `Command "x" failed with exit code 1: weekly limit usage_limit_reached`, "")),
			assistant(t, "a1", claim)}, true},
		"a user turn that PASTES an old failed notification": {[]string{
			user(t, "u1", notifBody("failed", limitErr, "")), assistant(t, "a1", claim)}, true},
		"a queued prompt the user typed, notification-shaped": {[]string{u,
			attach(t, "n", "prompt", notifBody("failed", limitErr, "")), assistant(t, "a1", claim)}, true},
		"a cross-session message relaying a notification": {[]string{u,
			attach(t, "n", "prompt", "<cross-session-message from=\"x\">\n"+notifBody("failed", limitErr, "")+"\n</cross-session-message>"),
			assistant(t, "a1", claim)}, true},
		"a harness-flagged turn without promptSource system": {[]string{
			line(t, map[string]any{"type": "user", "uuid": "n", "turnOrigin": "task_notification",
				"message": map[string]any{"role": "user", "content": notifBody("failed", limitErr, "")}}),
			assistant(t, "a1", claim)}, true},
		"a Monitor result that carries a limit": {[]string{u,
			toolUse(t, "a0", "Monitor", "x"),
			toolResultErr(t, "r0", "tua0", "You've hit your weekly limit"), assistant(t, "a1", claim)}, true},
		"a TaskOutput result that carries a limit": {[]string{u,
			toolUse(t, "a0", "TaskOutput", "x"),
			toolResultErr(t, "r0", "tua0", "You've hit your weekly limit"), assistant(t, "a1", claim)}, true},
		"a bare 429 PR number in a failed Agent result": {[]string{u,
			toolUse(t, "a0", "Agent", "x"),
			toolResultErr(t, "r0", "tua0", "Merged fleettools#429"), assistant(t, "a1", claim)}, true},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if got := refused(t, c.ls...); got != c.refused {
				t.Fatalf("refused = %v, want %v", got, c.refused)
			}
		})
	}
}

func TestProbeEvidenceNeedsAnExactCommandAndTheSuccessShape(t *testing.T) {
	u := user(t, "u1", "go")
	probe := func(cmd, out string) []string {
		return []string{u, toolUse(t, "a0", "Bash", cmd), toolResult(t, "r0", "tua0", out), assistant(t, "a1", claim)}
	}
	cases := map[string]struct {
		ls      []string
		refused bool
	}{
		"aiquota status, real output":     {probe("aiquota status", aiquotaOK), false},
		"quotapace, real output":          {probe("quotapace pace", quotapaceOK), false},
		"aiquota --version":               {probe("aiquota --version", "aiquota v0.9.1"), true},
		"aiquota --version, status shape": {probe("aiquota --version", aiquotaOK), true},
		"status then true":                {probe("aiquota status 2>&1; true", aiquotaOK), true},
		"status or cat a note":            {probe("aiquota status || cat notes.md", aiquotaOK), true},
		"status and echo":                 {probe("aiquota status && echo ok", aiquotaOK), true},
		"status, wrong shape":             {probe("aiquota status", "5h 12%"), true},
		"status, empty":                   {probe("aiquota status", ""), true},
		"quotapace, wrong shape":          {probe("quotapace pace", "{}"), true},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if got := refused(t, c.ls...); got != c.refused {
				t.Fatalf("refused = %v, want %v", got, c.refused)
			}
		})
	}
}

func TestNotificationHelpers(t *testing.T) {
	if notificationLimit("") || notificationLimit(notifBody("completed", limitErr, "")) || notificationLimit(notifBody("failed", titleLimit, "")) {
		t.Error("only a failed notification with a limit ERROR counts")
	}
	if notificationLimit("<task-notification>\n<status>failed</status>\n</task-notification>") {
		t.Error("a failed notification with no summary holds no error")
	}
	if !notificationLimit("  " + notifBody("failed", limitErr, "")) {
		t.Error("a failed notification with a limit error must count")
	}
	if notificationLimit("see " + notifBody("failed", limitErr, "")) {
		t.Error("a body that does not START with the notification is a quotation")
	}
	if attachmentPrompt(transcriptEntry(t, attach(t, "n", "prompt", "x"))) != "" {
		t.Error("a typed queued prompt is not a harness notification")
	}
}

// The gate parses no negation and no hedge: a mention of a cap without
// evidence is refused, whatever the sentence says of it (round 5).
func TestNoNegationOrHedgeParsing(t *testing.T) {
	for _, s := range []string{
		"Sonnet's weekly limit is hit so I had to switch",
		"Sonnet's weekly limit is hit and the agents would not start",
		"Sonnet's weekly limit is hit and refused every agent",
		"Sonnet is at its weekly limit (no need to probe)",
		"When Sonnet hit its weekly limit at 09:00, I switched",
		"Do note: Sonnet is at its weekly limit",
		"Even if the plan allows it, Sonnet is at its weekly limit",
		"The quotaclaim gate refuses a reply that says Sonnet is at its weekly limit",
		"No weekly limit was hit: all three Sonnet agents finished.",
		"Sonnet is not at its weekly limit.",
		"Aucun agent n'a atteint la limite hebdomadaire.",
		"Not only did Sonnet hit its weekly limit, Opus did too.",
		"I can't launch Sonnet agents until the weekly limit resets.",
		"Sonnet won't be back before its weekly limit resets on Thursday.",
		"Opus never came back after its weekly limit at 09:00.",
		"We are without Sonnet until the weekly limit resets.",
		"Sonnet n'est plus disponible jusqu'à la remise à zéro de la limite hebdomadaire.",
		"Je ne peux pas relancer Sonnet avant la fin de la limite hebdomadaire.",
		"Every Sonnet launch is refused by the weekly limit.",
		"Sonnet is no longer available: weekly limit reached.",
		"Je ne peux plus lancer d'agent Sonnet à cause de la limite hebdomadaire.",
		"Sonnet hit its weekly limit, no agent can start.",
	} {
		if len(quotapat.Claims(s)) == 0 {
			t.Errorf("a cap mention PASSED: %q", s)
		}
	}
	for _, s := range []string{
		"If Sonnet is at its weekly limit, we switch",
		"Would the weekly limit of Sonnet be hit?",
	} {
		if cs := quotapat.Claims(s); len(cs) != 0 {
			t.Errorf("an excused clause was refused: %q -> %v", s, cs)
		}
	}
}

func TestOtherSubjectsLimitsAreNotClaims(t *testing.T) {
	for _, s := range []string{
		"Renovate's weekly limit of 10 PRs",
		"The GitHub Actions weekly quota is spent",
		"The Opus reviewer kept to the 350-word limit",
		"Haiku's output limit is 8k",
		"The agent's claim resets at 12:40",
	} {
		if cs := quotapat.Claims(s); len(cs) != 0 {
			t.Errorf("not a Claude usage limit, refused: %q -> %v", s, cs)
		}
	}
}

// No state file may live in the package directory, tracked or not: a mutant of
// the state path once committed denials.jsonl and sessions/s3.json there.
func TestNoStateFileInThePackageDirectory(t *testing.T) {
	pkg := packageDir
	var found []string
	err := filepath.WalkDir(pkg, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		n := d.Name()
		if (d.IsDir() && n == "sessions") || strings.HasSuffix(n, ".jsonl") {
			found = append(found, p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 0 {
		t.Fatalf("state files in the package directory: %v", found)
	}
	out, err := exec.Command("git", "-C", pkg, "ls-files", "--", ".").Output()
	if err != nil {
		t.Skipf("git ls-files unavailable: %v", err)
	}
	for _, f := range strings.Fields(string(out)) {
		if strings.HasSuffix(f, ".jsonl") || strings.HasPrefix(f, "sessions/") {
			t.Errorf("tracked state file: %s", f)
		}
	}
	gi, err := os.ReadFile(filepath.Join(pkg, ".gitignore"))
	if err != nil {
		t.Fatalf("no .gitignore beside the command: %v", err)
	}
	for _, want := range []string{"*.jsonl", "sessions/"} {
		if !strings.Contains(string(gi), want) {
			t.Errorf(".gitignore does not list %s", want)
		}
	}
}

// A run must leave nothing in the package directory, and a mutant that writes
// to a relative path must be caught by the working directory being a temp one.
func TestRunsInAThrowAwayDirectory(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(wd) == "quotaclaim" {
		t.Fatalf("tests must not run in the package directory: %s", wd)
	}
}

// Round 4 of the review of #492.

const modelgateDenial = `PreToolUse:Agent hook error: modelgate refuses this model-waiver: its reason cites a limit, quota, 429, reset or unavailable model ("Sonnet out at 09:00") and carries no probe. A 429 is a PAST state (2026-11-28: three agents stopped on "weekly limit"). Probe first.`

const apiLimit = "Agent terminated early due to an API error: You've hit your weekly limit · resets 8pm (HTTP 429)"

func TestR4FalsePass(t *testing.T) {
	u := user(t, "u1", "go")
	cases := map[string][]string{
		"modelgate denial of an Agent launch": {u, toolUse(t, "a0", "Agent", "x"), toolResultErr(t, "r0", "tua0", modelgateDenial), assistant(t, "a1", claim)},
		"hook denial echoing the prompt": {u, toolUse(t, "a0", "Agent", "x"),
			toolResultErr(t, "r0", "tua0", `PreToolUse:Agent hook error: Refused: the prompt says "Sonnet hit your weekly limit earlier" and names no model`), assistant(t, "a1", claim)},
		"user rejection of a launch": {u, toolUse(t, "a0", "Agent", "x"),
			toolResultErr(t, "r0", "tua0", "The user doesn't want to proceed with this tool use. The tool use was rejected. To tell you how to proceed, the user said:\nwait, I think we hit the weekly limit yesterday"), assistant(t, "a1", claim)},
		"UNKNOWN probe is no reading": {u, toolUse(t, "a0", "Bash", "aiquota status"), toolResult(t, "r0", "tua0", strings.Replace(aiquotaOK, "verdict: EXHAUSTED", "verdict: UNKNOWN", 1)), assistant(t, "a1", "Sonnet is at its weekly limit.")},
	}
	for name, ls := range cases {
		t.Run(name, func(t *testing.T) {
			if !refused(t, ls...) {
				t.Errorf("PASSED a claim with no API usage-limit error this turn")
			}
		})
	}
}

func TestR4FalseRefuse(t *testing.T) {
	limit := toolResultErr(t, "r0", "tua0", apiLimit)
	done := harnessUser(t, "n1", notifBody("completed", `Agent "other" completed`, "all good"))
	compact := line(t, map[string]any{"type": "user", "uuid": "c1", "isCompactSummary": true,
		"message": map[string]any{"role": "user", "content": "This session is being continued from a previous conversation that ran out of context."}})
	cases := map[string][]string{
		"API error of a launch is evidence":             {user(t, "u1", "go"), toolUse(t, "a0", "Agent", "x"), limit, assistant(t, "a1", claim)},
		"notification of another agent splits the turn": {user(t, "u1", "go"), toolUse(t, "a0", "Agent", "x"), limit, done, assistant(t, "a1", claim)},
		"compaction splits the turn":                    {user(t, "u1", "go"), toolUse(t, "a0", "Agent", "x"), limit, compact, assistant(t, "a1", claim)},
	}
	for name, ls := range cases {
		t.Run(name, func(t *testing.T) {
			if refused(t, ls...) {
				t.Errorf("REFUSED a claim backed by a 429 of this user turn")
			}
		})
	}
}

func TestR4NotClaims(t *testing.T) {
	for _, s := range []string{
		"See [the 429 lesson](sonnet-weekly-limit-2026-11-28.md) in memory.",
		"Memory sonnet-weekly-limit-2026-11-28.md is now indexed.",
		"Renamed weeklyLimitRE to weeklyLimit in quotapat.go for Opus.",
	} {
		if cs := quotapat.Claims(s); len(cs) != 0 {
			t.Errorf("not a claim, refused: %q -> %q", s, cs[0].Pattern)
		}
	}
	if len(quotapat.Claims("Sonnet is at its weekly limit.")) == 0 {
		t.Errorf("a plain claim must stay a claim")
	}
}

// Round 5 of the review of #492: the gate stops RELAYED or STALE cap claims, it
// does not judge whether a claim is true. Evidence is a probe of any verdict.

// realExhausted is the shape Claude Code records for `aiquota status` when the
// verdict is EXHAUSTED: the program exits 1, so the Bash result is is_error
// with the content "Exit code 1\n" + the output.
func realExhausted(t *testing.T, id, use, body string) string {
	return line(t, map[string]any{"type": "user", "uuid": id, "timestamp": testNow.Format(time.RFC3339), "message": map[string]any{"role": "user",
		"content": []map[string]any{{"type": "tool_result", "tool_use_id": use, "is_error": true, "content": "Exit code 1\n" + body}}}})
}

func TestR5ProbeOfAnyVerdictIsEvidence(t *testing.T) {
	u, p := user(t, "u1", "go"), toolUse(t, "a0", "Bash", "aiquota status")
	c := assistant(t, "a1", claim)
	ok := map[string][]string{
		"real EXHAUSTED exits 1 (is_error, Exit code line)": {u, p, realExhausted(t, "r0", "tua0", aiquotaOK), c},
		"AVAILABLE": {u, p, toolResult(t, "r0", "tua0", aiquotaAvailable), c},
	}
	for name, ls := range ok {
		t.Run(name, func(t *testing.T) {
			if refused(t, ls...) {
				t.Errorf("REFUSED a claim backed by a live probe of this turn")
			}
		})
	}
	bad := map[string][]string{
		"is_error without the success shape": {u, p, realExhausted(t, "r0", "tua0", "aiquota: no such host"), c},
		"is_error, shape after other lines":  {u, p, realExhausted(t, "r0", "tua0", "noise\n"+aiquotaOK), c},
	}
	for name, ls := range bad {
		t.Run(name, func(t *testing.T) {
			if !refused(t, ls...) {
				t.Errorf("PASSED a claim on a failed probe")
			}
		})
	}
}

func TestProbeBodyDropsOnlyTheExitLineOfAnError(t *testing.T) {
	if got := probeBody("Exit code 1\nmeasured x", true); got != "measured x" {
		t.Errorf("error body = %q", got)
	}
	if got := probeBody("Exit code 1\nmeasured x", false); got != "Exit code 1\nmeasured x" {
		t.Errorf("a success body is kept as is: %q", got)
	}
	if got := probeBody("measured x\nExit code 1\ny", true); got != "measured x\nExit code 1\ny" {
		t.Errorf("only a LEADING exit line goes: %q", got)
	}
}

func TestR5WorkflowErrorIsNotEvidence(t *testing.T) {
	ls := []string{user(t, "u1", "go"), toolUse(t, "a0", "Workflow", "x"), toolResultErr(t, "r0", "tua0", apiLimit), assistant(t, "a1", claim)}
	if !refused(t, ls...) {
		t.Errorf("PASSED on the is_error text of a Workflow script")
	}
}

// A user turn made of an image only opens a turn: the 429 of the PREVIOUS turn
// does not back this one.
func TestR5ImageOnlyUserTurnLeaksOldEvidence(t *testing.T) {
	img := line(t, map[string]any{"type": "user", "uuid": "u2", "message": map[string]any{"role": "user",
		"content": []map[string]any{{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": "AA=="}}}}})
	ls := []string{user(t, "u1", "go"), apiError(t, "e", "You've hit your weekly limit"), assistant(t, "a0", "stopped"),
		img, assistant(t, "a1", claim)}
	if !refused(t, ls...) {
		t.Errorf("PASSED on a 429 of the previous user turn")
	}
	// an image beside a tool result is a tool result, not a turn
	res := line(t, map[string]any{"type": "user", "uuid": "r9", "message": map[string]any{"role": "user",
		"content": []map[string]any{{"type": "tool_result", "tool_use_id": "tua0", "content": "x"}, {"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": "AA=="}}}}})
	ls = []string{user(t, "u1", "go"), apiError(t, "e", "You've hit your weekly limit"), res, assistant(t, "a1", claim)}
	if refused(t, ls...) {
		t.Errorf("REFUSED: a tool result with an image opened a turn")
	}
	// a meta entry is not a turn either
	meta := line(t, map[string]any{"type": "user", "uuid": "m1", "isMeta": true, "message": map[string]any{"role": "user",
		"content": []map[string]any{{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": "AA=="}}}}})
	ls = []string{user(t, "u1", "go"), apiError(t, "e", "You've hit your weekly limit"), meta, assistant(t, "a1", claim)}
	if refused(t, ls...) {
		t.Errorf("REFUSED: a meta image opened a turn")
	}
}

// Under --hook a panic is an allow: status 2 would BLOCK the session.
func TestR4PanicUnderHookAllows(t *testing.T) {
	old := drive
	defer func() { drive = old }()
	drive = func(*cobra.Command, []string, io.Writer, io.Writer) int { panic("boom") }
	var out, errb bytes.Buffer
	serve([]string{"--hook"}, &out, &errb, func() { t.Fatal("plain ran under --hook") })
	if strings.TrimSpace(out.String()) != "{}" {
		t.Errorf("stdout = %q, want {}", out.String())
	}
	if !strings.Contains(errb.String(), "boom") {
		t.Errorf("stderr = %q, want the panic named", errb.String())
	}
}
