package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func line(t *testing.T, v map[string]any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func user(t *testing.T, id, s string) string {
	return line(t, map[string]any{"type": "user", "uuid": id, "message": map[string]any{"role": "user", "content": s}})
}

func assistant(t *testing.T, id, s string) string {
	return line(t, map[string]any{"type": "assistant", "uuid": id, "message": map[string]any{"role": "assistant",
		"content": []map[string]any{{"type": "text", "text": s}}}})
}

func toolUse(t *testing.T, id, name, input string) string {
	return line(t, map[string]any{"type": "assistant", "uuid": id, "message": map[string]any{"role": "assistant",
		"content": []map[string]any{{"type": "tool_use", "id": "tu" + id, "name": name, "input": map[string]any{"command": input}}}}})
}

func toolResult(t *testing.T, id, use, s string) string {
	return line(t, map[string]any{"type": "user", "uuid": id, "timestamp": testNow.Format(time.RFC3339), "message": map[string]any{"role": "user",
		"content": []map[string]any{{"type": "tool_result", "tool_use_id": use, "content": s}}}})
}

// testNow is when every tool result of the tests is recorded.
var testNow = time.Date(2026, 11, 29, 12, 0, 0, 0, time.Local)

func write(t *testing.T, dir string, lines ...string) string {
	t.Helper()
	p := filepath.Join(dir, "t.jsonl")
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func run(t *testing.T, in string, args ...string) (string, string, error) {
	t.Helper()
	var out, errb bytes.Buffer
	c := RootCmd()
	c.SetArgs(args)
	c.SetOut(&out)
	c.SetErr(&errb)
	c.SetIn(strings.NewReader(in))
	err := c.Execute()
	return out.String(), errb.String(), err
}

const claim = "L'agent s'est arrêté sur la limite hebdomadaire de Sonnet, levée à 20:00."

func TestTranscriptRefusesAnUnbackedClaim(t *testing.T) {
	d := t.TempDir()
	p := write(t, d, user(t, "u1", "go"), assistant(t, "a1", claim))
	out, _, err := run(t, "", "--transcript", p)
	if err == nil {
		t.Fatalf("want a finding, got none: %s", out)
	}
	if !strings.Contains(out, "probe") && !strings.Contains(out, "429") {
		t.Fatalf("reason does not say to probe: %s", out)
	}
}

func TestTranscriptCleanWithoutClaim(t *testing.T) {
	p := write(t, t.TempDir(), user(t, "u1", "go"), assistant(t, "a1", "Done, the PR is green."))
	out, _, err := run(t, "", "--transcript", p)
	if err != nil || !strings.Contains(out, "CLEAN") {
		t.Fatalf("out=%q err=%v", out, err)
	}
}

func TestEvidenceSources(t *testing.T) {
	d := t.TempDir()
	cases := map[string][]string{
		"agent result": {
			user(t, "u1", "go"),
			toolUse(t, "a0", "Agent", "x"),
			toolResultErr(t, "r0", "tua0", "API Error: 429 You've hit your weekly limit"),
			assistant(t, "a1", claim),
		},
		"json marker in a failed launch": {
			user(t, "u1", "go"),
			toolUse(t, "a0", "SendMessage", "x"),
			toolResultErr(t, "r0", "tua0", `{"error":"rate_limit_error"}`),
			assistant(t, "a1", claim),
		},
		"api error entry": {
			user(t, "u1", "go"),
			line(t, map[string]any{"type": "assistant", "uuid": "e", "isApiErrorMessage": true, "message": map[string]any{
				"role": "assistant", "content": []map[string]any{{"type": "text", "text": "You've hit your 5-hour limit"}}}}),
			assistant(t, "a1", claim),
		},
		"live measurement": {
			user(t, "u1", "go"),
			toolUse(t, "a0", "Bash", "aiquota status"),
			toolResult(t, "r0", "tua0", aiquotaOK),
			assistant(t, "a1", claim),
		},
	}
	for name, ls := range cases {
		t.Run(name, func(t *testing.T) {
			p := write(t, d, ls...)
			if out, _, err := run(t, "", "--transcript", p); err != nil {
				t.Fatalf("evidence should excuse: %v %s", err, out)
			}
		})
	}
}

func TestGitHubRateLimitIsNotEvidence(t *testing.T) {
	p := write(t, t.TempDir(),
		user(t, "u1", "go"),
		toolUse(t, "a0", "Agent", "x"),
		toolResult(t, "r0", "tua0", "gh: API rate limit exceeded for user (HTTP 403)"),
		assistant(t, "a1", claim))
	if _, _, err := run(t, "", "--transcript", p); err == nil {
		t.Fatal("a GitHub rate limit must not excuse a Claude claim")
	}
}

func TestEvidenceOfAnEarlierTurnDoesNotCount(t *testing.T) {
	p := write(t, t.TempDir(),
		user(t, "u1", "go"),
		toolUse(t, "a0", "Agent", "x"),
		toolResult(t, "r0", "tua0", "429 usage_limit_reached"),
		assistant(t, "a1", "stopped"),
		user(t, "u2", "and now?"),
		assistant(t, "a2", claim))
	if _, _, err := run(t, "", "--transcript", p); err == nil {
		t.Fatal("last turn has no evidence of its own")
	}
}

func TestQuotationAndCodeAreNotClaims(t *testing.T) {
	p := write(t, t.TempDir(), user(t, "u1", "go"),
		assistant(t, "a1", "The gate matches «la limite hebdomadaire de Sonnet».\n\n```\nthe weekly limit of Sonnet\n```\n"))
	if _, _, err := run(t, "", "--transcript", p); err != nil {
		t.Fatalf("quotation/code refused: %v", err)
	}
}

func TestMissingArgsAndFile(t *testing.T) {
	if _, _, err := run(t, ""); err != nil {
		t.Fatalf("no transcript and no payload must allow, not block: %v", err)
	}
	if _, _, err := run(t, "", "--transcript", filepath.Join(t.TempDir(), "none")); err == nil {
		t.Fatal("missing file must be unanswerable")
	}
}

func redirectState(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	old := stateDir
	stateDir = func() (string, error) { return dir, nil }
	t.Cleanup(func() { stateDir = old })
	return dir
}

func payload(p, session string) string {
	b, _ := json.Marshal(map[string]any{"transcript_path": p, "session_id": session})
	return string(b)
}

func TestHookBlocksThenStandsDown(t *testing.T) {
	state := redirectState(t)
	p := write(t, t.TempDir(), user(t, "u1", "go"), assistant(t, "a1", claim))
	out, _, err := run(t, payload(p, "s1"), "--hook")
	if err != nil || !strings.Contains(out, `"block"`) {
		t.Fatalf("first: %q %v", out, err)
	}
	// the same reply again: already counted, nothing new to refuse
	out, _, _ = run(t, payload(p, "s1"), "--hook")
	if strings.Contains(out, `"block"`) {
		t.Fatalf("second identical stop must not block again: %q", out)
	}
	if _, err := os.Stat(filepath.Join(state, "denials.jsonl")); err != nil {
		t.Fatalf("no deny log: %v", err)
	}
	why, _, err := run(t, "", "why", "-n", "3")
	if err != nil || !strings.Contains(why, "hebdomadaire") {
		t.Fatalf("why: %q %v", why, err)
	}
}

func TestHookMaxBlocks(t *testing.T) {
	redirectState(t)
	d := t.TempDir()
	ls := []string{user(t, "u1", "go")}
	for i := 0; i < 3; i++ {
		ls = append(ls, assistant(t, fmt.Sprintf("a%d", i), claim+strings.Repeat(" ", i)))
		p := write(t, d, ls...)
		out, _, _ := run(t, payload(p, "s2"), "--hook")
		want := i < 2
		if got := strings.Contains(out, `"block"`); got != want {
			t.Fatalf("stop %d: block=%v want %v (%s)", i, got, want, out)
		}
	}
}

func TestHookFailsOpen(t *testing.T) {
	redirectState(t)
	for name, in := range map[string]string{
		"not json":      "nope",
		"no transcript": `{"session_id":"s"}`,
		"subagent":      `{"transcript_path":"/x","session_id":"s","agent_id":"a"}`,
		"unreadable":    `{"transcript_path":"/does/not/exist","session_id":"s"}`,
		"bad session":   `{"transcript_path":"/does/not/exist","session_id":"../x"}`,
	} {
		out, _, err := run(t, in, "--hook")
		if err != nil || strings.Contains(out, `"block"`) {
			t.Fatalf("%s: out=%q err=%v", name, out, err)
		}
	}
}

func TestHookNoStateNoRefusal(t *testing.T) {
	old := stateDir
	stateDir = func() (string, error) { return "", fmt.Errorf("none") }
	defer func() { stateDir = old }()
	p := write(t, t.TempDir(), user(t, "u1", "go"), assistant(t, "a1", claim))
	out, _, _ := run(t, payload(p, "s3"), "--hook")
	if strings.Contains(out, `"block"`) {
		t.Fatalf("must not refuse what it cannot count: %q", out)
	}
}

func TestHookModeDetection(t *testing.T) {
	for args, want := range map[string]bool{"--hook": true, "--hook=true": true, "--hook=false": false, "sweep": false} {
		if got := hookMode([]string{args}); got != want {
			t.Errorf("%s: %v", args, got)
		}
	}
}

func TestServeFailureStillAnswers(t *testing.T) {
	var out, errb bytes.Buffer
	serve([]string{"--hook", "--bogus"}, &out, &errb, func() { t.Fatal("plain") })
	if strings.TrimSpace(out.String()) != "{}" {
		t.Fatalf("out=%q", out.String())
	}
	called := false
	serve([]string{"sweep"}, &out, &errb, func() { called = true })
	if !called {
		t.Fatal("plain not run")
	}
}

func TestSweep(t *testing.T) {
	d := t.TempDir()
	sub := filepath.Join(d, "proj")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, sub, user(t, "u1", "go"), assistant(t, "a1", claim))
	out, _, err := run(t, "", "sweep", "--show", d)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "refused 1") || !strings.Contains(out, "hebdomadaire") {
		t.Fatalf("sweep: %s", out)
	}
	if _, _, err := run(t, "", "sweep", filepath.Join(d, "none")); err == nil {
		t.Fatal("missing dir must fail")
	}
}

func TestWhyWithoutLog(t *testing.T) {
	redirectState(t)
	if _, _, err := run(t, "", "why"); err == nil {
		t.Fatal("no log must be unanswerable")
	}
}
