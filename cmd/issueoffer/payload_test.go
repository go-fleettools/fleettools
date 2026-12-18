// Copyright (c) the go-fleettools authors.
// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func fullPayload(t *testing.T, m map[string]any) string {
	t.Helper()
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The Stop payload's last_assistant_message is judged when present: the
// transcript may lack the final message at Stop time (hooks reference, Stop).
func TestLastAssistantMessageIsJudged(t *testing.T) {
	isolate(t)
	clean := writeFile(t, "t.jsonl", user(t, "u1", "go")+assistant(t, "a1", "Tout est vert."))
	// the transcript is clean, the message is not: it blocks
	in := fullPayload(t, map[string]any{"session_id": "s", "transcript_path": clean, "last_assistant_message": offerText})
	if out, _, _ := run(t, in, "--hook"); !strings.Contains(out, `"block"`) {
		t.Errorf("message not judged: %q", out)
	}
	// without a transcript path the message alone is judged
	in = fullPayload(t, map[string]any{"session_id": "s2", "last_assistant_message": offerText})
	if out, _, _ := run(t, in, "--hook"); !strings.Contains(out, `"block"`) {
		t.Errorf("message alone not judged: %q", out)
	}
	// an unreadable transcript does not stop the message from being judged
	in = fullPayload(t, map[string]any{"session_id": "s3", "transcript_path": filepath.Join(t.TempDir(), "absent.jsonl"), "last_assistant_message": offerText})
	if out, _, _ := run(t, in, "--hook"); !strings.Contains(out, `"block"`) {
		t.Errorf("message with unreadable transcript not judged: %q", out)
	}
	// the transcript offers, the message is clean: the message wins
	dirty := writeFile(t, "d.jsonl", user(t, "u1", "go")+assistant(t, "a1", offerText))
	in = fullPayload(t, map[string]any{"session_id": "s4", "transcript_path": dirty, "last_assistant_message": "Tout est vert."})
	if out, _, _ := run(t, in, "--hook"); strings.Contains(out, `"block"`) {
		t.Errorf("transcript judged over the message: %q", out)
	}
	// absent message: the transcript is the fallback
	in = fullPayload(t, map[string]any{"session_id": "s5", "transcript_path": dirty})
	if out, _, _ := run(t, in, "--hook"); !strings.Contains(out, `"block"`) {
		t.Errorf("transcript fallback: %q", out)
	}
}

// stop_hook_active means a Stop hook already blocked this turn: stand down.
func TestStopHookActiveStandsDown(t *testing.T) {
	isolate(t)
	tr := writeFile(t, "t.jsonl", user(t, "u1", "go")+assistant(t, "a1", offerText))
	in := fullPayload(t, map[string]any{"session_id": "s", "transcript_path": tr, "stop_hook_active": true})
	out, e, code := run(t, in, "--hook")
	if code != 0 || strings.TrimSpace(out) != "{}" || !strings.Contains(e, "stop_hook_active") {
		t.Errorf("%d %q %q", code, out, e)
	}
	in = fullPayload(t, map[string]any{"session_id": "s", "transcript_path": tr, "stop_hook_active": false})
	if out, _, _ := run(t, in, "--hook"); !strings.Contains(out, `"block"`) {
		t.Errorf("control: %q", out)
	}
}

// Old session files are pruned; recent ones, other files and sub-directories stay.
func TestPruneSessions(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	mk := func(name string, age time.Duration) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, at.Add(-age), at.Add(-age)); err != nil {
			t.Fatal(err)
		}
		return p
	}
	oldJSON := mk("old.json", 8*24*time.Hour)
	newJSON := mk("new.json", 6*24*time.Hour)
	oldOther := mk("old.txt", 30*24*time.Hour)
	sub := filepath.Join(dir, "dir.json")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	pruneSessions(dir, at)
	exists := func(p string) bool { _, err := os.Stat(p); return err == nil }
	if exists(oldJSON) || !exists(newJSON) || !exists(oldOther) || !exists(sub) {
		t.Errorf("old gone %v, new kept %v, other kept %v, dir kept %v", !exists(oldJSON), exists(newJSON), exists(oldOther), exists(sub))
	}
	// a missing directory is silent
	pruneSessions(filepath.Join(dir, "absent"), at)
}

// A directory read that fails part-way hands back the entries read so far
// with an error: nothing is pruned from them.
func TestPruneSessionsFailedReadPrunesNothing(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	p := filepath.Join(dir, "old.json")
	if err := os.WriteFile(p, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := at.Add(-30 * 24 * time.Hour)
	if err := os.Chtimes(p, old, old); err != nil {
		t.Fatal(err)
	}
	real := readDir
	defer func() { readDir = real }()
	readDir = func(d string) ([]os.DirEntry, error) {
		e, _ := os.ReadDir(d)
		return e, errors.New("read failed half way")
	}
	pruneSessions(dir, at)
	if _, err := os.Stat(p); err != nil {
		t.Errorf("pruned after a failed read: %v", err)
	}
}

// At most sessionPruneMax entries are examined per run.
func TestPruneSessionsIsBounded(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	n := sessionPruneMax + 5
	for i := 0; i < n; i++ {
		p := filepath.Join(dir, "s"+string(rune('a'+i/26))+string(rune('a'+i%26))+".json")
		if err := os.WriteFile(p, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		old := at.Add(-30 * 24 * time.Hour)
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
	pruneSessions(dir, at)
	left, err := os.ReadDir(dir)
	if err != nil || len(left) != 5 {
		t.Errorf("want 5 left after one bounded pass, got %d (%v)", len(left), err)
	}
}

// A refusal prunes the sessions directory it wrote to.
func TestRefusalPrunesOldSessions(t *testing.T) {
	dir := isolate(t)
	sessions := filepath.Join(dir, "sessions")
	if err := os.MkdirAll(sessions, 0o755); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(sessions, "stale.json")
	if err := os.WriteFile(stale, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-30 * 24 * time.Hour)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}
	tr := writeFile(t, "t.jsonl", user(t, "u1", "go")+assistant(t, "a1", offerText))
	if out, _, _ := run(t, payload("s", tr), "--hook"); !strings.Contains(out, `"block"`) {
		t.Fatalf("no block: %q", out)
	}
	if _, err := os.Stat(stale); err == nil {
		t.Error("stale session file kept")
	}
	if _, err := os.Stat(filepath.Join(sessions, "s.json")); err != nil {
		t.Errorf("current session file lost: %v", err)
	}
}
