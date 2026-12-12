//go:build !windows

package main

// Witnesses of the security review, round 6 of #564: a signal after the last
// round ends every mode with exit 2. Not linux-only, so that mutsweep, which
// runs the suite on the developer's machine, holds the checks in doCheck.

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// sigWriter sends sig to this process on its first Write, then waits for the
// delivery: doCheck writes to out only AFTER measure returned.
type sigWriter struct {
	once sync.Once
	sig  syscall.Signal
	buf  strings.Builder
}

func (w *sigWriter) Write(p []byte) (int, error) {
	w.once.Do(func() {
		_ = syscall.Kill(os.Getpid(), w.sig)
		time.Sleep(300 * time.Millisecond)
	})
	return w.buf.Write(p)
}

// Is "ctx cancelled while measure returned nil" reachable? A signal that lands
// after the last round. Help says such a signal exits 2.
func TestR6SignalAfterTheLastRoundCheck(t *testing.T) {
	bin := script(t, lines(fooLine))
	base := filepath.Join(t.TempDir(), "b.json")
	if err := writeBaseline(base, baseline{TotalAllocs: 9, Packages: map[string]uint64{"foo": 3}}); err != nil {
		t.Fatal(err)
	}
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
		w := &sigWriter{sig: sig}
		err := doCheck(context.Background(), w, options{rounds: 3, timeout: 10 * time.Second, baseline: base}, []string{bin})
		t.Logf("%v after the last round: err=%v out=%q", sig, err, w.buf.String())
		if err == nil {
			t.Errorf("%v was caught after the last round and check still answered ok (exit 0); help says exit 2", sig)
		}
	}
}

// The same instant on the write path: the warning is printed after measure and
// before the write.
func TestR6SignalAfterTheLastRoundWrite(t *testing.T) {
	bin := buildInitProg(t, t.TempDir(), 10)
	base := filepath.Join(t.TempDir(), "b.json")
	w := &sigWriter{sig: syscall.SIGTERM}
	err := doCheck(context.Background(), w, options{rounds: 3, timeout: 10 * time.Second, baseline: base, write: true}, []string{bin, "--help"})
	_, serr := os.Stat(base)
	t.Logf("SIGTERM before the write: err=%v baseline stat err=%v out=%q", err, serr, w.buf.String())
	if !strings.Contains(w.buf.String(), "warning:") {
		t.Fatalf("the signal was not sent before the write (no warning printed)")
	}
	if err == nil && serr == nil {
		t.Errorf("SIGTERM was caught before the write; the baseline was written and the tool answered 0; help says exit 2")
	}
	left, _ := filepath.Glob(filepath.Join(filepath.Dir(base), ".initcost-baseline-*"))
	if len(left) != 0 {
		t.Errorf("temp files left: %v", left)
	}
}

// With --deny the same instant is refused by goList: the two paths differ.
func TestR6SignalAfterTheLastRoundDeny(t *testing.T) {
	bin := script(t, lines(fooLine))
	base := filepath.Join(t.TempDir(), "b.json")
	if err := writeBaseline(base, baseline{TotalAllocs: 9, Packages: map[string]uint64{"foo": 3}}); err != nil {
		t.Fatal(err)
	}
	w := &sigWriter{sig: syscall.SIGINT}
	err := doCheck(context.Background(), w, options{rounds: 3, timeout: 10 * time.Second, baseline: base, deny: "html/template", pkg: "fmt"}, []string{bin})
	t.Logf("with --deny: err=%v", err)
	if err == nil || !strings.Contains(err.Error(), "interrupted") {
		t.Errorf("with --deny a signal after the last round was not refused: %v", err)
	}
}

// run has the same whole-run signal context: a signal after the last round
// ends it with exit 2 too (review r7 of #564).
func TestR7RunSignalAfterTheLastRound(t *testing.T) {
	bin := script(t, lines(fooLine))
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
		w := &sigWriter{sig: sig}
		err := doRun(context.Background(), w, options{rounds: 3, timeout: 10 * time.Second}, []string{bin})
		t.Logf("run, %v after the last round: err=%v out=%q", sig, err, w.buf.String())
		if err == nil || !strings.Contains(err.Error(), "interrupted") {
			t.Errorf("run: %v was caught after the last round and the run did not exit 2: %v", sig, err)
		}
	}
}
