//go:build !windows

package main

import (
	"os/exec"
	"syscall"
)

// ownGroup puts the command in a process group of its own and makes the
// context's cancellation (a timeout, or SIGINT/SIGTERM to the tool) kill that
// group. Limit: a descendant that starts its own session (setsid) or group
// leaves it and is NOT killed; no portable call reaches such a process.
func ownGroup(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	c.Cancel = func() error {
		return syscall.Kill(-c.Process.Pid, syscall.SIGKILL)
	}
}

// killGroup kills what the binary left behind in its process group once it has
// exited; ownGroup made the group, so -pid names exactly the binary's children.
//
// The leader has been reaped by Wait before this runs, so its PID could in
// theory be reused by an unrelated group leader before the kill: a window of a
// few microseconds, documented in --help, not closed (signalling before the
// reap would miss a child that outlives the leader's exit).
func killGroup(c *exec.Cmd) {
	if c.Process != nil {
		_ = syscall.Kill(-c.Process.Pid, syscall.SIGKILL)
	}
}
