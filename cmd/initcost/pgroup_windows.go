//go:build windows

package main

import "os/exec"

// ownGroup does nothing on windows: exec's own cancellation kills the process.
func ownGroup(*exec.Cmd) {}
