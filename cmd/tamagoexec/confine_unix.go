//go:build unix

package main

import (
	"os/exec"
	"syscall"
)

// confine puts QEMU in its own process group, so that the whole group can be
// killed, and, where the system can, has it killed when the runner dies.
func confine(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	pdeathsig(c.SysProcAttr)
}

// killProc kills QEMU and whatever it started.
func killProc(c *exec.Cmd) error {
	return syscall.Kill(-c.Process.Pid, syscall.SIGKILL)
}
