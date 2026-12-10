package main

import (
	"strings"
	"testing"
)

// Review of #566: each test asserts what the gate SHOULD do; each fails at 7adbae1.

// D1: the base's type error in package a stops vet's analysers on package a, so an
// analyser finding the diff adds to package a is never printed: the cur output is
// the base's, and the finding is filed as inherited.
func TestReview566AnAnalyserFindingBehindAnInheritedTypeErrorIsRefused(t *testing.T) {
	dir := baseWithFinding(t)
	commit(t, dir, "p.go", "package a\n\nimport \"fmt\"\n\nfunc F() { fmt.Printf(\"%d\\n\", \"not a number\") }\n")
	if msg := vetRun(t, dir); strings.Contains(msg, "recorded a vet pass") {
		t.Fatalf("a new printf finding in a package the base breaks was recorded as a pass: %q", msg)
	}
}

// D1b: a second type error in the same package, another file.
func TestReview566ASecondTypeErrorInTheSamePackageIsRefused(t *testing.T) {
	dir := baseWithFinding(t)
	commit(t, dir, "worse.go", "package a\n\nvar w string = 1\n")
	if msg := vetRun(t, dir); strings.Contains(msg, "recorded a vet pass") {
		t.Fatalf("a new type error in a package the base breaks was recorded as a pass: %q", msg)
	}
}

// D2: a package that imports the broken one is never compiled, so its own new
// error is hidden behind the inherited one.
func TestReview566ANewErrorInADependentPackageIsRefused(t *testing.T) {
	dir := baseWithFinding(t)
	commit(t, dir, "sub/s.go", "package sub\n\nimport _ \"example.test\"\n\nvar w string = 1\n")
	if msg := vetRun(t, dir); strings.Contains(msg, "recorded a vet pass") {
		t.Fatalf("a new type error in a package importing the broken one was recorded as a pass: %q", msg)
	}
}

// D3: a package-load error in the base (an import no module provides) makes go
// vet stop before vetting ANY package of the module; an error added to an
// unrelated, independent package is then never seen.
func TestReview566ALoadErrorInTheBaseDoesNotVouchForTheWholeModule(t *testing.T) {
	dir := newClone(t, true)
	commit(t, dir, "m.go", "package a\n\nimport _ \"example.invalid/nope\"\n")
	git(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
	commit(t, dir, "indep/i.go", "package indep\n\nvar w string = 1\n")
	if msg := vetRun(t, dir); strings.Contains(msg, "recorded a vet pass") {
		t.Fatalf("an error in an independent package was hidden by an inherited load error: %q", msg)
	}
}

// D4 (usability, fails closed): a diff that only inserts a line above an
// inherited finding moves its line number, and the finding is charged to the diff.
func TestReview566ALineShiftAboveAnInheritedFindingStaysInherited(t *testing.T) {
	dir := baseWithFinding(t)
	commit(t, dir, "bad.go", "package a\n\n// a comment\nvar v int = \"not an int\"\n")
	if msg := vetRun(t, dir); !strings.Contains(msg, "recorded a vet pass") {
		t.Fatalf("an unchanged finding moved by one line was charged to the diff: %q", msg)
	}
}
