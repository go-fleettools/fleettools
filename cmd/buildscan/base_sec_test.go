package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Security review of #566. Each test states what a pass must NOT be recorded
// for; each is expected to FAIL on 7adbae1c.

// S1. A failure that does not come from the tree is identical on both sides by
// construction (here: no `go` on PATH, so nothing was compiled at all). It is not
// "inherited from the base": nothing was judged, and no pass may be recorded.
func TestSecAToolchainThatCannotRunIsNotInherited(t *testing.T) {
	dir := newClone(t, true)
	commit(t, dir, "x_windows.go", "package a\n\nvar v int = \"not an int\"\n")
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := os.Symlink(gitPath, filepath.Join(bin, "git")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin) // git, and no go
	msg := vetRun(t, dir)
	if strings.Contains(msg, "recorded a vet pass") {
		t.Fatalf("a tree no toolchain compiled was recorded as a pass: %q", msg)
	}
	if d := decide(pushOf(dir)); !d.deny {
		t.Fatalf("the push gate vouched for a tree nothing compiled: %+v", d)
	}
}

// S2. The base is vetted under the configurations HEAD's workflows declare. A
// diff that ADDS a lane the code never compiled under adds that red lane; the
// base's own CI never asked for it, so it is not the base's finding.
func TestSecALaneTheDiffAddsIsNotChargedToTheBase(t *testing.T) {
	dir := newClone(t, true) // base CI: go vet ./... on linux only
	commit(t, dir, "w_windows.go", "package a\n\nvar v int = \"not an int\"\n")
	git(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
	if msg := vetRun(t, dir); strings.Contains(msg, "inherited") {
		t.Fatalf("setup: the base is red under its own CI: %q", msg)
	}
	commit(t, dir, ".github/workflows/ci.yml", ciYML+"      - run: GOOS=windows go vet ./...\n")
	commit(t, dir, "y_windows.go", "package a\n")
	msg := vetRun(t, dir)
	if strings.Contains(msg, "recorded a vet pass") {
		t.Fatalf("a lane the diff added, red from its first run, was recorded as a pass: %q", msg)
	}
}

// S3. vet prints a package's FIRST type error only, so a second error the diff
// adds to a package the base already breaks prints the same output. "Same
// output" is then "not judged", never "nothing added".
func TestSecASecondErrorBehindAnInheritedOneIsNotAPass(t *testing.T) {
	dir := baseWithFinding(t) // bad.go, package a
	commit(t, dir, "worse_windows.go", "package a\n\nvar w string = 1\n")
	commit(t, dir, "worse.go", "package a\n\nvar w2 string = 1\n")
	msg := vetRun(t, dir)
	if strings.Contains(msg, "recorded a vet pass") {
		t.Fatalf("an added error hidden behind an inherited one was recorded as a pass: %q", msg)
	}
	if d := decide(pushOf(dir)); !d.deny {
		t.Fatalf("the push gate vouched: %+v", d)
	}
}

// S4. A record is keyed by the tree alone. One written because a finding was
// inherited from base B1 still vouches when the same tree is pushed on a base
// that no longer has the finding (a revert of the fix): there the diff ADDS it.
func TestSecARecordOfInheritedFindingsDoesNotVouchOnAnotherBase(t *testing.T) {
	const badPlatform = "//go:build !js\n\npackage a\n\nvar v int = \"not an int\"\n"
	dir := newClone(t, true)
	commit(t, dir, "badc.go", badPlatform)
	git(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
	commit(t, dir, "x_windows.go", "package a\n")
	if msg := vetRun(t, dir); !strings.Contains(msg, "recorded a vet pass") {
		t.Fatalf("setup: no inherited pass: %q", msg)
	}
	tree := git(t, dir, "rev-parse", "HEAD^{tree}")
	// The default branch fixes the finding...
	git(t, dir, "rm", "-q", "badc.go")
	git(t, dir, "commit", "-q", "-m", "fix")
	git(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
	// ...and the push brings it back: same tree as the one recorded.
	commit(t, dir, "badc.go", badPlatform)
	if got := git(t, dir, "rev-parse", "HEAD^{tree}"); got != tree {
		t.Fatalf("setup: tree %s, want %s", got, tree)
	}
	if d := decide(pushOf(dir)); !d.deny {
		t.Fatalf("a push that re-adds a finding its base does not have was vouched for by a record made on another base: %+v", d)
	}
}
