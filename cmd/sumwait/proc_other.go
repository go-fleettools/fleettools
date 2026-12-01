//go:build !unix

package main

import "os/exec"

// ownProcessGroup is the default on this platform: the context kills the go
// process, and WaitDelay bounds the wait for pipes a grandchild still holds.
func ownProcessGroup(*exec.Cmd) {}
