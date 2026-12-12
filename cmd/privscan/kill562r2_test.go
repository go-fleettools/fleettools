package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A file with two links is rewritten in place: both names show the fixed text,
// the inode is the same, and the permissions are kept.
func TestFixInPlaceKeepsTheInodeOfALinkedFile(t *testing.T) {
	machine(t)
	p := write(t, "a.md", "measured on /Users/alicia/Documents/x.tex\n")
	q := filepath.Join(filepath.Dir(p), "b.md")
	if err := os.Link(p, q); err != nil {
		t.Skip("no hard links here:", err)
	}
	before, _ := os.Stat(p)
	var out, errOut bytes.Buffer
	if code := run([]string{"--no-self", "--fix", p}, &out, &errOut); code != 1 {
		t.Fatalf("exit %d:\n%s%s", code, out.String(), errOut.String())
	}
	after, _ := os.Stat(p)
	if !os.SameFile(before, after) {
		t.Error("a linked file was replaced by rename")
	}
	for _, f := range []string{p, q} {
		if got, _ := os.ReadFile(f); strings.Contains(string(got), "alicia") {
			t.Errorf("%s still holds the account:\n%s", f, got)
		}
	}
}

// A file with ONE link is still replaced atomically (a new inode).
func TestFixReplacesAnUnlinkedFileByRename(t *testing.T) {
	machine(t)
	p := write(t, "a.md", "measured on /Users/alicia/Documents/x.tex\n")
	before, _ := os.Stat(p)
	var out, errOut bytes.Buffer
	if code := run([]string{"--no-self", "--fix", p}, &out, &errOut); code != 1 {
		t.Fatalf("exit %d:\n%s%s", code, out.String(), errOut.String())
	}
	after, _ := os.Stat(p)
	if os.SameFile(before, after) {
		t.Error("an unlinked file was rewritten in place")
	}
}

func TestLinkCountOfAFreshFileIsOne(t *testing.T) {
	p := write(t, "a.md", "x\n")
	fi, _ := os.Stat(p)
	if n := linkCount(fi); n != 1 {
		t.Errorf("linkCount = %d", n)
	}
	q := filepath.Join(filepath.Dir(p), "b.md")
	if os.Link(p, q) != nil {
		t.Skip("no hard links")
	}
	fi, _ = os.Stat(p)
	if n := linkCount(fi); n != 2 {
		t.Errorf("linkCount = %d", n)
	}
}

func TestWriteInPlaceFailsOnAReadOnlyHandle(t *testing.T) {
	p := write(t, "a.md", "x\n")
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := writeInPlace(f, []byte("y")); err == nil {
		t.Error("a read-only handle was written")
	}
	g, _ := os.OpenFile(p, os.O_WRONLY, 0)
	g.Close()
	if err := writeInPlace(g, []byte("y")); err == nil {
		t.Error("a closed handle was written")
	}
}
