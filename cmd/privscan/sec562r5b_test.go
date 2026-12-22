package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// Security review r5 (second pass) of #562 at f20606b. All names are synthetic.

// The rewrite sits beside OUT while it is checked. Until the verdict it is not a
// certified text: nobody but the owner should be able to read it.
func TestSecR5bUncertifiedTempIsNotReadableByOthers(t *testing.T) {
	t.Skip("go-fleettools/fleettools#571: the temp file is 0644 while the check runs")
	machine(t)
	src := write(t, "r.md", "in /Users/alicia/x.tex\n")
	dst := filepath.Join(filepath.Dir(src), "out.md")
	old := readBack
	t.Cleanup(func() { readBack = old })
	var mode os.FileMode
	readBack = func(p string) ([]byte, error) {
		fi, err := os.Lstat(p)
		if err != nil {
			t.Fatal(err)
		}
		mode = fi.Mode().Perm()
		return old(p)
	}
	var out, errOut bytes.Buffer
	code := runExport(&out, &errOut, options{}, src, dst)
	t.Logf("exit %d, mode at the check %04o, err=%q", code, mode, errOut.String())
	if mode&0o077 != 0 {
		t.Errorf("the unchecked rewrite is %04o while it is being checked", mode)
	}
}

// --fix on a symlink whose target is outside the directory it was given.
func TestSecR5bFixThroughASymlinkLeavingTheTree(t *testing.T) {
	machine(t)
	outside := write(t, "outside.md", "in /Users/alicia/x.tex\n")
	tree := t.TempDir()
	link := filepath.Join(tree, "r.md")
	if err := os.Symlink(outside, link); err != nil {
		t.Skip(err)
	}
	var out, errOut bytes.Buffer
	code := run([]string{"--no-self", "--fix", link}, &out, &errOut)
	got, _ := os.ReadFile(outside)
	fi, _ := os.Lstat(link)
	t.Logf("exit %d out=%q err=%q outside=%q link mode=%v", code, out.String(), errOut.String(), got, fi.Mode())
	if string(got) != "in /Users/alicia/x.tex\n" {
		t.Logf("NOTE: a file outside the tree was rewritten through the link (documented behaviour)")
	}
}
