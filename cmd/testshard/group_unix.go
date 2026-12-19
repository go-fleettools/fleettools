//go:build unix

package main

import (
	"os/exec"
	"syscall"
)

// ownGroup puts the process in its own process group and makes cancellation
// kill the whole group: an emulator wrapper's children die with it, instead of
// running on after testshard has given up.
func ownGroup(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	c.Cancel = func() error {
		if err := syscall.Kill(-c.Process.Pid, syscall.SIGKILL); err != nil {
			return c.Process.Kill()
		}
		return nil
	}
}
