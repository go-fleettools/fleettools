package main

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// TestMain runs every test in a throw-away working directory, so that a path
// written relative to the cwd (as a mutant of denyLogPath or statePath does when
// it drops the "no state directory" refusal) lands there and is deleted with it,
// and cannot be committed from the source tree: it once committed
// cmd/quotaclaim/denials.jsonl and sessions/s3.json. It also compares the
// package directory before and after, and fails the package if it changed.
// Tests must still redirect stateDir to t.TempDir().
func TestMain(m *testing.M) {
	os.Exit(runMain(m))
}

// packageDir is the source directory, captured before the chdir.
var packageDir string

func runMain(m *testing.M) int {
	pkg, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(os.Stderr, "getwd:", err)
		return 2
	}
	packageDir = pkg
	scratch, err := os.MkdirTemp("", "quotaclaim-cwd-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "mkdtemp:", err)
		return 2
	}
	defer os.RemoveAll(scratch)
	// No mutant may read (or write) the real ~/.claude/projects or the real
	// config directory: HOME and the config roots are an empty directory.
	home, err := os.MkdirTemp("", "quotaclaim-home-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "mkdtemp:", err)
		return 2
	}
	defer os.RemoveAll(home)
	for _, k := range []string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME", "AppData"} {
		os.Setenv(k, home)
	}
	if err := os.MkdirAll(filepath.Join(home, ".claude", "projects"), 0o755); err != nil {
		fmt.Fprintln(os.Stderr, "mkdir:", err)
		return 2
	}
	if err := os.Chdir(scratch); err != nil {
		fmt.Fprintln(os.Stderr, "chdir:", err)
		return 2
	}
	before := listDir(pkg)
	code := m.Run()
	if after := listDir(pkg); !reflect.DeepEqual(before, after) {
		fmt.Fprintf(os.Stderr, "FAIL: the run left files in the package directory: before %v, after %v\n", before, after)
		code = 1
	}
	if left := listDir(scratch); len(left) != 0 {
		fmt.Fprintf(os.Stderr, "FAIL: the run wrote relative paths (into the cwd): %v\n", left)
		code = 1
	}
	return code
}

func listDir(dir string) []string {
	es, err := os.ReadDir(dir)
	if err != nil {
		return []string{"unreadable: " + err.Error()}
	}
	var names []string
	for _, e := range es {
		names = append(names, e.Name())
	}
	return names
}

// A hook run with the package as cwd and no state directory must write no log.
func TestNoStateDirLeavesNothingInTheCwd(t *testing.T) {
	old := stateDir
	stateDir = func() (string, error) { return "", fmt.Errorf("none") }
	defer func() { stateDir = old }()
	t.Chdir(t.TempDir())
	recordDeny("s", "t", []finding{{uuid: "u"}})
	if es, _ := os.ReadDir("."); len(es) != 0 {
		t.Fatalf("a run without a state directory wrote %d file(s) to the cwd", len(es))
	}
}
