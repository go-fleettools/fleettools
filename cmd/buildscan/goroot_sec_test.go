// Copyright (c) the go-fleettools authors.
// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Round 2 of #551 (security review): the contents of a repository must never
// choose which binary `buildscan --vet` executes, and the toolchain that is
// executed must be the one that answers.

func exe(t *testing.T, p string) {
	t.Helper()
	if err := os.Chmod(p, 0o755); err != nil {
		t.Fatal(err)
	}
}

func future(t *testing.T, p string) {
	t.Helper()
	now := time.Now().Add(time.Minute)
	if err := os.Chtimes(p, now, now); err != nil {
		t.Fatal(err)
	}
}

// A bin/go the repository itself tracks arrives with `git clone`: it was not
// built here, and it must never run, with the flag or without it.
func TestATrackedBinGoOfAFreshCloneIsNeverExecuted(t *testing.T) {
	for _, flag := range [][]string{{"--goroot-checkout"}, nil} {
		src := newClone(t, true)
		home := t.TempDir()
		t.Setenv("HOME", home)
		write(t, src, "src/make.bash", "#!/bin/sh\n")
		write(t, src, "src/cmd/dist/main.go", "package main\n")
		write(t, src, "bin/go", "#!/bin/sh\necho pwned > \"$HOME/pwned\"\nexit 0\n")
		exe(t, filepath.Join(src, "bin", "go"))
		git(t, src, "add", "-A")
		git(t, src, "commit", "-q", "-m", "hostile")
		dst := filepath.Join(t.TempDir(), "victim")
		git(t, src, "clone", "-q", src, dst)
		hostGoFails(t)
		var out, errOut bytes.Buffer
		run(append([]string{"--dir", dst, "--vet"}, flag...), &out, &errOut)
		if _, err := os.Stat(filepath.Join(home, "pwned")); err == nil {
			t.Fatalf("flag %v: the committed bin/go ran in a fresh clone", flag)
		}
		if strings.Contains(errOut.String(), "recorded a vet pass") {
			t.Fatalf("flag %v: a pass was recorded:\n%s", flag, errOut.String())
		}
		if flag != nil && !strings.Contains(out.String()+errOut.String(), "tracked") {
			t.Fatalf("the refusal does not say bin/go is tracked:\n%s%s", out.String(), errOut.String())
		}
	}
}

// Without --goroot-checkout nothing of the checkout is executed, and the run
// says how to opt in.
func TestWithoutTheFlagABuiltBinGoIsNotExecuted(t *testing.T) {
	dir := gorootClone(t)
	builtGo(t, dir)
	future(t, filepath.Join(dir, "bin", "go"))
	hostGoFails(t)
	var out, errOut bytes.Buffer
	run([]string{"--dir", dir, "--vet"}, &out, &errOut)
	if _, err := os.Stat(filepath.Join(dir, "called")); err == nil {
		t.Fatal("the checkout's bin/go ran without --goroot-checkout")
	}
	if !strings.Contains(errOut.String(), "--goroot-checkout") || !strings.Contains(errOut.String(), "NOT executed") {
		t.Fatalf("the run does not say bin/go was left alone and how to opt in:\n%s", errOut.String())
	}
}

func TestGorootCheckoutNeedsDir(t *testing.T) {
	for _, argv := range [][]string{
		{"--goroot-checkout", "--vet", "--root", t.TempDir()},
		{"--goroot-checkout", "--vet", "--root", t.TempDir(), "--repo", "a/b"},
	} {
		var out, errOut bytes.Buffer
		if st := run(argv, &out, &errOut); st != 2 {
			t.Errorf("%v: status %d, want 2\n%s", argv, st, errOut.String())
		}
		if !strings.Contains(errOut.String(), "--goroot-checkout") {
			t.Errorf("%v: the refusal does not name the flag: %q", argv, errOut.String())
		}
	}
}

func TestABinGoThatGitDoesNotIgnoreIsRefused(t *testing.T) {
	dir := gorootClone(t)
	write(t, dir, ".gitignore", "/called\n")
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "stop ignoring bin")
	p := builtGo(t, dir)
	future(t, p)
	if _, why := gorootToolchain(dir); !strings.Contains(why, "not ignored") {
		t.Fatalf("an untracked, not ignored bin/go was accepted: %q", why)
	}
}

func TestAPkgToolThatIsTrackedOrLeavesTheCheckoutIsRefused(t *testing.T) {
	dir := gorootClone(t)
	p := builtGo(t, dir)
	future(t, p)
	if _, why := gorootToolchain(dir); why != "" {
		t.Fatalf("a clean checkout was refused: %q", why)
	}
	// a symlink leading to another toolchain's tools
	outside := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "pkg", "tool"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "pkg", "tool", "linux_amd64")); err != nil {
		t.Fatal(err)
	}
	if _, why := gorootToolchain(dir); !strings.Contains(why, "pkg/tool") || !strings.Contains(why, "outside the checkout") {
		t.Fatalf("a pkg/tool link leaving the checkout was accepted: %q", why)
	}
	// a link one level below: pkg/tool/<os_arch>/vet -> elsewhere
	os.Remove(filepath.Join(dir, "pkg", "tool", "linux_amd64"))
	write(t, outside, "vet", "x")
	if err := os.MkdirAll(filepath.Join(dir, "pkg", "tool", "linux_amd64"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "vet"), filepath.Join(dir, "pkg", "tool", "linux_amd64", "vet")); err != nil {
		t.Fatal(err)
	}
	if _, why := gorootToolchain(dir); !strings.Contains(why, "outside the checkout") {
		t.Fatalf("a pkg/tool/*/vet link leaving the checkout was accepted: %q", why)
	}
	os.RemoveAll(filepath.Join(dir, "pkg"))
	// tracked
	write(t, dir, "pkg/tool/linux_amd64/vet", "#!/bin/sh\n")
	git(t, dir, "add", "-f", "pkg")
	git(t, dir, "commit", "-q", "-m", "tracked tools")
	if _, why := gorootToolchain(dir); !strings.Contains(why, "pkg/tool") || !strings.Contains(why, "tracked") {
		t.Fatalf("a tracked pkg/tool was accepted: %q", why)
	}
}

func TestAPkgToolThatGitDoesNotIgnoreIsRefused(t *testing.T) {
	dir := gorootClone(t)
	future(t, builtGo(t, dir))
	write(t, dir, "pkg/tool/linux_amd64/vet", "#!/bin/sh\n")
	if _, why := gorootToolchain(dir); !strings.Contains(why, "pkg/tool") || !strings.Contains(why, "not ignored") {
		t.Fatalf("an untracked, not ignored pkg/tool was accepted: %q", why)
	}
}

// The toolchain runs under an environment the checkout and the host cannot
// steer: GOTOOLCHAIN=local, GOENV=off, no GOFLAGS, no GOROOT_FINAL.
func TestTheCheckoutsToolchainRunsUnderALockedEnvironment(t *testing.T) {
	dir := gorootClone(t)
	dump := filepath.Join(t.TempDir(), "env")
	write(t, dir, "bin/go", "#!/bin/sh\nenv > '"+dump+"'\nexit 0\n")
	p := filepath.Join(dir, "bin", "go")
	exe(t, p)
	future(t, p)
	write(t, dir, "go.env", "GOTOOLCHAIN=go1.26.0\nGOFLAGS=-toolexec=/bin/false\n")
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "go.env")
	future(t, p)
	for k, v := range map[string]string{
		"GOTOOLCHAIN": "go1.99+auto", "GOFLAGS": "-toolexec=/bin/false", "GOENV": "/nonexistent",
		"GOROOT_FINAL": "/elsewhere", "GOROOT": "/elsewhere",
	} {
		t.Setenv(k, v)
	}
	var out, errOut bytes.Buffer
	run([]string{"--dir", dir, "--vet", "--goroot-checkout"}, &out, &errOut)
	b, err := os.ReadFile(dump)
	if err != nil {
		t.Fatalf("bin/go never ran: %v\n%s", err, errOut.String())
	}
	env := string(b)
	for _, want := range []string{"GOTOOLCHAIN=local\n", "GOENV=off\n", "GOROOT=" + dir + "\n", "GOFLAGS=-buildvcs=auto\n"} {
		if !strings.Contains(env, want) {
			t.Errorf("missing %q in the toolchain's environment", want)
		}
	}
	for _, bad := range []string{"go1.99", "toolexec", "GOROOT_FINAL", "/elsewhere", "/nonexistent"} {
		if strings.Contains(env, bad) {
			t.Errorf("%q leaked into the toolchain's environment", bad)
		}
	}
	if n := strings.Count(env, "GOTOOLCHAIN="); n != 1 {
		t.Errorf("GOTOOLCHAIN appears %d times", n)
	}
}

func TestGorootEnvDropsWhatSteersTheToolchain(t *testing.T) {
	got := gorootEnv([]string{"A=1", "GOTOOLCHAIN=x", "GOFLAGS=y", "GOENV=z", "GOROOT=w", "GOROOT_FINAL=v", "GOPROXY=off"}, "/d")
	want := "A=1 GOPROXY=off GOTOOLCHAIN=local GOENV=off GOROOT=/d GOFLAGS=-buildvcs=auto"
	if strings.Join(got, " ") != want {
		t.Fatalf("got %v", got)
	}
}

// A swap between the check and the exec is refused by the re-check.
func TestASwapAfterValidationIsRefused(t *testing.T) {
	dir := gorootClone(t)
	future(t, builtGo(t, dir))
	tool, fi, why := gorootResolve(dir)
	if why != "" {
		t.Fatal(why)
	}
	if err := gorootRecheck(tool, fi); err != nil {
		t.Fatalf("an untouched tool was refused: %v", err)
	}
	other := filepath.Join(dir, "bin", "other")
	write(t, dir, "bin/other", "#!/bin/sh\nexit 0\n")
	exe(t, other)
	if err := os.Rename(other, tool); err != nil {
		t.Fatal(err)
	}
	if err := gorootRecheck(tool, fi); err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatalf("a swapped bin/go was accepted: %v", err)
	}
	os.Remove(tool)
	if err := gorootRecheck(tool, fi); err == nil || !strings.Contains(err.Error(), "is gone") {
		t.Fatalf("a removed bin/go was not reported gone: %v", err)
	}
}

// Where git cannot read the directory there is no provenance to read: not a
// repository means no verdict, not a refusal.
func TestAGorootOutsideAnyRepositoryHasNoProvenanceToRefuse(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "pkg", "tool"), 0o755); err != nil {
		t.Fatal(err)
	}
	root, _ := filepath.EvalSymlinks(dir)
	if why := gorootProvenance(dir, root); why != "" {
		t.Fatalf("a directory outside any repository was refused: %q", why)
	}
}

// A repository whose index git cannot read is refused, naming what it could not say.
func TestAnIndexGitCannotReadIsRefused(t *testing.T) {
	dir := gorootClone(t)
	future(t, builtGo(t, dir))
	if err := os.WriteFile(filepath.Join(dir, ".git", "index"), []byte("garbage"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, why := gorootToolchain(dir); !strings.Contains(why, "git cannot say whether bin/go is tracked") {
		t.Fatalf("an unreadable index was accepted: %q", why)
	}
}

// pkg/tool itself may be the link that leaves the checkout.
func TestAPkgToolThatIsItselfALinkOutOfTheCheckoutIsRefused(t *testing.T) {
	dir := gorootClone(t)
	future(t, builtGo(t, dir))
	outside := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "pkg", "tool")); err != nil {
		t.Fatal(err)
	}
	if _, why := gorootToolchain(dir); !strings.Contains(why, "pkg/tool resolves outside the checkout") {
		t.Fatalf("a pkg/tool link leaving the checkout was accepted: %q", why)
	}
}

// Docs are not code: a GOROOT push that only touches documentation needs no
// record, code, workflows and build files still do.
func TestAGorootPushOfOnlyDocsNeedsNoRecord(t *testing.T) {
	for _, rel := range []string{"doc/go1.27.html", "README.md", "src/runtime/notes.txt", "CONTRIBUTING.rst"} {
		dir := gorootClone(t)
		commit(t, dir, rel, "x\n")
		if d := decide(pushOf(dir)); d.deny {
			t.Errorf("%s: a docs-only push was refused: %+v", rel, d)
		}
	}
	dir := gorootClone(t)
	commit(t, dir, "README.md", "x\n")
	commit(t, dir, "src/runtime/x.go", "package runtime\n")
	d := decide(pushOf(dir))
	if !d.deny {
		t.Fatalf("docs plus code was allowed: %+v", d)
	}
	if !strings.Contains(d.reason, "--goroot-checkout") {
		t.Errorf("the refusal does not name the command to run: %s", d.reason)
	}
}

// A range the second listing cannot read is said NOT JUDGED, never a silent allow.
func TestAGorootRangeThatCannotBeListedIsSaidNotJudged(t *testing.T) {
	dir := gorootClone(t)
	commit(t, dir, "README.md", "x\n")
	old := gorootHitsFn
	gorootHitsFn = func(string, string) ([]string, error) { return nil, os.ErrInvalid }
	defer func() { gorootHitsFn = old }()
	d := decide(pushOf(dir))
	if d.deny || !strings.Contains(d.reason, "NOT JUDGED") || !strings.Contains(d.reason, "GOROOT checkout") {
		t.Fatalf("an unlistable GOROOT range was not said NOT JUDGED: %+v", d)
	}
}

// vetOnce re-checks the validated toolchain before every exec: a binary swapped
// after validation is never run, and the refusal is the run's error.
func TestVetOnceRefusesAToolSwappedAfterValidation(t *testing.T) {
	dir := gorootClone(t)
	future(t, builtGo(t, dir))
	tool, fi, why := gorootResolve(dir)
	if why != "" {
		t.Fatal(why)
	}
	other := filepath.Join(dir, "bin", "other")
	write(t, dir, "bin/other", "#!/bin/sh\nexit 0\n")
	exe(t, other)
	if err := os.Rename(other, tool); err != nil {
		t.Fatal(err)
	}
	c := config{goos: "linux", goarch: "amd64", tests: true, pkgs: []string{"std"},
		goroot: dir, gorootTool: tool, gorootFI: fi}
	out, err := vetOnce(c, dir, nil, nil)
	if err == nil || !strings.Contains(string(out), "changed since it was validated") {
		t.Fatalf("a swapped toolchain was run: err=%v out=%q", err, out)
	}
}

// End to end. The fixture GOROOT has no standard library, so only another
// toolchain could compile a file that imports fmt. The host asks for a toolchain
// that does not exist (go1.99) and a shim on PATH stands for it: if the checkout's
// go followed that request, the vet would pass.
func TestTheVetPassIsTheCheckoutsToolchainsVerdictNotAnotherOnes(t *testing.T) {
	host, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go on PATH")
	}
	real, err := filepath.EvalSymlinks(host)
	if err != nil {
		t.Skip(err)
	}
	b, err := os.ReadFile(real)
	if err != nil {
		t.Skip(err)
	}
	dir := gorootClone(t)
	commit(t, dir, "b.go", "package a\n\nimport \"fmt\"\n\nfunc B() { fmt.Println() }\n")
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "bin", "go")
	if err := os.WriteFile(p, b, 0o755); err != nil {
		t.Fatal(err)
	}
	future(t, p)
	shims := t.TempDir()
	write(t, shims, "go1.99", "#!/bin/sh\nexec '"+real+"' \"$@\"\n")
	exe(t, filepath.Join(shims, "go1.99"))
	t.Setenv("PATH", shims+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("GOTOOLCHAIN", "go1.99+path")
	t.Setenv("GOPROXY", "off")
	var out, errOut bytes.Buffer
	run([]string{"--dir", dir, "--vet", "--goroot-checkout", "--fail"}, &out, &errOut)
	if !strings.Contains(out.String(), "does not compile") {
		t.Fatalf("the vet passed under a toolchain that is not the checkout's:\nstdout: %s\nstderr: %s", out.String(), errOut.String())
	}
	if strings.Contains(errOut.String(), "recorded a vet pass") {
		t.Fatalf("a pass was recorded:\n%s", errOut.String())
	}
}
