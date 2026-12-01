//go:build unix

package main

import (
	"context"
	"os"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/mod/module"
)

// A call that starts after the signal runs no go: the signal goroutine is
// about to remove the run directory and exit.
func TestCheckAfterInterruptRunsNoGo(t *testing.T) {
	_, calls := rig(t, cfgOK())
	r, err := newRunner(cfgOK(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer r.close()
	r.interrupted.Store(true)
	ans, detail, fatal := r.check(context.Background(), module.Version{Path: mod, Version: "v1.0.0"})
	if ans != unread || detail != "interrupted" || fatal != "" || len(calls()) != 0 {
		t.Fatalf("answer %v detail %q fatal %q, %d call(s)", ans, detail, fatal, len(calls()))
	}
}

// A real SIGINT while go runs: the process exits 130 (the exit seam gets it),
// and the wait itself never goes on, neither to another round nor to a verdict
// that would end the process with another status first.
func TestSignalDuringACallNeverLetsTheWaitGoOn(t *testing.T) {
	_, calls := rig(t, cfgOK(), step{Stderr: sumdb404, Exit: 1, SleepMS: 20000})
	code := make(chan int, 1)
	oldExit := exit
	exit = func(c int) { code <- c }
	t.Cleanup(func() { exit = oldExit })
	var sleeps atomic.Int32
	sleep = func(time.Duration) { sleeps.Add(1) }
	type result struct {
		code      int
		out, errs string
	}
	done := make(chan result, 1)
	go func() {
		c, o, e := drive("--deadline", "1h", "--interval", "15s", mod+"@v1.0.0")
		done <- result{c, o, e}
	}()
	for start := time.Now(); len(calls()) == 0; time.Sleep(10 * time.Millisecond) {
		if time.Since(start) > 10*time.Second {
			t.Fatal("go never started")
		}
	}
	if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	select {
	case c := <-code:
		if c != 130 {
			t.Fatalf("exit %d, want 130", c)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no exit after the signal")
	}
	select {
	case r := <-done:
		t.Fatalf("the wait returned %d after the signal: out %q err %q", r.code, r.out, r.errs)
	case <-time.After(300 * time.Millisecond):
	}
	if n := sleeps.Load(); n != 0 {
		t.Fatalf("%d sleep(s) after the signal", n)
	}
}
