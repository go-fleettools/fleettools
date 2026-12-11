//go:build !windows

package main

import (
	"os/exec"
	"syscall"
)

// ownGroup puts the command in a process group of its own and makes the
// context's cancellation kill the whole group: a binary that forks and then
// hangs must not leave its children running after the timeout.
func ownGroup(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	c.Cancel = func() error {
		return syscall.Kill(-c.Process.Pid, syscall.SIGKILL)
	}
}
