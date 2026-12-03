package main

import (
	"strings"
	"testing"
)

// Round 17: no split at all. A per-item loop in a fresh package d beside an
// unparsable file the go tool does not build on any CI platform.
func TestUnparsableConstrainedFileDoesNotHideAPackage(t *testing.T) {
	loop := readTestdata(t, "loop/loop.go")
	for _, tag := range []string{"tools", "plan9", "!linux && !darwin && !windows", "go1.99"} {
		repo := repoWith(t, map[string]string{"a/keep.go": "package a\n\nfunc Keep() {}\n"})
		r7git(t, repo, "update-ref", "refs/remotes/origin/main", "HEAD")
		if err := writeFile(repo, "d/loop.go", loop); err != nil {
			t.Fatal(err)
		}
		if err := writeFile(repo, "d/x.go", "//go:build "+tag+"\n\npackage loop\n\nfunc (\n"); err != nil {
			t.Fatal(err)
		}
		r6commit(t, repo, "per-item loop + unparsable constrained file")
		_, out, e := hookRun(t, repo, "gitpush origin HEAD")
		if !strings.Contains(out, `"deny"`) {
			t.Errorf("tag %q: allowed\nout=%q\n%.600s", tag, out, e)
		}
	}
}

// A mixed-polarity constraint that IS built (darwin && !ios on macOS) is skipped.
func TestMixedPolarityConstraintIsStillJudged(t *testing.T) {
	for _, tag := range []string{"darwin && !ios", "linux && !cgo", "unix && !windows"} {
		if neverBuilt([]byte("//go:build " + tag + "\n\npackage a\n")) {
			t.Errorf("%q: neverBuilt=true, but the go tool builds it", tag)
		}
	}
	loop := readTestdata(t, "loop/loop.go")
	repo := repoWith(t, map[string]string{"a/keep.go": "package a\n\nfunc Keep() {}\n"})
	r7git(t, repo, "update-ref", "refs/remotes/origin/main", "HEAD")
	if err := writeFile(repo, "d/loop.go", "//go:build darwin && !ios\n\n"+loop); err != nil {
		t.Fatal(err)
	}
	r6commit(t, repo, "per-item loop in a darwin && !ios file")
	if _, out, e := hookRun(t, repo, "gitpush origin HEAD"); !strings.Contains(out, `"deny"`) {
		t.Errorf("darwin && !ios loop allowed\nout=%q\n%.600s", out, e)
	}
}

// Control: the same loop without the extra file is denied.
func TestPerItemLoopControlIsDenied(t *testing.T) {
	loop := readTestdata(t, "loop/loop.go")
	repo := repoWith(t, map[string]string{"a/keep.go": "package a\n\nfunc Keep() {}\n"})
	r7git(t, repo, "update-ref", "refs/remotes/origin/main", "HEAD")
	if err := writeFile(repo, "d/loop.go", loop); err != nil {
		t.Fatal(err)
	}
	r6commit(t, repo, "per-item loop")
	if _, out, e := hookRun(t, repo, "gitpush origin HEAD"); !strings.Contains(out, `"deny"`) {
		t.Errorf("control allowed\nout=%q\n%.600s", out, e)
	}
}
