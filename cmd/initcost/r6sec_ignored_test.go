//go:build linux

package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"
	"testing"
	"time"
)

// With every stop signal ignored at start, signalCtx subscribes to nothing:
// NotifyContext with an empty list would catch EVERY signal.
func TestR6AllStopSignalsIgnoredSubscribesToNothing(t *testing.T) {
	signal.Ignore(stopSignals...)
	t.Cleanup(func() { signal.Reset(stopSignals...) })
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
