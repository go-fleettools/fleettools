package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Opus re-review of PR #563 at 036337c6720e4998d17e73f3f47067614d3ac7c0.
// The first two tests state the SAFE behaviour and FAIL on that head; the
// third kills the mutant at fix.go:484 and passes.

// review563r2Head says env.GOVER is v1.0.0 for the whole workflow.
const review563r2Head = "name: ci\non: push\nenv:\n  GOVER: v1.0.0\njobs:\n  a:\n    runs-on: ubuntu-latest\n    steps:\n      - uses: actions/checkout@v7\n"

// Finding 1. scanScript (varver.go:62-78) blocks a name only when the name
// appears as ONE identifier token. Bash builds a name from several words
// (quote removal, ${p}SUFFIX, "$k"), so the script sets GOVER without the
// token GOVER ever appearing, and dangerRE matches `export $` but not
// `export "$`. Each script below makes bash run v9.9.9; the fixer pins v1.0.0.
func TestReview563r2NameBuiltFromSeveralWordsIsAnAssignment(t *testing.T) {
	use := "          go install " + secPkg + "@$GOVER\n"
	cases := []struct{ name, script string }{
		{"export of a key read from a file", "          while IFS='=' read -r k v; do export \"$k=$v\"; done < versions.env\n"},
		{"declare of a key read from a file", "          while IFS='=' read -r k v; do declare \"$k=$v\"; done < versions.env\n"},
		{"printf -v of a computed name", "          k=GO; printf -v \"${k}VER\" v9.9.9\n"},
		{"export of a prefixed name in a loop", "          for t in GO LINT; do export \"${t}VER=v9.9.9\"; done\n"},
		{"quote-split name", "          export GO''VER=v9.9.9\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gets, out, _ := secFix(t, review563r2Head+"      - run: |\n"+tc.script+use)
			if len(gets) != 0 {
				t.Errorf("pinned %v from env.GOVER while the script sets GOVER itself\n%s", gets, out)
			}
		})
	}
}

// Finding 2. insideRepo checks the workflows, tools/ and tools/<name>
// (fix.go:384, 388, 487), never tools/<name>/go.mod or go.sum. A committed
// symlink there is followed by `go mod init` (and later go get/tidy): the
// fixer creates or rewrites a file outside the repository.
func TestReview563r2SideModuleGoModSymlinkWritesOutside(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip(err)
	}
	dir := fixtureRepo(t, review563r2Head+"      - run: go install "+secPkg+"@$GOVER\n")
	mdir := filepath.Join(dir, "tools", "tool")
	if err := os.MkdirAll(mdir, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "victim.mod")
	if err := os.Symlink(outside, filepath.Join(mdir, "go.mod")); err != nil {
		t.Skip(err)
	}
	var calls []call
	fake := fakeGo(&calls)
	// The real cmd/go for the local mod commands, the fake for the network ones.
	runner := func(d string, args ...string) error {
		if len(args) >= 2 && args[0] == "mod" && (args[1] == "init" || args[1] == "edit") {
			return execGo(d, args...)
		}
		return fake(d, args...)
	}
	var b bytes.Buffer
	_, _, err := fixRepo(&b, dir, "github.com/o/r", runner)
	if _, serr := os.Stat(outside); serr == nil {
		got, _ := os.ReadFile(outside)
		t.Errorf("a file outside the repository was written through tools/tool/go.mod (fixRepo err=%v):\n%s", err, got)
	}
}

// The mutant at fix.go:484 (MkdirAll's error not returned) is NOT equivalent
// for the reason the PR gives: when MkdirAll fails on EACCES, Lstat at
// fix.go:563 says "not exist" and insideRepo returns nil; when tools/<name> is
// a regular file, Lstat succeeds and insideRepo returns nil too. Only the go
// commands that follow fail. This test passes on the head and kills the mutant.
func TestReview563r2MkdirFailureStopsBeforeAnyGoCommand(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory modes")
	}
	wf := review563r2Head + "      - run: go install " + secPkg + "@$GOVER\n"
	setups := map[string]func(t *testing.T, dir string){
		"tools is not writable": func(t *testing.T, dir string) {
			td := filepath.Join(dir, "tools")
			if err := os.Mkdir(td, 0o555); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.Chmod(td, 0o755) })
		},
		"tools/tool is a regular file": func(t *testing.T, dir string) {
			if err := os.MkdirAll(filepath.Join(dir, "tools"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "tools", "tool"), []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, setup := range setups {
		t.Run(name, func(t *testing.T) {
			dir := fixtureRepo(t, wf)
			setup(t, dir)
			var calls []call
			var b bytes.Buffer
			_, _, err := fixRepo(&b, dir, "github.com/o/r", fakeGo(&calls))
			if err == nil || !strings.Contains(err.Error(), "mkdir") {
				t.Errorf("want the MkdirAll error, got %v", err)
			}
			if len(calls) != 0 {
				t.Errorf("go ran %d time(s) in a side module that could not be made: %v", len(calls), calls)
			}
		})
	}
}
