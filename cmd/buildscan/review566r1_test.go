package main

import (
	"bytes"
	"strings"
	"testing"
)

// Round 1 of the reviews of #566 at 42dca28 (opus and security): each witness
// asserts what the PR body promises, and was red before the change to fail closed.

// Opus W1 / D1: the broken package is a dependency whose directory name is not its
// import path's last element (a `replace` to ./third, or any module-cache
// dependency); package q imports it and is never compiled, so a new type error in
// q must not be filed as inherited.
func TestReview566R1OpusAnImporterOfABrokenDependencyIsNotSeen(t *testing.T) {
	dir := newClone(t, true)
	write(t, dir, "go.mod", "module example.test\n\ngo 1.27\n\nrequire example.test/dep v0.0.0\n\nreplace example.test/dep => ./third\n")
	write(t, dir, "third/go.mod", "module example.test/dep\n\ngo 1.27\n")
	write(t, dir, "third/d.go", "package dep\n\nvar V int = \"x\"\n")
	write(t, dir, "q/q.go", "package q\n\nimport \"example.test/dep\"\n\nvar X = dep.V\n")
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "base")
	git(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
	commit(t, dir, "q/q_linux.go", "package q\n\nvar w string = 1\n")
	msg := vetRun(t, dir)
	if strings.Contains(msg, "inherited from base") {
		t.Fatalf("a new type error in q, which imports the broken dependency, was filed as inherited: %q", msg)
	}
}

// Opus W2 / D2: a change to a package d that does not import the broken one, but
// that an unvetted importer q depends on, breaks q; q is never compiled.
func TestReview566R1OpusAChangedDependencyOfAnUnvettedImporterIsNotSeen(t *testing.T) {
	dir := newClone(t, true)
	write(t, dir, "b/b.go", "package b\n\nvar V int = \"x\"\n")
	write(t, dir, "d/d.go", "package d\n\nfunc F() int { return 1 }\n")
	write(t, dir, "q/q.go", "package q\n\nimport (\n\t\"example.test/b\"\n\t\"example.test/d\"\n)\n\nvar X = b.V + d.F()\n")
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "base")
	git(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
	commit(t, dir, "d/d.go", "package d\n\nfunc G() int { return 1 }\n")
	msg := vetRun(t, dir)
	if strings.Contains(msg, "inherited from base") {
		t.Fatalf("q no longer compiles against the changed d, and the diff was filed as inherited: %q", msg)
	}
}

// Security W1 / S5: a `//line` directive names the file vet prints; a new error in
// a package the base's broken package imports must not be printed under the base
// finding's name and be taken for it.
func TestReview566R1SecANewErrorPrintedUnderTheBaseFindingsNameIsRefused(t *testing.T) {
	for _, directive := range []string{"//line ../bad.go:5:13", "//line bad.go:5:13"} {
		t.Run(directive, func(t *testing.T) {
			dir := newClone(t, true)
			commit(t, dir, "dep/d.go", "package dep\n")
			commit(t, dir, "bad.go", "package a\n\nimport _ \"example.test/dep\"\n\nvar v int = \"not an int\"\n")
			git(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
			commit(t, dir, "dep/d.go", "package dep\n\n"+directive+"\nvar v int = \"not an int\"\n")
			commit(t, dir, "other/o.go", "package other\n\nimport (\n\t\"fmt\"\n\n\t_ \"example.test/dep\"\n)\n\nfunc F() { fmt.Printf(\"%d\\n\", \"not a number\") }\n")
			if msg := vetRun(t, dir); strings.Contains(msg, "recorded a vet pass") {
				t.Fatalf("a new type error in dep (and a printf finding behind it) was filed as inherited: %q", msg)
			}
		})
	}
}

// Security W2 / S6: a file under a tool tag (amd64.v1) is in no build for go/build
// without ToolTags, yet it is part of the package the base breaks.
func TestReview566R1SecAFileUnderAToolTagIsStillAChangeOfItsPackage(t *testing.T) {
	dir := baseWithFinding(t)
	commit(t, dir, "zz.go", "//go:build amd64.v1 || arm64.v8.0\n\npackage a\n\nimport \"fmt\"\n\nfunc F() { fmt.Printf(\"%d\\n\", \"not a number\") }\n")
	if msg := vetRun(t, dir); strings.Contains(msg, "recorded a vet pass") {
		t.Fatalf("a new file of the package the base breaks, hidden behind the inherited error, was not seen as a change: %q", msg)
	}
}

// Security W2 control: the same file without the constraint is refused.
func TestReview566R1SecControlTheSameFileWithoutTheTagIsRefused(t *testing.T) {
	dir := baseWithFinding(t)
	commit(t, dir, "zz.go", "package a\n\nimport \"fmt\"\n\nfunc F() { fmt.Printf(\"%d\\n\", \"not a number\") }\n")
	if msg := vetRun(t, dir); strings.Contains(msg, "recorded a vet pass") {
		t.Fatalf("control: %q", msg)
	}
}

// Security W3 / S7: a forged analyser finding printed under the base's file name
// (latent: go 1.27.5 prints analyser findings with no header, which is never
// inherited; this pins that).
func TestReview566R1SecAMovedAnalyserFindingIsNotTheBases(t *testing.T) {
	for _, directive := range []string{"//line ../a.go:9:1", "//line a.go:9:1", "/*line a.go:9:1*/"} {
		t.Run(directive, func(t *testing.T) {
			dir := newClone(t, true)
			commit(t, dir, "dep/d.go", "package dep\n\nvar X = \"s\"\n")
			commit(t, dir, "a.go", "package a\n\nimport (\n\t\"fmt\"\n\n\t\"example.test/dep\"\n)\n\nfunc P() { fmt.Printf(\"%d\\n\", dep.X) }\n")
			git(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
			commit(t, dir, "dep/d.go", "package dep\n\nvar X = 1\n")
			commit(t, dir, "b/b.go", "package b\n\nimport \"fmt\"\n\nvar dep = struct{ X string }{\"s\"}\n\n"+directive+"\nfunc P() { fmt.Printf(\"%d\\n\", dep.X) }\n")
			var so, se bytes.Buffer
			run([]string{"--dir", dir, "--vet"}, &so, &se)
			if strings.Contains(se.String(), "recorded a vet pass") {
				t.Fatalf("a finding added in package b was filed as the base's: %q", se.String())
			}
		})
	}
}
