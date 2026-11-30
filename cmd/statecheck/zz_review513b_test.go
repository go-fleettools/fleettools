package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// Review 2 of PR #513: under --hook, serve (main.go:111-120) has no recover,
// and neither has cli.Drive. A panic escapes to main and the runtime exits 2,
// which a Stop hook reads as BLOCK. RunStopHook's recover covers only the
// NON-hook path (serve's plain()). Here the panic is injected through the
// stateDir seam, reached once the reply has a finding.
func TestReview513bHookPanicEscapes(t *testing.T) {
	tr := write(t, "t.jsonl", user(t, "hello")+assistant(t, "a1", text(stale)))
	pf := filepath.Join(t.TempDir(), "payload.json")
	if err := os.WriteFile(pf, []byte(payload(t, map[string]any{"session_id": "s1", "transcript_path": tr})), 0o600); err != nil {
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
