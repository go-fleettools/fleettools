//go:build !windows

package main

import (
	"context"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"testing"
	"time"
)

// With every stop signal ignored at start, signalCtx subscribes to nothing:
// NotifyContext with an empty list would catch EVERY signal. The body runs in
// a child process, because signal.Ignore cannot be undone in this one (later
// tests read signal.Ignored).
func TestR6AllStopSignalsIgnoredSubscribesToNothing(t *testing.T) {
	if os.Getenv("R6_IGNORED_CHILD") == "1" {
		r6IgnoredChild(t)
		return
	}
	c := exec.Command(os.Args[0], "-test.run=^TestR6AllStopSignalsIgnoredSubscribesToNothing$", "-test.count=1")
	c.Env = append(os.Environ(), "R6_IGNORED_CHILD=1")
	out, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("child: %v\n%s", err, out)
	}
}

func r6IgnoredChild(t *testing.T) {
	signal.Ignore(stopSignals...)
	ctx, stop := signalCtx(context.Background())
	defer stop()
	// SIGUSR1 is not a stop signal: it must not cancel the context.
	usr := make(chan os.Signal, 1)
	signal.Notify(usr, syscall.SIGUSR1)
	defer signal.Stop(usr)
	if err := syscall.Kill(os.Getpid(), syscall.SIGUSR1); err != nil {
		t.Fatal(err)
	}
	select {
	case <-usr:
	case <-time.After(5 * time.Second):
		t.Fatal("SIGUSR1 not delivered")
	}
	select {
	case <-ctx.Done():
		t.Errorf("a signal that is not a stop signal cancelled the context")
	case <-time.After(300 * time.Millisecond):
	}
}
