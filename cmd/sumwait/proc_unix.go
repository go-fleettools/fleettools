//go:build unix

package main

import (
	"os/exec"
	"syscall"
)

// ownProcessGroup puts the go call (and the git, ssh or compiler processes it
// starts) in a group of its own, and makes the context's cancellation kill the
// whole group: the run's hard bound must not leave a child holding the pipes.
func ownProcessGroup(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	c.Cancel = func() error { return syscall.Kill(-c.Process.Pid, syscall.SIGKILL) }
}
