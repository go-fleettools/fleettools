// Copyright (c) the go-fleettools authors.
// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"os"
	"path/filepath"
	"testing"
)

// A relative state directory would write into whatever directory the hook runs
// in (a repository, in the test that left two files committed): it is refused.
func TestRelativeStateDirIsRefused(t *testing.T) {
	t.Chdir(t.TempDir())
	old := stateDir
	defer func() { stateDir = old }()
	for _, rel := range []string{"", ".", "state", filepath.Join("a", "b")} {
		stateDir = func() (string, error) { return rel, nil }
		if p, ok := statePath("s"); ok || p != "" {
			t.Errorf("statePath(%q) = %q, %v", rel, p, ok)
		}
		if p := denyLogPath(); p != "" {
			t.Errorf("denyLogPath(%q) = %q", rel, p)
		}
	}
	dir := t.TempDir()
	stateDir = func() (string, error) { return dir, nil }
	if _, ok := statePath("s"); !ok {
		t.Error("an absolute state directory was refused")
	}
	if p := denyLogPath(); p != filepath.Join(dir, "denials.jsonl") {
		t.Errorf("denyLogPath = %q", p)
	}
}

// The tests leave nothing in the package directory (ee03df6 committed
// denials.jsonl and sessions/s.json from there).
func TestPackageDirectoryStaysClean(t *testing.T) {
	for _, p := range []string{"denials.jsonl", "sessions"} {
		if _, err := os.Stat(p); err == nil {
			t.Errorf("%s exists in the package directory", p)
		}
	}
}
