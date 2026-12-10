package main

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The I/O error guards must return the error they were given, not a later,
// different one: each assertion names the real cause.
func TestInsideRepoReturnsTheResolveError(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	if err := os.Symlink(filepath.Join(outside, "nope"), filepath.Join(dir, "dangling")); err != nil {
		t.Skip(err)
	}
	if err := insideRepo(dir, filepath.Join(dir, "dangling")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("dangling link: %v, want the resolve error (not exist)", err)
	}
	if err := os.Mkdir(filepath.Join(dir, "d"), 0o755); err != nil {
		t.Fatal(err)
	}
	gone := filepath.Join(dir, "gone")
	if err := insideRepo(gone, filepath.Join(dir, "d")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing repository dir: %v, want not exist", err)
	}
}

func TestFixToolsDirIsAFileNamesTheCause(t *testing.T) {
	dir := fixtureRepo(t, onePinWorkflow)
	if err := os.WriteFile(filepath.Join(dir, "tools"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	var calls []call
	_, _, err := fixRepo(&bytes.Buffer{}, dir, "m", fakeGo(&calls))
	if err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Errorf("err = %v, want the MkdirAll error (not a directory)", err)
	}
	if len(calls) != 0 {
		t.Errorf("go ran %d time(s) after the side module could not be made", len(calls))
	}
}

func TestFixWorkflowVanishingBeforeWriteIsAnError(t *testing.T) {
	dir := fixtureRepo(t, onePinWorkflow)
	f := filepath.Join(dir, ".github", "workflows", "ci.yml")
	inner := fakeGo(new([]call))
	rm := func(d string, args ...string) error {
		if len(args) > 0 && args[0] == "get" {
			if err := os.Remove(f); err != nil {
				return err
			}
		}
		return inner(d, args...)
	}
	_, _, err := fixRepo(&bytes.Buffer{}, dir, "m", rm)
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("err = %v, want not exist", err)
	}
	if _, serr := os.Stat(f); serr == nil {
		t.Error("the workflow was written back after it vanished")
	}
}
