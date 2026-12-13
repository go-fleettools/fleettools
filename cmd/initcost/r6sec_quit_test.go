//go:build linux

package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// SIGQUIT keeps the Go default: a goroutine dump, exit status 2. The tool
// must not catch it.
func TestR6SigquitDumpsGoroutines(t *testing.T) {
	pidfile := filepath.Join(t.TempDir(), "pid")
	bin := script(t, `echo $$ > "$PIDFILE"
sleep 120`)
	tool := exec.Command(os.Args[0], "-test.run=^TestR3HelperOnce$")
	tool.Env = append(os.Environ(), "R3_HELPER=once", "R3_BIN="+bin, "PIDFILE="+pidfile)
	tool.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var stderr bytes.Buffer
	tool.Stderr = &stderr
	if err := tool.Start(); err != nil {
		t.Fatal(err)
	}
	binPid := r3pid(t, pidfile)
	t.Cleanup(func() {
		_ = syscall.Kill(-binPid, syscall.SIGKILL)
		_ = syscall.Kill(tool.Process.Pid, syscall.SIGKILL)
	})
	if err := syscall.Kill(tool.Process.Pid, syscall.SIGQUIT); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- tool.Wait() }()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatalf("the tool did not end on SIGQUIT")
	}
	if !strings.Contains(stderr.String(), "SIGQUIT: quit") || !strings.Contains(stderr.String(), "goroutine ") {
		t.Errorf("SIGQUIT did not dump goroutines: %.300q", stderr.String())
	}
}

func TestR6HelpSaysSigquitKeepsItsDefault(t *testing.T) {
	if strings.Contains(longHelp, "SIGHUP and SIGQUIT") {
		t.Errorf("help still says SIGQUIT is caught")
	}
	if !strings.Contains(longHelp, "SIGQUIT keeps") {
		t.Errorf("help does not say what SIGQUIT does")
	}
}
