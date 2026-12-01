//go:build unix

package main

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"
	"testing"
	"time"
)

// The test binary is, by role, a fake QEMU that hangs after recording its PID,
// or a runner that boots that fake.
func init() {
	switch os.Getenv("TAMAGOEXEC_TEST_ROLE") {
	case "fakeqemu":
		_ = os.WriteFile(os.Getenv("TAMAGOEXEC_TEST_PIDFILE"), []byte(strconv.Itoa(os.Getpid())), 0o600)
		time.Sleep(time.Minute)
		os.Exit(0)
	case "runner":
		exe, _ := os.Executable()
		os.Setenv("TAMAGOEXEC_TEST_ROLE", "fakeqemu")

		code, _ := Run(context.Background(), Options{QEMU: exe, Machine: "virt", CPU: "max", Memory: "64M", Timeout: time.Minute}, "kernel", io.Discard)
		os.Exit(code)
	}
}

var pdeathsigWorks = runtime.GOOS == "linux"

// startRunner starts a runner process whose QEMU is the hanging fake and
// returns it with the PID of that QEMU.
func startRunner(t *testing.T) (*exec.Cmd, int) {
	t.Helper()

	pidfile := filepath.Join(t.TempDir(), "pid")
	c := exec.Command(mustExe(t))
	c.Env = append(os.Environ(), "TAMAGOEXEC_TEST_ROLE=runner", "TAMAGOEXEC_TEST_PIDFILE="+pidfile)

	if err := c.Start(); err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 100; i++ {
		time.Sleep(50 * time.Millisecond)

		b, _ := os.ReadFile(pidfile)
		if pid, _ := strconv.Atoi(string(b)); pid > 0 {
			return c, pid
		}
	}

	_ = c.Process.Kill()
	t.Fatal("fake QEMU never started")

	return nil, 0
}

func alive(pid int) bool {
	return syscall.Kill(pid, 0) == nil
}

// go test's timeout sends SIGQUIT and then SIGKILL; neither may leave QEMU behind.
func TestOrphanOnRunnerSignal(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGINT, syscall.SIGQUIT} {
		t.Run(sig.String(), func(t *testing.T) {
			c, pid := startRunner(t)

			_ = c.Process.Signal(sig)
			err := c.Wait()

			if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != ExitStopped {
				_ = syscall.Kill(pid, syscall.SIGKILL)
				t.Fatalf("runner ended with %v, want exit %d", err, ExitStopped)
			}

			time.Sleep(200 * time.Millisecond)

			if alive(pid) {
				_ = syscall.Kill(pid, syscall.SIGKILL)
				t.Fatalf("QEMU (pid %d) outlived the runner stopped by %v", pid, sig)
			}
		})
	}
}

func TestOrphanOnRunnerSIGKILL(t *testing.T) {
	if !pdeathsigWorks {
		t.Skip("only Linux kills a child with its parent")
	}

	c, pid := startRunner(t)

	_ = c.Process.Kill()
	_ = c.Wait()

	for i := 0; i < 40 && alive(pid); i++ {
		time.Sleep(50 * time.Millisecond)
	}

	if alive(pid) {
		_ = syscall.Kill(pid, syscall.SIGKILL)
		t.Fatalf("QEMU (pid %d) outlived the runner killed by SIGKILL", pid)
	}
}

func TestQEMUHasItsOwnProcessGroup(t *testing.T) {
	c, pid := startRunner(t)

	defer func() { _ = c.Process.Kill(); _ = syscall.Kill(pid, syscall.SIGKILL); _ = c.Wait() }()

	pg, err := syscall.Getpgid(pid)
	if err != nil || pg != pid || pg == syscall.Getpgrp() {
		t.Fatalf("pgid %d (err %v) for pid %d", pg, err, pid)
	}
}
