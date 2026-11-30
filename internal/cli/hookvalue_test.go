package cli

import (
	"bytes"
	"testing"

	"github.com/spf13/cobra"
)

// A flag's VALUE is not the first operand: `recur --memory DIR --hook` is a
// hook invocation (settings.json), and a usage error there must not be 2.
func TestDriveHookAfterValueFlagIsAHook(t *testing.T) {
	for _, args := range [][]string{
		{"--memory", "dir", "--hook", "--bogus"},
		{"-m", "dir", "--hook", "--bogus"},
		{"--memory=dir", "--hook", "--bogus"},
	} {
		c := New("x", "x", "")
		c.Flags().StringP("memory", "m", "", "")
		c.Flags().Bool("hook", false, "")
		c.RunE = func(*cobra.Command, []string) error { return nil }
		var o, e bytes.Buffer
		if got := Drive(c, args, &o, &e); got != 1 {
			t.Errorf("%v: status %d, want 1 (a hook's usage error); stderr %q", args, got, e.String())
		}
	}
}

// A panic under a hook flag is an allow (1), outside it unanswerable (2).
func TestDrivePanicUnderHookIsOne(t *testing.T) {
	c := New("x", "x", "")
	c.Flags().Bool("hook", false, "")
	c.RunE = func(*cobra.Command, []string) error { panic("boom") }
	var o, e bytes.Buffer
	if got := Drive(c, []string{"--hook"}, &o, &e); got != 1 {
		t.Fatalf("panic under --hook: status %d, want 1", got)
	}
}

func TestHookArgsPrecompactBare(t *testing.T) {
	if !HookArgs([]string{"--precompact"}) || HookArgs([]string{"--precompact=false"}) {
		t.Fatal("--precompact must be a hook flag, --precompact=false must not")
	}
}
