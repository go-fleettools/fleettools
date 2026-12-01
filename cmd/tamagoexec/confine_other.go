//go:build unix && !linux

package main

import "syscall"

// pdeathsig: only Linux can have a child killed with its parent.
func pdeathsig(*syscall.SysProcAttr) {}
