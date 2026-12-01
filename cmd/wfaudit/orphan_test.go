package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The YAML guard skips a file; no side module may be made, reported or
// committed for a pin that no written file uses (re-review of #519).
func TestGuardLeavesNoOrphanModule(t *testing.T) {
	wf := jobWith("      - uses: actions/checkout@v7\n      - run: \"go run example.com/m/cmd/t@v1.0.0 ./...\"\n")
	dir := fixtureRepo(t, wf)
	var out bytes.Buffer
	changed, _, err := fixRepo(&out, dir, "github.com/o/r", fakeGo(new([]call)))
	if err != nil {
		t.Fatal(err)
	}
	if len(changed) != 0 {
		t.Errorf("workflow left alone but changed = %v; out %q", changed, out.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "tools")); err == nil {
		t.Errorf("tools/ was created for a rewrite that was not written")
	}
	if !strings.Contains(out.String(), "nothing fixed: every step was left alone") {
		t.Errorf("no verdict when every file was dropped; out %q", out.String())
	}
}

// One file parses and one does not: only the parsing one gets its module.
func TestGuardKeepsTheModuleOfAWrittenFile(t *testing.T) {
	dir := fixtureRepo(t, jobWith("      - uses: actions/checkout@v7\n      - run: go run example.com/m/cmd/a@v1.0.0 ./...\n"))
	bad := jobWith("      - uses: actions/checkout@v7\n      - run: \"go run example.com/m/cmd/b@v2.0.0 ./...\"\n")
	if err := os.WriteFile(filepath.Join(dir, ".github", "workflows", "bad.yml"), []byte(bad), 0o644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	changed, _, err := fixRepo(&out, dir, "github.com/o/r", fakeGo(new([]call)))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"tools/a/go.mod": true, "tools/a/go.sum": true, ".github/workflows/ci.yml": true}
	if len(changed) != len(want) {
		t.Fatalf("changed = %v, want %v", changed, want)
	}
	for _, c := range changed {
		if !want[c] {
			t.Errorf("unexpected %s in %v", c, changed)
		}
	}
}
