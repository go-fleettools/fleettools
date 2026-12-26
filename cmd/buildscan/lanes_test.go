// Copyright (c) the go-fleettools authors.
// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// rawRecord reads the record of HEAD as written, so a test says what is in the
// file and not what the reader's struct happens to keep.
func rawRecord(t *testing.T, dir string) (configs, skipped, substituted []string) {
	t.Helper()
	rd, err := recordDir()
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(rd, git(t, dir, "rev-parse", "HEAD^{tree}")+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var r struct {
		Configs     []string `json:"configs"`
		Skipped     []string `json:"skipped"`
		Substituted []string `json:"substituted"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	return r.Configs, r.Skipped, r.Substituted
}

func holding(list []string, part string) int {
	n := 0
	for _, s := range list {
		if strings.Contains(s, part) {
			n++
		}
	}
	return n
}

// A lane that never ran is filed as skipped, with why, never as passed; the gate
// says so and still allows, since no vet on this host can ever run it.
func TestASkippedLaneIsNotRecordedAsPassed(t *testing.T) {
	dir := newClone(t, true)
	write(t, dir, ".github/workflows/ci.yml", `
jobs:
  test:
    runs-on: ubuntu-latest
    steps:
      - run: go vet ./...
      - working-directory: judge
        run: GOARCH=arm64 go vet ./...
      - run: cd /tmp/elsewhere && GOARCH=riscv64 go build .
`)
	commit(t, dir, "x_windows.go", "package a\n")
	var out, errOut bytes.Buffer
	run([]string{"--dir", dir, "--vet"}, &out, &errOut)
	configs, skipped, _ := rawRecord(t, dir)
	if len(configs) != 1 || holding(configs, "/arm64")+holding(configs, "/riscv64") != 0 {
		t.Errorf("passed = %q, want only the lane that ran", configs)
	}
	if holding(skipped, "judge") != 1 || holding(skipped, "outside the checkout") != 1 {
		t.Errorf("skipped = %q, want the missing directory and the external lane, with why", skipped)
	}
	if !strings.Contains(errOut.String(), "SKIPPED") {
		t.Errorf("the record line does not say SKIPPED: %q", errOut.String())
	}
	if !strings.Contains(out.String(), "go vet passed under 1 of 3") || !strings.Contains(out.String(), "SKIPPED") {
		t.Errorf("the report calls skipped lanes passed:\n%s", out.String())
	}
	d := decide(pushOf(dir))
	if d.deny || !strings.Contains(d.reason, "NOT JUDGED") || !strings.Contains(d.reason, "judge") {
		t.Errorf("want an allow that says which lanes were not judged: %+v", d)
	}
}

// A foreign cgo lane that had to be vetted as the host is filed as substituted.
func TestASubstitutedLaneIsNotRecordedAsPassed(t *testing.T) {
	foreign := "windows"
	if runtime.GOOS == "windows" {
		foreign = "linux"
	}
	dir := newClone(t, true)
	write(t, dir, ".github/workflows/ci.yml", "jobs:\n  test:\n    runs-on: ubuntu-latest\n    steps:\n      - run: GOOS="+foreign+" CGO_ENABLED=1 go vet ./...\n")
	commit(t, dir, "c_"+foreign+".go", "package a\n\nimport \"C\"\n")
	// No C compiler at all: the foreign compile needs one, the host one does not.
	t.Setenv("CC", filepath.Join(t.TempDir(), "no-such-cc"))
	msg := vetRun(t, dir)
	configs, _, substituted := rawRecord(t, dir)
	if len(configs) != 0 || holding(substituted, foreign+"/") != 1 || holding(substituted, runtime.GOOS+"/"+runtime.GOARCH) != 1 {
		t.Fatalf("passed = %q, substituted = %q (%s)", configs, substituted, msg)
	}
	if !strings.Contains(msg, "SUBSTITUTED") {
		t.Errorf("the record line does not say SUBSTITUTED: %q", msg)
	}
	if d := decide(pushOf(dir)); d.deny || !strings.Contains(d.reason, "NOT JUDGED") {
		t.Errorf("want an allow that says the lane was not judged: %+v", d)
	}
}

func moveDuringVet(t *testing.T, move func()) {
	t.Helper()
	old := vetTreeFn
	t.Cleanup(func() { vetTreeFn = old })
	vetTreeFn = func(f *finding, dir string) {
		old(f, dir)
		move()
	}
}

// A commit made while the vet runs leaves a clean tree that was not the one vetted.
func TestNoRecordWhenHeadMovesDuringTheVet(t *testing.T) {
	dir := newClone(t, true)
	commit(t, dir, "x_windows.go", "package a\n")
	moveDuringVet(t, func() { commit(t, dir, "late.go", "package a\n\nfunc Late() {}\n") })
	msg := vetRun(t, dir)
	if d := decide(pushOf(dir)); !d.deny {
		t.Fatalf("a tree nobody vetted was vouched for: %+v (%s)", d, msg)
	}
	if !strings.Contains(msg, "no record") {
		t.Errorf("no reason given: %q", msg)
	}
}

// Uncommitted bytes present when the vet starts were compiled, even if they are
// gone by the time it ends.
func TestNoRecordWhenTheTreeWasDirtyAsTheVetStarted(t *testing.T) {
	dir := newClone(t, true)
	commit(t, dir, "x_windows.go", "package a\n")
	write(t, dir, "scratch.go", "package a\n")
	moveDuringVet(t, func() {
		if err := os.Remove(filepath.Join(dir, "scratch.go")); err != nil {
			t.Fatal(err)
		}
	})
	msg := vetRun(t, dir)
	if d := decide(pushOf(dir)); !d.deny {
		t.Fatalf("a dirty vet was recorded: %+v (%s)", d, msg)
	}
}

// A repository with no commit is clean to `git status` and has no HEAD tree.
func TestNoTreeInARepositoryWithoutACommit(t *testing.T) {
	dir := t.TempDir()
	if _, err := gitIn(dir, "init", "-q"); err != nil {
		t.Fatal(err)
	}
	if tree := cleanTree(dir); tree != "" {
		t.Fatalf("cleanTree = %q, want none", tree)
	}
}

func TestNoTreeFromAFailedRevParseThatPrinted(t *testing.T) {
	dir := newClone(t, true)
	if cleanTree(dir) == "" {
		t.Fatal("control: a clean clone has a tree")
	}
	saved := headTree
	t.Cleanup(func() { headTree = saved })
	headTree = func(string, ...string) (string, error) {
		return "HEAD^{tree}\n", errors.New("exit status 128")
	}
	if tree := cleanTree(dir); tree != "" {
		t.Fatalf("cleanTree = %q, want none", tree)
	}
}

// Two jobs naming different packages are vetted as ONE merged configuration, so
// an inherited finding in it leaves neither of them passed.
func TestAnInheritedFindingInAMergedLaneLeavesNeitherPassed(t *testing.T) {
	dir := baseWithFinding(t)
	commit(t, dir, "NOTES.md", "x\n")
	a := config{goos: "linux", goarch: "amd64", dir: ".", pkgs: []string{"./a"}}
	b := config{goos: "linux", goarch: "amd64", dir: ".", pkgs: []string{"./b"}}
	var errOut bytes.Buffer
	recordVet(&errOut, dir, finding{
		configs:      []config{a, b},
		inherited:    []string{"a finding"},
		inheritedCfg: []string{mergeVet([]config{a, b})[0].key()},
		base:         "b",
	})
	if configs, _, _ := rawRecord(t, dir); len(configs) != 0 {
		t.Fatalf("passed = %q, want none", configs)
	}
}

// A record written before these fields existed still vouches as it did.
func TestARecordWithoutLaneFieldsStillVouches(t *testing.T) {
	dir := newClone(t, true)
	commit(t, dir, "x_windows.go", "package a\n")
	rd, err := recordDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(rd, 0o755); err != nil {
		t.Fatal(err)
	}
	tree := git(t, dir, "rev-parse", "HEAD^{tree}")
	write(t, rd, tree+".json", `{"tree":"`+tree+`","dir":"/x","configs":["linux/amd64"],"at":"2026-01-01T00:00:00Z"}`)
	if d := decide(pushOf(dir)); d.deny || d.reason != "" {
		t.Fatalf("an old record: %+v", d)
	}
}
