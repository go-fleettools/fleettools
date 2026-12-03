package hcli

import (
	"bytes"
	"testing"

	"github.com/go-hamadryad/hamadryad/cobra"
)

func cmd513d() *cobra.Command {
	c := New("x", "x", "")
	c.Flags().String("note", "", "")
	c.Flags().IntP("n", "n", 0, "")
	c.Flags().BoolP("v", "v", false, "")
	c.Flags().Bool("hook", false, "")
	c.Flags().Int("max-blocks", 2, "")
	c.RunE = func(*cobra.Command, []string) error { return FromStatus(2) }
	return c
}

func drive513d(args ...string) int {
	var o, e bytes.Buffer
	return Drive(cmd513d(), args, &o, &e)
}

// The value of --note is "--hook": pflag consumes it; not a hook run.
func TestReview513dNoteValueLooksLikeHook(t *testing.T) {
	if got := drive513d("--note", "--hook"); got != 2 {
		t.Fatalf("status %d, want 2", got)
	}
}

func TestReview513dHookSpellings(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want int
	}{
		{[]string{"--hook"}, 1},
		{[]string{"--hook=true"}, 1},
		{[]string{"-hook"}, 1},
		{[]string{"--hook=false"}, 2},
		{[]string{"--", "--hook"}, 2},
		{[]string{"--max-blocks", "3", "--hook"}, 1},
		{[]string{"-max-blocks", "3", "--hook"}, 1},
		{[]string{"-n", "3", "--hook"}, 1},
		{[]string{"-v", "--hook"}, 1},
		{[]string{"--hook", "--bogus"}, 1},
		{[]string{"--hook=yes"}, 1},
	} {
		if got := drive513d(tc.args...); got != tc.want {
			t.Errorf("%q: status %d, want %d", tc.args, got, tc.want)
		}
	}
}

// A shorthand cluster ending in a value flag: pflag reads -vn 3 as -v -n 3.
// hookArgs takes "3" as the first operand and stops: the usage error (here the
// RunE 2) under --hook leaks as 2.
func TestReview513dClusterThenHook(t *testing.T) {
	if got := drive513d("-vn", "3", "--hook"); got != 1 {
		t.Fatalf("status %d, want 1", got)
	}
}

// takesValue over shorthand clusters: only a cluster whose LAST letter is a
// value flag (all earlier ones switches) wants a separate value.
func TestTakesValueClusters(t *testing.T) {
	c := cmd513d()
	c.Flags().BoolP("w", "w", false, "")
	c.Flags().Lookup("w").NoOptDefVal = "true"
	c.Flags().StringP("opt", "o", "", "")
	for arg, want := range map[string]bool{
		"-vn":  true,  // -v -n 3
		"-vvn": true,  // two switches then a value flag
		"-nv":  false, // -n takes "v" as its value
		"-vv":  false, // switches only
		"-vz":  false, // z is unknown
		"-zn":  false, // an unknown letter ends the reading
		"-vo":  true,
		"-wn":  true, // a flag with NoOptDefVal is a switch
		"-nw":  false,
		"--vn": false, // a long name is never a cluster
		"--n":  true,
		"-v":   false,
		"-n":   true,
		"-vnv": false, // n consumes "v"
	} {
		if got := takesValue(c, arg); got != want {
			t.Errorf("takesValue(%q) = %v, want %v", arg, got, want)
		}
	}
}

// Panic under a hook flag is 1, outside 2.
func TestReview513dPanicStatus(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want int
	}{{nil, 2}, {[]string{"--hook"}, 1}, {[]string{"--hook=false"}, 2}} {
		c := cmd513d()
		c.RunE = func(*cobra.Command, []string) error { panic("boom") }
		var o, e bytes.Buffer
		if got := Drive(c, tc.args, &o, &e); got != tc.want {
			t.Errorf("%q: status %d, want %d", tc.args, got, tc.want)
		}
	}
}
