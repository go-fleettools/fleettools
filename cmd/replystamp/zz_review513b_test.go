package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"testing"
)

// Review 2 of PR #513: driveHook (main.go:208-215) has no recover, and neither
// has cli.Drive. A panic under --hook escapes dispatch and main; the runtime
// exits 2, which a Stop hook reads as BLOCK.
func TestReview513bHookPanicEscapes(t *testing.T) {
	tr := transcript(t, userTurn("proceed"), assistantText("a1", "recur is green."))
	pf := filepath.Join(t.TempDir(), "payload.json")
	if err := os.WriteFile(pf, []byte(payload(t, tr, "sess1")), 0o600); err != nil {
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
			t.Fatalf("a panic under --hook escapes driveHook (process exits 2 = BLOCK): %v", r)
		}
	}()
	var out, errb bytes.Buffer
	dispatch([]string{"--hook"}, &out, &errb, func(io.Writer) {})
	t.Logf("no panic reached: out=%q err=%q", out.String(), errb.String())
}
