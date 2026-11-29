//go:build unix

package main

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A FIFO as the transcript path blocks os.Open forever. Unix only: Mkfifo does
// not exist on Windows (the rest of the round 4 tests are in review_test.go).
func TestR4FifoTranscriptHangs(t *testing.T) {
	redirectState(t)
	p := filepath.Join(t.TempDir(), "t.jsonl")
	if err := syscall.Mkfifo(p, 0o600); err != nil {
		t.Skip(err)
	}
	ch := make(chan string, 1)
	go func() { out, _, _ := run(t, payload(p, "s1"), "--hook"); ch <- out }()
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		if f, err := os.OpenFile(p, os.O_WRONLY, 0); err == nil {
			f.Close()
		}
		t.Errorf("no answer after 2s on a FIFO transcript")
	}
}
