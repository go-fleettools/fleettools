package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-fleettools/fleettools/internal/quotapat"
)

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
			toolResult(t, "r0", "tua0", "5h 12%"), assistant(t, "a1", claim)}, false},
		"a quotapace by path that answered": {[]string{u,
			toolUse(t, "a0", "Bash", "~/.local/bin/quotapace --json"),
			toolResult(t, "r0", "tua0", "{}"), assistant(t, "a1", claim)}, false},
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

func TestIsProbe(t *testing.T) {
	in := func(c string) json.RawMessage { b, _ := json.Marshal(map[string]string{"command": c}); return b }
	for _, c := range []struct {
		name string
		in   json.RawMessage
		tool string
		want bool
	}{
		{"aiquota", in("aiquota"), "Bash", true},
		{"leading space", in("  quotapace --json"), "Bash", true},
		{"not Bash", in("aiquota"), "Agent", false},
		{"second word", in("time aiquota"), "Bash", false},
		{"empty", in(""), "Bash", false},
		{"not JSON", json.RawMessage("aiquota"), "Bash", false},
	} {
		if got := isProbe(c.tool, c.in); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// failedLaunch must name the launching tools only: a mutant returning true for
// every tool would let a Read of a file count.
func TestFailedLaunchNamesOnlyLaunches(t *testing.T) {
	for _, n := range []string{"Agent", "SendMessage", "Workflow", "Monitor", "TaskOutput"} {
		if !failedLaunch(n) {
			t.Errorf("%s should be a launch", n)
		}
	}
	for _, n := range []string{"Read", "Bash", "Grep", "Glob", "WebFetch", "Edit", ""} {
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
