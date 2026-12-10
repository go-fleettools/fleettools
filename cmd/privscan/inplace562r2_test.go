package main

import (
	"errors"
	"testing"
)

// stepFile fails exactly the steps it is told to, and records what ran.
type stepFile struct {
	failTruncate, failWrite, failSync bool
	calls                             []string
}

var errStep = errors.New("step failed")

func (s *stepFile) Truncate(int64) error {
	s.calls = append(s.calls, "truncate")
	if s.failTruncate {
		return errStep
	}
	return nil
}

func (s *stepFile) WriteAt(p []byte, _ int64) (int, error) {
	s.calls = append(s.calls, "write")
	if s.failWrite {
		return 0, errStep
	}
	return len(p), nil
}

func (s *stepFile) Sync() error {
	s.calls = append(s.calls, "sync")
	if s.failSync {
		return errStep
	}
	return nil
}

// Each step's failure is returned and stops the later steps: a failed
// truncate must not be followed by a write over a file in an unknown state.
func TestWriteInPlaceStopsAtTheFirstFailedStep(t *testing.T) {
	cases := []struct {
		name  string
		f     stepFile
		calls string
	}{
		{"truncate", stepFile{failTruncate: true}, "truncate"},
		{"write", stepFile{failWrite: true}, "truncate,write"},
		{"sync", stepFile{failSync: true}, "truncate,write,sync"},
		{"none", stepFile{}, "truncate,write,sync"},
	}
	for _, c := range cases {
		f := c.f
		err := writeInPlace(&f, []byte("x"))
		if (c.name != "none") != (err != nil) {
			t.Errorf("%s: err = %v", c.name, err)
		}
		if c.name != "none" && !errors.Is(err, errStep) {
			t.Errorf("%s: err = %v, want the step's own error", c.name, err)
		}
		got := ""
		for i, s := range f.calls {
			if i > 0 {
				got += ","
			}
			got += s
		}
		if got != c.calls {
			t.Errorf("%s: steps run = %q, want %q", c.name, got, c.calls)
		}
	}
}
