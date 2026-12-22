package main

import (
	"io"
	"os"
	"path/filepath"
	"testing"
)

// The size read from fstat can be stale: a file that grows between the fstat and
// the read gives more bytes than it said. The second bound, on what was read, is
// the one that refuses it, and exactly maxInput bytes stay accepted.
func TestReadBoundedRefusesAFileThatGrewAfterTheStat(t *testing.T) {
	p := filepath.Join(t.TempDir(), "small")
	if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := readAll
	t.Cleanup(func() { readAll = old })

	readAll = func(io.Reader) ([]byte, error) { return make([]byte, maxInput+1), nil }
	if _, err := readBounded(p); err == nil {
		t.Error("maxInput+1 bytes read after a small stat were accepted")
	}

	readAll = func(io.Reader) ([]byte, error) { return make([]byte, maxInput), nil }
	if b, err := readBounded(p); err != nil || len(b) != maxInput {
		t.Errorf("exactly maxInput bytes: len=%d err=%v, want accepted", len(b), err)
	}
}
