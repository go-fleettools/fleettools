//go:build unix

package main

import (
	"os"
	"os/exec"
	"syscall"
)

// stopSignals are the signals that stop the run. SIGHUP (the terminal closes)
// and SIGQUIT (Ctrl-backslash) are included because each process runs in its
// own group, out of the terminal's foreground group: without them a shard and
// its children would outlive testshard.
func stopSignals() []os.Signal {
	return []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT}
}

// ownGroup puts the process in its own process group and makes cancellation
// kill the whole group: an emulator wrapper's children die with it, instead of
// running on after testshard has given up.
func ownGroup(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	c.Cancel = func() error { return syscall.Kill(-c.Process.Pid, syscall.SIGKILL) }
}
