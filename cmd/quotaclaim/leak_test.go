package main

import (
	"fmt"
	"os"
	"reflect"
	"testing"
)

// TestMain runs every test with a throw-away working directory and fails the
// package if the source directory changed. A denial log written to a relative
// path (as a mutant of denyLogPath does) lands in the cwd: this once committed
// cmd/quotaclaim/denials.jsonl. Tests must redirect stateDir to t.TempDir().
func TestMain(m *testing.M) {
	pkg, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(os.Stderr, "getwd:", err)
		os.Exit(2)
	}
	before := listDir(pkg)
	code := m.Run()
	if after := listDir(pkg); !reflect.DeepEqual(before, after) {
		fmt.Fprintf(os.Stderr, "FAIL: the run left files in the package directory: before %v, after %v\n", before, after)
		code = 1
	}
	os.Exit(code)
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
