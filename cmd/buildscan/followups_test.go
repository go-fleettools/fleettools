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
)

func steps(runs ...string) string {
	s := "jobs:\n  test:\n    runs-on: ubuntu-latest\n    steps:\n"
	for _, r := range runs {
		s += "      - run: " + r + "\n"
	}
	return s
}

func vetBoth(t *testing.T, dir string) (string, string, int) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := run([]string{"--dir", dir, "--vet"}, &out, &errOut)
	return out.String(), errOut.String(), code
}

// A lane that compiled nothing did not pass, however it says so: go vet of a
// directory, a go build pattern that matches nothing, or a narrower job merged
// with a ./... one that did compile.
func TestALaneThatCompiledNothingIsNotRecordedAsPassed(t *testing.T) {
	for name, c := range map[string]struct {
		runs   []string
		passed int
	}{
		"vet":    {[]string{"GOOS=windows go vet ./lin", "GOOS=linux go vet ./..."}, 1},
		"build":  {[]string{"GOOS=windows go build ./lin/...", "GOOS=linux go vet ./..."}, 1},
		"merged": {[]string{"GOOS=windows go vet ./...", "GOOS=windows go vet ./lin/..."}, 1},
		"both":   {[]string{"GOOS=windows go vet ./lin .", "GOOS=windows go vet ./..."}, 2},
	} {
		t.Run(name, func(t *testing.T) {
			dir := newClone(t, true)
			write(t, dir, ".github/workflows/ci.yml", steps(c.runs...))
			commit(t, dir, "lin/x_linux.go", "package lin\n")
			out, errOut, _ := vetBoth(t, dir)
			configs, skipped, _ := rawRecord(t, dir)
			if len(configs) != c.passed {
				t.Fatalf("passed = %q, want %d (%s)", configs, c.passed, errOut)
			}
			if c.passed == 2 {
				return
			}
			if holding(skipped, "compiled nothing") != 1 {
				t.Fatalf("skipped = %q", skipped)
			}
			if !strings.Contains(out, "go vet passed under 1 of 2") || !strings.Contains(out, "compiled nothing") {
				t.Errorf("the report calls it passed:\n%s", out)
			}
			if d := decide(pushOf(dir)); d.deny || !strings.Contains(d.reason, "compiled nothing") {
				t.Errorf("want an allow that says so: %+v", d)
			}
		})
	}
}

// Tags the step does not set make another lane than the step's.
func TestARetaggedLaneIsNotRecordedAsPassed(t *testing.T) {
	dir := newClone(t, true)
	git(t, dir, "rm", "-q", "a.go")
	commit(t, dir, "x.go", "//go:build special\n\npackage a\n")
	_, errOut, _ := vetBoth(t, dir)
	configs, _, substituted := rawRecord(t, dir)
	if len(configs) != 0 || holding(substituted, "-tags=special") != 1 {
		t.Fatalf("passed = %q, substituted = %q (%s)", configs, substituted, errOut)
	}
}

func deniedAfterVet(t *testing.T, dir, why string) {
	t.Helper()
	msg := vetRun(t, dir)
	if d := decide(pushOf(dir)); !d.deny {
		t.Fatalf("a pass was recorded for bytes HEAD does not hold: %+v (%s)", d, msg)
	}
	if !strings.Contains(msg, "no record") || !strings.Contains(msg, why) {
		t.Errorf("want the reason %q: %q", why, msg)
	}
	if tree := cleanTree(dir); tree != "" {
		t.Errorf("cleanTree = %q, want none", tree)
	}
}

func dirtClone(t *testing.T) string {
	dir := newClone(t, true)
	commit(t, dir, "x_windows.go", "package a\n")
	return dir
}

func TestNoRecordOverBytesGitStatusHides(t *testing.T) {
	const fn = "package a\n\nfunc G() {}\n"
	t.Run("ignored go file", func(t *testing.T) {
		dir := dirtClone(t)
		commit(t, dir, ".gitignore", "gen.go\n")
		write(t, dir, "gen.go", fn)
		deniedAfterVet(t, dir, "ignored file gen.go")
	})
	t.Run("ignored embedded file", func(t *testing.T) {
		dir := dirtClone(t)
		write(t, dir, ".gitignore", "data/\n")
		commit(t, dir, "e.go", "package a\n\nimport _ \"embed\"\n\n//go:embed data/_blob\nvar B string\n")
		write(t, dir, "data/_blob", "x")
		deniedAfterVet(t, dir, "data/")
	})
	t.Run("ignored workflow", func(t *testing.T) {
		dir := dirtClone(t)
		commit(t, dir, ".gitignore", "extra.yml\n")
		write(t, dir, ".github/workflows/extra.yml", steps("go vet ./..."))
		deniedAfterVet(t, dir, "extra.yml")
	})
	t.Run("untracked hidden by config", func(t *testing.T) {
		dir := dirtClone(t)
		git(t, dir, "config", "status.showUntrackedFiles", "no")
		write(t, dir, "new.go", fn)
		deniedAfterVet(t, dir, "uncommitted")
	})
	for _, flag := range []string{"--assume-unchanged", "--skip-worktree"} {
		t.Run(flag, func(t *testing.T) {
			dir := dirtClone(t)
			git(t, dir, "update-index", flag, "a.go")
			write(t, dir, "a.go", fn)
			deniedAfterVet(t, dir, "a.go is marked")
		})
	}
	for name, dirty := range map[string]struct{ rel, why string }{
		"submodule edit":    {"sub/s.go", "uncommitted"},
		"submodule ignored": {"sub/gen.go", "in the submodule sub"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := dirtClone(t)
			other := newClone(t, false)
			write(t, other, ".gitignore", "gen.go\n")
			commit(t, other, "s.go", "package s\n")
			t.Setenv(recordsEnv, t.TempDir())
			git(t, dir, "-c", "protocol.file.allow=always", "submodule", "add", "-q", other, "sub")
			git(t, dir, "config", "-f", ".gitmodules", "submodule.sub.ignore", "all")
			git(t, dir, "add", "-A")
			git(t, dir, "commit", "-q", "-m", "sub")
			if tree := cleanTree(dir); tree == "" {
				dirt, err := treeDirt(dir)
				t.Fatalf("control: clean with a submodule: %q %v", dirt, err)
			}
			write(t, dir, dirty.rel, fn)
			deniedAfterVet(t, dir, dirty.why)
		})
	}
}

// What a build cannot read does not refuse a record.
func TestIgnoredFilesNoBuildReadsDoNotCount(t *testing.T) {
	dir := dirtClone(t)
	commit(t, dir, ".gitignore", "*.log\n.idea/\n_scratch/\n")
	write(t, dir, "run.log", "x")
	write(t, dir, ".idea/x.go", "package x\n")
	write(t, dir, "_scratch/x.go", "package x\n")
	if tree := cleanTree(dir); tree == "" {
		dirt, err := treeDirt(dir)
		t.Fatalf("refused: %q %v", dirt, err)
	}
}

// The start tree is read before the lanes: a commit in between leaves no record.
func TestNoRecordWhenHeadMovesBetweenTheStartAndTheScan(t *testing.T) {
	dir := dirtClone(t)
	old := scanTree
	t.Cleanup(func() { scanTree = old })
	scanTree = func(path, name string) (finding, error) {
		f, err := scan(path, name)
		commit(t, dir, "late.go", "package a\n\nfunc Late() {}\n")
		return f, err
	}
	msg := vetRun(t, dir)
	if d := decide(pushOf(dir)); !d.deny {
		t.Fatalf("a tree whose lanes were not read was vouched for: %+v (%s)", d, msg)
	}
}

func TestNoModuleIsNotAPass(t *testing.T) {
	dir := newClone(t, true)
	git(t, dir, "rm", "-q", "go.mod")
	commit(t, dir, "x_windows.go", "package a\n")
	out, _, _ := vetBoth(t, dir)
	if strings.Contains(out, "go vet passed under all") || !strings.Contains(out, "no module was found") {
		t.Errorf("report:\n%s", out)
	}
	if d := decide(pushOf(dir)); !d.deny {
		t.Errorf("a tree with no module was vouched for: %+v", d)
	}
}

func TestTheInheritedLineCountsWhatRan(t *testing.T) {
	a := config{goos: "linux", goarch: "amd64", dir: "."}
	b := config{goos: "windows", goarch: "amd64", dir: "."}
	c := config{goos: "darwin", goarch: "arm64", dir: "."}
	var out bytes.Buffer
	report([]finding{{
		repo: "r", configs: []config{a, b, c},
		skipped:      map[string]string{c.vetKey(): "why"},
		inherited:    []string{"x"},
		inheritedCfg: []string{a.key()},
	}}, true, true, false, true, &out)
	if !strings.Contains(out.String(), "go vet judged 1 of 3") {
		t.Errorf("report:\n%s", out.String())
	}
}

// A type error beside the C toolchain's error is a failure, not a substitution.
func TestAGoErrorBesideACToolchainErrorIsShown(t *testing.T) {
	foreign := "windows"
	if runtime.GOOS == "windows" {
		foreign = "linux"
	}
	dir := newClone(t, true)
	write(t, dir, ".github/workflows/ci.yml", steps("GOOS="+foreign+" CGO_ENABLED=1 go vet ./..."))
	write(t, dir, "c/c.go", "package c\n\nimport \"C\"\n")
	commit(t, dir, "p/p_"+foreign+".go", "package p\n\nvar V int = \"no\"\n")
	t.Setenv("CC", filepath.Join(t.TempDir(), "no-such-cc"))
	out, errOut, _ := vetBoth(t, dir)
	if !strings.Contains(out, "p_"+foreign+".go:3") {
		t.Errorf("the type error is lost:\n%s\n%s", out, errOut)
	}
	if d := decide(pushOf(dir)); !d.deny {
		t.Errorf("a failing tree was allowed: %+v", d)
	}
}

// --vet compiles: the whole fleet only when --root names it.
func TestVetWithoutATargetIsRefusedBeforeAnyWork(t *testing.T) {
	old := scanTree
	t.Cleanup(func() { scanTree = old })
	scanned := 0
	scanTree = func(path, name string) (finding, error) {
		scanned++
		return finding{repo: name}, nil
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "o", "r", ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", t.TempDir())
	var out, errOut bytes.Buffer
	if code := run([]string{"--vet"}, &out, &errOut); code != 2 || scanned != 0 {
		t.Fatalf("code %d, scanned %d: %s", code, scanned, errOut.String())
	}
	for _, flag := range []string{"--dir", "--repo", "--root"} {
		if !strings.Contains(errOut.String(), flag) {
			t.Errorf("%s not named: %q", flag, errOut.String())
		}
	}
	errOut.Reset()
	if code := run([]string{"--root", root, "--vet"}, &out, &errOut); code == 2 || scanned != 1 {
		t.Fatalf("--root: code %d, scanned %d: %s", code, scanned, errOut.String())
	}
}
