//go:build !unix

package main

import "os/exec"

// ownGroup does nothing where there are no process groups: cancellation kills
// the process itself, as exec.CommandContext does.
func ownGroup(*exec.Cmd) {}
