package hcli_test

import (
	"bytes"
	"testing"

	cli "github.com/go-fleettools/fleettools/internal/hcli"
	"github.com/go-hamadryad/hamadryad/cobra"
)

func hookCmd() *cobra.Command {
	c := cli.New("hk", "short", "long")
	c.Flags().Bool("hook", false, "hook mode")
	c.Flags().Bool("agent-hook", false, "agent hook mode")
	c.Flags().Bool("pretool", false, "pretool mode")
	c.RunE = func(*cobra.Command, []string) error { return nil }
	return c
}

// After "--" every word is a positional argument: "--hook" there is not a hook
// flag, so the usage error stays the plain status 2.
func TestDriveHookAfterDoubleDashIsPositional(t *testing.T) {
	c := hookCmd()
	c.Args = cobra.NoArgs
	var o, e bytes.Buffer
	if got := cli.Drive(c, []string{"--", "--hook"}, &o, &e); got != 2 {
		t.Errorf("status %d, want 2 (stderr %q)", got, e.String())
	}
}

// A usage error under a hook flag is status 1 (a hook reads 2 as BLOCK); the
// same error outside hook mode keeps the plain status 2.
func TestDriveHookUsageErrorStatus(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want int
	}{
		{"hook bad flag", []string{"--hook", "--no-such-flag"}, 1},
		{"hook after bad flag", []string{"--no-such-flag", "--hook"}, 1},
		{"single dash hook", []string{"-hook", "--no-such-flag"}, 1},
		{"hook=true", []string{"--hook=true", "--no-such-flag"}, 1},
		{"hook=yes unparseable", []string{"--hook=yes", "--no-such-flag"}, 1},
		{"agent-hook", []string{"--agent-hook", "--no-such-flag"}, 1},
		{"pretool", []string{"--pretool", "--no-such-flag"}, 1},
		{"hook bad value", []string{"--hook", "--pretool=zzz"}, 1},
		{"hook=false is plain", []string{"--hook=false", "--no-such-flag"}, 2},
		{"plain bad flag", []string{"--no-such-flag"}, 2},
		{"after --", []string{"--", "--hook"}, 0},
		{"clean hook", []string{"--hook"}, 0},
	} {
		var o, e bytes.Buffer
		if got := cli.Drive(hookCmd(), tc.args, &o, &e); got != tc.want {
			t.Errorf("%s: %v -> %d, want %d (stderr %q)", tc.name, tc.args, got, tc.want, e.String())
		}
	}
}
