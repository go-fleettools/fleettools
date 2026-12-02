package main

import (
	"strings"
	"testing"

	cli "github.com/go-fleettools/fleettools/internal/hcli"
)

// A Stop hook that exits 2 BLOCKS the reply: an invocation error must exit 1.
func TestInvocationErrorsNeverExitTwo(t *testing.T) {
	for name, args := range map[string][]string{
		"no flags":     nil,
		"unknown flag": {"--bogus"},
	} {
		var out, errb strings.Builder
		if code := cli.StopHookStatus(cli.Drive(RootCmd(), args, &out, &errb)); code == 2 {
			t.Errorf("%s: exit 2 (stderr %q)", name, errb.String())
		}
	}
}
