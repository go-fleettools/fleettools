//go:build windows

package main

import "os/exec"

// ownGroup does nothing on windows: exec's own cancellation kills the process.
func ownGroup(*exec.Cmd) {}

// killGroup does nothing on windows: no process group was made, so a child the
// binary left behind keeps running (documented in the help).
func killGroup(*exec.Cmd) {}
