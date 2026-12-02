package hcli

import (
	"bytes"
	"testing"

	"github.com/go-hamadryad/hamadryad/cobra"
)

// A panic outside any hook is a question that could not be put: status 2
// (Unanswerable), never 1, which priorart/declines/paritycheck read as a FINDING.
func TestReview513cPanicOutsideHookIsUnanswerable(t *testing.T) {
	c := New("x", "x", "")
	c.RunE = func(*cobra.Command, []string) error { panic("boom") }
	var o, e bytes.Buffer
	if got := Drive(c, []string{}, &o, &e); got != 2 {
		t.Fatalf("panic outside a hook: status %d, want 2 (unanswerable); stderr %q", got, e.String())
	}
}

// Flags stop at the first operand (SetInterspersed(false)): a --hook among the
// OPERANDS of brief is the child's, not this command's, and the child's 2
// must be passed through unchanged.
func TestReview513cHookArgsStopsAtFirstOperand(t *testing.T) {
	if hookArgs(nil, []string{"-n", "5", "quotaclaim", "--hook"}) {
		t.Fatal("HookArgs read an operand's --hook as this command's flag")
	}
	c := New("brief", "x", "")
	c.Flags().Int("n", 0, "")
	c.RunE = func(*cobra.Command, []string) error { return FromStatus(2) }
	var o, e bytes.Buffer
	if got := Drive(c, []string{"-n", "5", "child", "--hook"}, &o, &e); got != 2 {
		t.Fatalf("brief relaying the child's 2: status %d, want 2", got)
	}
}

// ctxgate --precompact is a hook flag too; a flag error there must not be 2.
func TestReview513cPrecompactIsAHookFlag(t *testing.T) {
	if !hookArgs(nil, []string{"--precompact", "--bogus"}) {
		t.Fatal("--precompact not recognised as a hook invocation")
	}
}
