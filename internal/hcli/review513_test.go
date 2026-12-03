package hcli

import (
	"errors"
	"os"
	"os/exec"
	"testing"

	"github.com/go-hamadryad/hamadryad/cobra"
)

// Review of PR #513: RunStopHook maps a RETURNED status 2 to 1, but a panic in
// RunE (or anywhere under it) is not a returned status: the Go runtime exits 2
// itself, and a Stop hook reads 2 as BLOCK. statecheck, mergedcheck and
// replystamp have no recover() under --hook either; quotaclaim has one only
// under --hook.
func TestReview513PanicUnderRunStopHookExitsTwo(t *testing.T) {
	if os.Getenv("REVIEW513_CHILD") == "1" {
		c := New("x", "x", "")
		c.RunE = func(*cobra.Command, []string) error { panic("boom") }
		os.Args = []string{"x"}
		RunStopHook(c)
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestReview513PanicUnderRunStopHookExitsTwo$")
	cmd.Env = append(os.Environ(), "REVIEW513_CHILD=1")
	err := cmd.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() == 2 {
		t.Fatal("a panic under RunStopHook exits 2: a Stop hook BLOCKS every reply")
	}
}
