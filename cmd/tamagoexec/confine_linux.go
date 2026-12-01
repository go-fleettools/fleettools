//go:build linux

package main

import "syscall"

// pdeathsig has the kernel kill QEMU when the runner's thread dies, even by
// SIGKILL, which no handler can catch.
func pdeathsig(a *syscall.SysProcAttr) {
	a.Pdeathsig = syscall.SIGKILL
}
