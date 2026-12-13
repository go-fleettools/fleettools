//go:build linux

package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// SIGTERM to the tool while a round runs: once stops the binary and says so.
func TestR4SignalStopsTheRound(t *testing.T) {
	pidfile := filepath.Join(t.TempDir(), "pid")
	bin := script(t, `echo $$ > "`+pidfile+`"
sleep 120`)
	go func() {
		for i := 0; i < 500; i++ { // wait for the binary to be running
			if b, err := os.ReadFile(pidfile); err == nil && len(b) > 1 {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
	}()
	start := time.Now()
	_, err := once(context.Background(), bin, nil, time.Minute)
	if err == nil || !strings.Contains(err.Error(), "interrupted") {
		t.Fatalf("err=%v", err)
	}
	if time.Since(start) > 30*time.Second {
		t.Errorf("took %v", time.Since(start))
	}
	if !r3gone(r3pid(t, pidfile)) {
		t.Error("the binary survived the signal")
	}
}

// A cancelled context reaches go list: it says interrupted, not a go failure.
func TestR4GoListInterrupted(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := goList(ctx, ".", "./...")
	if err == nil || !strings.Contains(err.Error(), "interrupted") {
		t.Fatalf("err=%v", err)
	}
}

// A binary that cannot start leaves no process: killGroup is a no-op.
func TestR4CannotStartThenNoGroup(t *testing.T) {
	_, err := once(context.Background(), "./does/not/exist", nil, time.Second)
	if err == nil || !strings.Contains(err.Error(), "cannot start") {
		t.Fatalf("err=%v", err)
	}
}
