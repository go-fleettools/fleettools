//go:build unix

package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"reflect"
	"syscall"
	"testing"
	"time"
)

// startIgnoringHUP starts this test binary as the testshard program, hanging
// shards included, with SIGHUP set to SIG_IGN at its start: what nohup does. A
// shell sets the disposition and execs the program (same pid; an ignored
// disposition survives exec), so this test process's own signals are never
// touched.
func startIgnoringHUP(t *testing.T, dir string) (*exec.Cmd, chan error) {
	t.Helper()
	self, _ := os.Executable()
	c := exec.Command("sh", "-c", `trap "" HUP; exec "$@"`, "sh", self, "--count", "2", "--timeout", "2m", self)
	c.Env = append(os.Environ(), "TESTSHARD_AS_CLI=1", "TESTSHARD_FAKE=hangrun", "TESTSHARD_PIDDIR="+dir)
	t.Cleanup(func() {
		if c.Process != nil {
			c.Process.Kill() // a no-op once it has gone
		}
		killRecorded(t, dir)
	})
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- c.Wait() }()
	for end := time.Now().Add(20 * time.Second); len(pids(t, dir, "gc")) < 3 && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
	}
	if len(pids(t, dir, "gc")) < 3 {
		t.Fatalf("the shards did not start: %v", pids(t, dir, "gc"))
	}
	return c, done
}

// alive reports whether the process pid still runs.
func alive(pid int) bool {
	p, err := os.FindProcess(pid)
	return err == nil && p.Signal(syscall.Signal(0)) == nil
}

// nohup ignores SIGHUP and starts testshard: the signal must not stop it or its
// shards, while a SIGTERM still does.
func TestSIGHUPIgnoredAtStartDoesNotStopTheRun(t *testing.T) {
	dir := t.TempDir()
	c, done := startIgnoringHUP(t, dir)
	if err := c.Process.Signal(syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		t.Fatalf("testshard stopped on a SIGHUP that was ignored at its start: %v", err)
	case <-time.After(1500 * time.Millisecond):
	}
	for _, kind := range []string{"shard", "gc"} {
		for _, pid := range pids(t, dir, kind) {
			if !alive(pid) {
				t.Errorf("%s process %d was stopped by the ignored SIGHUP", kind, pid)
			}
		}
	}
	if err := c.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		var ee *exec.ExitError
		if !errors.As(err, &ee) || ee.ExitCode() != 1 {
			t.Errorf("testshard ended with %v after a SIGTERM, want exit status 1", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("testshard did not stop after SIGTERM")
	}
	waitGone(t, dir, "shard")
	waitGone(t, dir, "gc")
}

func TestWatchedLeavesOutTheSignalsIgnoredAtStart(t *testing.T) {
	all := []os.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT}
	for name, c := range map[string]struct {
		ignored []os.Signal
		want    []os.Signal
	}{
		"none":   {nil, all},
		"hup":    {[]os.Signal{syscall.SIGHUP}, []os.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGQUIT}},
		"two":    {[]os.Signal{syscall.SIGINT, syscall.SIGQUIT}, []os.Signal{syscall.SIGTERM, syscall.SIGHUP}},
		"all":    {all, nil},
		"other":  {[]os.Signal{syscall.SIGUSR1}, all},
		"unlike": {[]os.Signal{syscall.SIGHUP, syscall.SIGHUP}, []os.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGQUIT}},
	} {
		got := watched(all, func(s os.Signal) bool {
			for _, i := range c.ignored {
				if i == s {
					return true
				}
			}
			return false
		})
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: watched %v, want %v", name, got, c.want)
		}
	}
}

// With nothing left to watch, signal.NotifyContext would watch EVERY signal:
// the run must not stop on one that has nothing to do with stopping.
func TestNothingToWatchWatchesNothing(t *testing.T) {
	ctx, stop := stopContext(context.Background(), nil)
	defer stop()
	if err := syscall.Kill(os.Getpid(), syscall.SIGWINCH); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ctx.Done():
		t.Fatalf("a SIGWINCH stopped a run that watches no signal: %v", ctx.Err())
	case <-time.After(300 * time.Millisecond):
	}
	stop()
	if ctx.Err() == nil {
		t.Fatal("stop did not end the context")
	}
}

// A signal in the list does stop the context.
func TestStopContextStopsOnAWatchedSignal(t *testing.T) {
	ctx, stop := stopContext(context.Background(), []os.Signal{syscall.SIGUSR2})
	defer stop()
	if err := syscall.Kill(os.Getpid(), syscall.SIGUSR2); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("a watched signal did not stop the context")
	}
}
