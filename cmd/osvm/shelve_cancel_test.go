package main

import (
	"context"
	"errors"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/servers"
)

// A wait cut short by the caller (Ctrl-C) must say so, not claim that the
// --timeout elapsed: the two call for different reactions.
func TestPollServerStatusCallerCancelIsNotATimeout(t *testing.T) {
	f := newFake(t)
	f.srvStatus = "SHELVED"
	c, err := connect(context.Background(), "test")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = pollServerStatus(ctx, c, servers.Server{ID: "s1", Name: "vm"}, time.Minute, "SHELVED_OFFLOADED",
		func(s string) bool { return s == "SHELVED_OFFLOADED" }, func(string) bool { return false })
	if err == nil || !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "ended by the caller") {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), "timeout after") {
		t.Errorf("a caller cancel was reported as a timeout: %v", err)
	}
}

// Ctrl-C must reach the cancel path: the context main hands to the command
// ends on SIGINT (the process survives because the signal is caught).
func TestNotifyContextEndsOnInterrupt(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a process cannot signal itself with os.Interrupt on Windows")
	}
	ctx, stop := notifyContext()
	defer stop()
	if ctx.Err() != nil {
		t.Fatalf("cancelled before any signal: %v", ctx.Err())
	}
	p, err := os.FindProcess(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("SIGINT did not cancel the context")
	}
}
