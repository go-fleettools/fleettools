// Copyright (c) the go-fleettools authors.
// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// gorootClone is a clone shaped like a Go toolchain fork: src/make.bash,
// src/cmd/dist, a VERSION file, bin/ ignored as upstream ignores it.
func gorootClone(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell shim")
	}
	dir := newClone(t, true)
	write(t, dir, "src/make.bash", "#!/bin/sh\n")
	write(t, dir, "src/cmd/dist/main.go", "package main\n")
	write(t, dir, "VERSION", "go1.27\n")
	write(t, dir, ".gitignore", "/bin/\n/called\n")
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "goroot")
	git(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
	return dir
}

// builtGo writes dir/bin/go: a shim that records GOROOT and its arguments in
// dir/called, so a test can tell it was the one run.
func builtGo(t *testing.T, dir string) string {
	t.Helper()
	script := "#!/bin/sh\necho \"GOROOT=$GOROOT $*\" >> '" + filepath.Join(dir, "called") + "'\nexit 0\n"
	p := filepath.Join(dir, "bin", "go")
	write(t, dir, "bin/go", script)
	if err := os.Chmod(p, 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// hostGoFails puts a `go` on PATH that fails every call: the host toolchain
// does not know the fork's GOOS/GOARCH.
func hostGoFails(t *testing.T) {
	t.Helper()
	bin := t.TempDir()
	write(t, bin, "go", "#!/bin/sh\necho 'unsupported GOOS/GOARCH pair tamago/s390x' >&2\nexit 2\n")
	if err := os.Chmod(filepath.Join(bin, "go"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestIsGoroot(t *testing.T) {
	d := t.TempDir()
	if isGoroot(d) {
		t.Fatal("an empty directory is not a GOROOT")
	}
	write(t, d, "src/make.bash", "")
	if isGoroot(d) {
		t.Fatal("src/make.bash alone is not a GOROOT")
	}
	write(t, d, "src/cmd/dist/main.go", "package main\n")
	if !isGoroot(d) {
		t.Fatal("src/make.bash plus src/cmd/dist is a GOROOT")
	}
}

func TestVetOfAGorootUsesItsOwnBinGo(t *testing.T) {
	dir := gorootClone(t)
	builtGo(t, dir)
	hostGoFails(t)
	var out, errOut bytes.Buffer
	run([]string{"--dir", dir, "--vet"}, &out, &errOut)
	called, err := os.ReadFile(filepath.Join(dir, "called"))
	if err != nil {
		t.Fatalf("the checkout's bin/go was never called: %v\n%s", err, errOut.String())
	}
	if !strings.Contains(string(called), "GOROOT="+dir+" ") {
		t.Errorf("bin/go ran without GOROOT=%s: %q", dir, called)
	}
	if !strings.Contains(errOut.String(), "GOROOT checkout: vetting with "+filepath.Join(dir, "bin", "go")) {
		t.Errorf("the run does not say which toolchain it used:\n%s", errOut.String())
	}
	if strings.Contains(out.String(), "does not compile") {
		t.Errorf("the vet failed although bin/go passes:\n%s", out.String())
	}
}

func TestVetOfAGorootWithoutBinGoIsRefusedLoudly(t *testing.T) {
	dir := gorootClone(t)
	hostGoFails(t)
	var out, errOut bytes.Buffer
	run([]string{"--dir", dir, "--vet", "--fail"}, &out, &errOut)
	const line = "GOROOT checkout without a built toolchain: run src/make.bash, then push"
	all := out.String() + errOut.String()
	if !strings.Contains(all, line) {
		t.Fatalf("the loud line is missing:\n%s", all)
	}
	// In the REPORT too (the failure the gate and --fail read), not only on stderr:
	// the vet must not have gone on to run a bin/go that is not there.
	if !strings.Contains(out.String(), line) {
		t.Fatalf("the report does not carry the refusal:\n%s", out.String())
	}
	if strings.Contains(out.String(), "unsupported GOOS/GOARCH") || strings.Contains(out.String(), "fork/exec") {
		t.Fatalf("the vet ran something after the refusal:\n%s", out.String())
	}
	if strings.Contains(errOut.String(), "recorded a vet pass") {
		t.Fatalf("a pass was recorded without a toolchain:\n%s", errOut.String())
	}
}

// A bin/go built for another OS or architecture (a Docker-built linux/arm64
// toolchain on a darwin host) cannot run here. It is refused loudly, naming the
// binary and the error: never replaced by the host go, never a pass.
func TestABinGoThatCannotRunHereIsRefusedNamingItAndNeverFallsBack(t *testing.T) {
	dir := gorootClone(t)
	p := filepath.Join(dir, "bin", "go")
	write(t, dir, "bin/go", "\x7fELF this is not a binary this host can execute\n")
	if err := os.Chmod(p, 0o755); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Add(time.Minute)
	if err := os.Chtimes(p, now, now); err != nil {
		t.Fatal(err)
	}
	// A host go that would PASS: a fallback to it would make the vet pass.
	bin := t.TempDir()
	write(t, bin, "go", "#!/bin/sh\nexit 0\n")
	if err := os.Chmod(filepath.Join(bin, "go"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	var out, errOut bytes.Buffer
	run([]string{"--dir", dir, "--vet", "--fail"}, &out, &errOut)
	if !strings.Contains(out.String(), p) || !strings.Contains(out.String(), "exec format error") {
		t.Fatalf("the refusal does not name the binary and the error:\n%s", out.String())
	}
	if strings.Contains(errOut.String(), "recorded a vet pass") || strings.Contains(out.String(), "go vet passed") {
		t.Fatalf("a pass was recorded with a toolchain that cannot run:\n%s%s", out.String(), errOut.String())
	}
}

func TestABinGoThatLeavesTheCheckoutIsRefused(t *testing.T) {
	dir := gorootClone(t)
	outside := t.TempDir()
	write(t, outside, "go", "#!/bin/sh\nexit 0\n")
	if err := os.Chmod(filepath.Join(outside, "go"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "go"), filepath.Join(dir, "bin", "go")); err != nil {
		t.Fatal(err)
	}
	if _, why := gorootToolchain(dir); !strings.Contains(why, "outside the checkout") {
		t.Fatalf("a symlinked bin/go was accepted: %q", why)
	}
}

func TestBinGoThatIsAbsentDanglingADirectoryOrNotExecutableIsRefused(t *testing.T) {
	dir := gorootClone(t)
	if _, why := gorootToolchain(dir); why != gorootNoToolchain {
		t.Errorf("absent: %q", why)
	}
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "bin", "go")
	if err := os.Symlink(filepath.Join(dir, "nowhere"), p); err != nil {
		t.Fatal(err)
	}
	if _, why := gorootToolchain(dir); why != gorootNoToolchain {
		t.Errorf("dangling: %q", why)
	}
	os.Remove(p)
	if err := os.Mkdir(p, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, why := gorootToolchain(dir); !strings.Contains(why, "not an executable") {
		t.Errorf("a directory: %q", why)
	}
	os.Remove(p)
	write(t, dir, "bin/go", "#!/bin/sh\n")
	if err := os.Chmod(p, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, why := gorootToolchain(dir); !strings.Contains(why, "not an executable") {
		t.Errorf("not executable: %q", why)
	}
}

func TestIsGorootNeedsARegularMakeBashAndADistDirectory(t *testing.T) {
	d := t.TempDir()
	write(t, d, "src/cmd/dist/main.go", "package main\n")
	if err := os.Mkdir(filepath.Join(d, "src", "make.bash"), 0o755); err != nil {
		t.Fatal(err)
	}
	if isGoroot(d) {
		t.Error("a make.bash directory is not a GOROOT")
	}
	os.Remove(filepath.Join(d, "src", "make.bash"))
	write(t, d, "src/make.bash", "")
	os.RemoveAll(filepath.Join(d, "src", "cmd", "dist"))
	write(t, d, "src/cmd/dist", "a file")
	if isGoroot(d) {
		t.Error("a dist FILE is not a GOROOT")
	}
}

func TestAnnounceGorootSpeaksOnlyForAGoroot(t *testing.T) {
	plain := newClone(t, true)
	var b bytes.Buffer
	announceGoroot(&b, plain)
	if b.Len() != 0 {
		t.Errorf("a plain repository was announced: %q", b.String())
	}
	dir := gorootClone(t)
	announceGoroot(&b, dir)
	if !strings.Contains(b.String(), gorootNoToolchain) {
		t.Errorf("a GOROOT without bin/go was not announced loudly: %q", b.String())
	}
}

func TestGorootHitsCountsTheRangeAndReadsNothingFromAnEmptyOne(t *testing.T) {
	dir := gorootClone(t)
	if h := gorootHits(dir, "HEAD"); h != nil {
		t.Errorf("an empty range gave hits: %v", h)
	}
	if h := gorootHits(dir, "no-such-revision"); h != nil {
		t.Errorf("an unreadable range gave hits: %v", h)
	}
	commit(t, dir, "src/a.s", "x\n")
	h := gorootHits(dir, "HEAD~1")
	if len(h) != 1 || !strings.HasPrefix(h[0], "1 changed file(s)") {
		t.Errorf("hits = %v", h)
	}
}

func TestAStaleBinGoIsRefused(t *testing.T) {
	dir := gorootClone(t)
	p := builtGo(t, dir)
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(p, old, old); err != nil {
		t.Fatal(err)
	}
	if _, why := gorootToolchain(dir); !strings.Contains(why, "older than HEAD") {
		t.Fatalf("a toolchain older than the commit was accepted: %q", why)
	}
	now := time.Now().Add(time.Minute)
	if err := os.Chtimes(p, now, now); err != nil {
		t.Fatal(err)
	}
	if tool, why := gorootToolchain(dir); why != "" || tool != p {
		t.Fatalf("a fresh bin/go was refused: %q %q", tool, why)
	}
}

// The refusal must not depend on the file mix: a push that changes only an
// assembly file (the real case) is as unjudged as one that changes Go.
func TestAGorootPushIsRefusedWhateverTheFilesAre(t *testing.T) {
	for _, rel := range []string{"src/runtime/sys_tamago_s390x.s", ".github/workflows/build.yml", "src/runtime/notes.txt"} {
		dir := gorootClone(t)
		commit(t, dir, rel, "x\n")
		d := decide(pushOf(dir))
		if !d.deny || !strings.Contains(d.reason, "GOROOT checkout") {
			t.Errorf("%s: a GOROOT push was not refused for want of a vet: %+v", rel, d)
		}
	}
	dir := gorootClone(t)
	builtGo(t, dir)
	commit(t, dir, "src/runtime/sys_tamago_s390x.s", "x\n")
	now := time.Now().Add(time.Minute)
	_ = os.Chtimes(filepath.Join(dir, "bin", "go"), now, now)
	vetRun(t, dir)
	if d := decide(pushOf(dir)); d.deny {
		t.Errorf("refused after a vet with the checkout's toolchain: %+v", d)
	}
}
