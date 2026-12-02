package hcli

import (
	"bytes"
	"testing"

	"github.com/go-hamadryad/hamadryad/cobra"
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

func TestTakesValue(t *testing.T) {
	c := New("x", "x", "")
	c.Flags().StringP("memory", "m", "", "")
	c.Flags().String("n", "", "")
	c.Flags().Bool("hook", false, "")
	for _, tc := range []struct {
		c    *cobra.Command
		arg  string
		want bool
	}{
		{nil, "--memory", false},
		{c, "--memory=x", false},
		{c, "--memory", true},
		{c, "-m", true},
		{c, "--n", true}, // a one-letter LONG flag is not a shorthand lookup
		{c, "--hook", false},
		{c, "--nosuch", false},
		{c, "-z", false},
	} {
		if got := takesValue(tc.c, tc.arg); got != tc.want {
			t.Errorf("takesValue(%v, %q) = %v, want %v", tc.c != nil, tc.arg, got, tc.want)
		}
	}
	// the one-letter long flag's value is not the first operand
	d := New("x", "x", "")
	d.Flags().String("n", "", "")
	d.Flags().Bool("hook", false, "")
	d.RunE = func(*cobra.Command, []string) error { return nil }
	var o, e bytes.Buffer
	if got := Drive(d, []string{"--n", "5", "--hook", "--bogus"}, &o, &e); got != 1 {
		t.Errorf("--n 5 --hook --bogus: status %d, want 1", got)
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
	if !hookArgs(nil, []string{"--precompact"}) || hookArgs(nil, []string{"--precompact=false"}) {
		t.Fatal("--precompact must be a hook flag, --precompact=false must not")
	}
}
