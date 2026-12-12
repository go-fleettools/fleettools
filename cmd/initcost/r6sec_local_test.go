//go:build linux

package main

// Witnesses of the security review, round 6 of #564: a signal after the last
// round, a signal ignored at start (nohup), and GOFLAGS in the go env file.

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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

// ---- a signal ignored at start (nohup) ----

func TestR6HelperPlain(t *testing.T) {
	if os.Getenv("R6_HELPER") != "plain" {
		t.Skip("helper")
	}
	_ = os.WriteFile(os.Getenv("PIDFILE"), []byte("1\n"), 0o644)
	time.Sleep(3 * time.Second)
}

// r6nohup starts the test binary with SIGHUP ignored, as nohup(1) does.
func r6nohup(t *testing.T, run string, env ...string) *exec.Cmd {
	t.Helper()
	c := exec.Command("/bin/sh", "-c", `trap "" HUP; exec "$0" "$@"`, os.Args[0], "-test.run="+run)
	c.Env = append(os.Environ(), env...)
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(c.Process.Pid, syscall.SIGKILL) })
	return c
}

func r6wait(c *exec.Cmd, d time.Duration) (ended bool, err error) {
	done := make(chan error, 1)
	go func() { done <- c.Wait() }()
	select {
	case err = <-done:
		return true, err
	case <-time.After(d):
		return false, nil
	}
}

func TestR6HangupIgnoredAtStart(t *testing.T) {
	// Control: a Go process that never asks for SIGHUP keeps ignoring it.
	pidfile := filepath.Join(t.TempDir(), "pid")
	plain := r6nohup(t, "^TestR6HelperPlain$", "R6_HELPER=plain", "PIDFILE="+pidfile)
	r3pid(t, pidfile)
	_ = syscall.Kill(plain.Process.Pid, syscall.SIGHUP)
	ended, err := r6wait(plain, 10*time.Second)
	t.Logf("control: ended=%v err=%v", ended, err)
	if !ended || err != nil {
		t.Fatalf("control: the plain helper did not survive SIGHUP to its normal end: ended=%v err=%v", ended, err)
	}

	// The tool, started the same way, measuring a binary that sleeps 4 s.
	dir := t.TempDir()
	pidfile = filepath.Join(dir, "pid")
	marker := filepath.Join(dir, "finished")
	bin := script(t, `echo $$ > "$PIDFILE"
sleep 4
echo done > "`+marker+`"`)
	tool := r6nohup(t, "^TestR3HelperOnce$", "R3_HELPER=once", "R3_BIN="+bin, "PIDFILE="+pidfile)
	binPid := r3pid(t, pidfile)
	t.Cleanup(func() { _ = syscall.Kill(-binPid, syscall.SIGKILL) })
	start := time.Now()
	_ = syscall.Kill(tool.Process.Pid, syscall.SIGHUP)
	ended, err = r6wait(tool, 15*time.Second)
	_, merr := os.Stat(marker)
	t.Logf("tool under nohup: ended=%v after %v err=%v, measured binary finished=%v", ended, time.Since(start).Round(100*time.Millisecond), err, merr == nil)
	if merr != nil {
		t.Errorf("SIGHUP was ignored at start (nohup), yet a hangup stopped the measured binary: the tool took the signal back")
	}
}

// ---- go list and the go env file ----

func TestR6GoListAndTheGoEnvFile(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{
		"go.mod":  "module r6mod\n\ngo 1.22\n",
		"a.go":    "package main\n\nfunc main() {}\n",
		"tag.go":  "//go:build r6tag\n\npackage main\n\nimport _ \"html/template\"\n",
		"envfile": "GOFLAGS=-tags=r6tag\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("GOWORK", "off")
	plain, err := goList(context.Background(), dir, ".")
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(plain, "html/template") {
		t.Fatalf("control: html/template listed without the tag")
	}
	t.Setenv("GOENV", filepath.Join(dir, "envfile"))
	got, err := goList(context.Background(), dir, ".")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("with GOFLAGS in the go env file: html/template listed=%v (%d packages against %d)", slices.Contains(got, "html/template"), len(got), len(plain))
	if slices.Contains(got, "html/template") {
		t.Errorf("a GOFLAGS set in the go env file (go env -w) still reaches go list: GOFLAGS= in the environment does not clear it")
	}
}
