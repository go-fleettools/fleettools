package hcli

import (
	"bytes"
	"os"
	"testing"

	"github.com/go-hamadryad/hamadryad/cobra"
)

func TestStopHookStatusNeverBlocks(t *testing.T) {
	for in, want := range map[int]int{0: 0, 1: 1, 2: 1, 3: 3} {
		if got := StopHookStatus(in); got != want {
			t.Errorf("StopHookStatus(%d) = %d, want %d", in, got, want)
		}
	}
}

func TestRunStopHookMapsAnUnanswerableToOne(t *testing.T) {
	oldArgs, oldExit := os.Args, OsExit
	t.Cleanup(func() { os.Args, OsExit = oldArgs, oldExit })
	for args, want := range map[string]int{"--bogus": 1, "unanswerable": 1, "found": 1} {
		os.Args = []string{"x", args}
		exited := -1
		OsExit = func(c int) { exited = c }
		c := New("x", "x", "x")
		c.RunE = func(cmd *cobra.Command, a []string) error {
			if len(a) == 1 && a[0] == "found" {
				return Found("f")
			}
			return Unanswerable("u")
		}
		var errb bytes.Buffer
		c.SetErr(&errb)
		RunStopHook(c)
		if exited != want {
			t.Errorf("%s: exit %d, want %d", args, exited, want)
		}
	}
	os.Args = []string{"x"}
	exited := -1
	OsExit = func(c int) { exited = c }
	ok := New("x", "x", "x")
	ok.RunE = func(*cobra.Command, []string) error { return nil }
	RunStopHook(ok)
	if exited != -1 {
		t.Errorf("a success exited %d", exited)
	}
}
