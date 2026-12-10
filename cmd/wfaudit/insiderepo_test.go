package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestInsideRepo(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "real"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{
		"in-link":  filepath.Join(dir, "real"),
		"out-link": outside,
		"dangling": filepath.Join(outside, "nope"),
	} {
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Skip(err)
		}
	}
	for p, wantErr := range map[string]bool{
		"real":     false,
		"missing":  false, // not created yet: fine
		"in-link":  false,
		"out-link": true,
		"dangling": true,
	} {
		err := insideRepo(dir, filepath.Join(dir, p))
		if (err != nil) != wantErr {
			t.Errorf("insideRepo(%s) = %v, want error %v", p, err, wantErr)
		}
	}
	// A sibling whose name starts with the repository's is not inside it.
	sib := dir + "-x"
	if err := os.MkdirAll(sib, 0o755); err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(sib)
	if err := os.Symlink(sib, filepath.Join(dir, "sib")); err != nil {
		t.Skip(err)
	}
	if err := insideRepo(dir, filepath.Join(dir, "sib")); err == nil {
		t.Error("a sibling directory sharing the name prefix was accepted")
	}
}
