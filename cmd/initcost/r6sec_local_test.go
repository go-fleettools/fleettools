//go:build linux

package main

// Witnesses of the security review, round 6 of #564: a signal ignored at start
// (nohup), and GOFLAGS in the go env file. (A signal after the last round is in
// r6sec_after_test.go.)

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"
)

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
