package main

import (
	"bytes"
	"testing"

	cli "github.com/go-fleettools/fleettools/internal/hcli"
)

// A usage error under --hook must not be status 2, which a Stop hook reads as
// BLOCK (the equivalent of review 491i's TestRVi_HookUsageErrorExit2).
func TestHookUsageErrorIsNotBlock(t *testing.T) {
	for _, args := range [][]string{
		{"--hook", "--no-such-flag"},
		{"--agent-hook", "--no-such-flag"},
	} {
		var o, e bytes.Buffer
		if c := cli.Drive(RootCmd(), args, &o, &e); c == 2 {
			t.Errorf("%v exits 2 (BLOCK): %s", args, e.String())
		}
	}
}
