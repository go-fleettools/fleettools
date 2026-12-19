//go:build !unix

package main

import (
	"os"
	"os/exec"
	"syscall"
)

// stopSignals are the signals that stop the run.
func stopSignals() []os.Signal { return []os.Signal{os.Interrupt, syscall.SIGTERM} }

// ownGroup does nothing where there are no process groups: cancellation kills
// the process itself, as exec.CommandContext does.
func ownGroup(*exec.Cmd) {}
