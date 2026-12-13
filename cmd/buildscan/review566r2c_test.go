package main

import (
	"path/filepath"
	"testing"
)

// A submodule (mode 160000) added by the diff is a path its name does not
// describe: touchedBy refuses it by mode, whatever the name (S10). No symlink is
// tracked, so hasSymlink does not hold this.
func TestTouchedByAGitlinkIsTouched(t *testing.T) {
	if !touchCase(t, func(d string) {
		// A nested repository, which `git add -A` records as a gitlink.
		sub := filepath.Join(d, "gl.md")
		git(t, d, "init", "-q", sub)
		git(t, sub, "commit", "-q", "--allow-empty", "-m", "s")
	}) {
		t.Fatal("a gitlink named like prose was judged by its name")
	}
}

// A tree that cannot be listed is a tree that may hold a symlink.
func TestHasSymlinkOfATreeThatCannotBeListedSaysYes(t *testing.T) {
	dir := newClone(t, false)
	if !hasSymlink(dir, "0123456789012345678901234567890123456789") {
		t.Fatal("an unreadable tree was said to hold no symlink")
	}
	if hasSymlink(dir, "HEAD") {
		t.Fatal("a tree with no symlink was said to hold one")
	}
}
