package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestTestdataRootRefusals(t *testing.T) {
	// a symlink to a directory
	e := newEnv(t, behaviour{})
	real := filepath.Join(e.dir, "real")
	_ = os.MkdirAll(real, 0o755)
	_ = os.WriteFile(filepath.Join(real, "f"), []byte("x"), 0o644)

	if err := os.Symlink(real, e.opts.Testdata); err != nil {
		t.Skip("symlinks unavailable")
	}

	code, err, _, _ := runEnv(t, e)
	wantFail(t, code, err, ExDataErr, "not a directory")

	// a regular file
	e = newEnv(t, behaviour{})
	_ = os.WriteFile(e.opts.Testdata, []byte("x"), 0o644)

	code, err, _, _ = runEnv(t, e)
	wantFail(t, code, err, ExDataErr, "not a directory")

	// an Lstat error that is not "does not exist": a parent that cannot be searched
	e = newEnv(t, behaviour{})
	parent := filepath.Join(e.dir, "locked")
	_ = os.MkdirAll(filepath.Join(parent, "td"), 0o755)
	e.opts.Testdata = filepath.Join(parent, "td")

	if err := os.Chmod(parent, 0); err == nil {
		defer os.Chmod(parent, 0o755)

		if _, serr := os.Lstat(e.opts.Testdata); serr != nil && !os.IsNotExist(serr) {
			code, err, _, _ = runEnv(t, e)
			wantFail(t, code, err, ExDataErr, "testdata")
		}
	}

	// an absent directory stays fine
	e = newEnv(t, behaviour{})

	code, err, _, _ = runEnv(t, e)
	if err != nil || code != 0 {
		t.Fatalf("absent testdata: %d %v", code, err)
	}
}
