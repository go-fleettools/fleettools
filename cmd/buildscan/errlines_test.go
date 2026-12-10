package main

import (
	"errors"
	"testing"
)

// allErrLines keeps every complaint, newline-joined, and falls back to the
// error's own text when the output holds none: an empty line would make two
// unrelated failures compare equal against the base.
func TestAllErrLines(t *testing.T) {
	err := errors.New("exit status 2")
	cases := []struct {
		name, out, want string
	}{
		{"every complaint, headers and blanks dropped", "# pkg\n\n a.go:1: x \n# other\nb.go:2: y\n", "a.go:1: x\nb.go:2: y"},
		{"empty output falls back to the error", "", "exit status 2"},
		{"only headers falls back to the error", "# pkg\n  \n# pkg2\n", "exit status 2"},
	}
	for _, c := range cases {
		if got := allErrLines(c.out, err); got != c.want {
			t.Errorf("%s: allErrLines(%q) = %q, want %q", c.name, c.out, got, c.want)
		}
	}
}
