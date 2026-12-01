//go:build !unix

package main

import "os/exec"

// confine: there are no process groups to use here.
func confine(*exec.Cmd) {}

// killProc kills QEMU.
func killProc(c *exec.Cmd) error {
	return c.Process.Kill()
}
