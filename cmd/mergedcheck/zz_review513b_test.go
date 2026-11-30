package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// Review 2 of PR #513: under --hook, serve (main.go:112-121) has no recover,
// and neither has cli.Drive. A panic escapes to main and the runtime exits 2,
// which a Stop hook reads as BLOCK.
func TestReview513bHookPanicEscapes(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "bad.jsonl")
	if err := os.WriteFile(bad, []byte(transcriptOf(t, step{text: "PR #12 is merged."})), 0o600); err != nil {
		t.Fatal(err)
	}
	p, _ := json.Marshal(map[string]any{"session_id": "s1", "transcript_path": bad})
	pf := filepath.Join(dir, "payload.json")
	if err := os.WriteFile(pf, p, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(pf)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	oldIn, oldDir := os.Stdin, stateDir
	os.Stdin = f
	stateDir = func() (string, error) { panic("boom") }
	defer func() { os.Stdin, stateDir = oldIn, oldDir }()
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("a panic under --hook escapes serve (process exits 2 = BLOCK): %v", r)
		}
	}()
	var out, errb bytes.Buffer
	serve([]string{"--hook"}, &out, &errb, func() { t.Fatal("plain called") })
	t.Logf("no panic reached: out=%q err=%q", out.String(), errb.String())
}
