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
		// the repository check now runs before MkdirAll (security round 6), so the
		// lstat error names the cause where the mkdir error used to
		t.Errorf("err = %v, want an error naming 'not a directory'", err)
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

// A side module directory that is a symlink leaving the repository is refused
// by the containment check after MkdirAll (fix.go insideRepo on mdir).
func TestFixSideModuleSymlinkedOutsideIsRefused(t *testing.T) {
	probe := fixtureRepo(t, onePinWorkflow)
	if _, _, err := fixRepo(&bytes.Buffer{}, probe, "m", fakeGo(new([]call))); err != nil {
		t.Fatal(err)
	}
	ents, err := os.ReadDir(filepath.Join(probe, "tools"))
	if err != nil || len(ents) == 0 {
		t.Fatalf("no side module made: %v", err)
	}
	dir := fixtureRepo(t, onePinWorkflow)
	outside := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "tools"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if err := os.Symlink(outside, filepath.Join(dir, "tools", e.Name())); err != nil {
			t.Skip(err)
		}
	}
	var calls []call
	_, _, err = fixRepo(&bytes.Buffer{}, dir, "m", fakeGo(&calls))
	if err == nil || !strings.Contains(err.Error(), "outside the repository") {
		t.Errorf("err = %v, want the containment refusal", err)
	}
	if len(calls) != 0 {
		t.Errorf("go ran %d time(s) in a directory outside the repository", len(calls))
	}
}

// go.sum (and go.mod) of a side module that is a symlink is refused, both when
// it is there before go runs and when a go command leaves it behind.
func TestFixSideModuleFileSymlinksAreRefused(t *testing.T) {
	probe := fixtureRepo(t, onePinWorkflow)
	if _, _, err := fixRepo(&bytes.Buffer{}, probe, "m", fakeGo(new([]call))); err != nil {
		t.Fatal(err)
	}
	ents, err := os.ReadDir(filepath.Join(probe, "tools"))
	if err != nil || len(ents) == 0 {
		t.Fatalf("no side module made: %v", err)
	}
	name := ents[0].Name()
	for _, when := range []string{"before", "after-mod-init", "after-get"} {
		for _, file := range []string{"go.mod", "go.sum"} {
			dir := fixtureRepo(t, onePinWorkflow)
			target := filepath.Join(t.TempDir(), "victim")
			link := filepath.Join(dir, "tools", name, file)
			plant := func() {
				_ = os.MkdirAll(filepath.Dir(link), 0o755)
				_ = os.Remove(link)
				if err := os.Symlink(target, link); err != nil {
					t.Skip(err)
				}
			}
			if when == "before" {
				plant()
			}
			inner := fakeGo(new([]call))
			run := func(d string, args ...string) error {
				err := inner(d, args...)
				switch {
				case when == "after-mod-init" && len(args) > 1 && args[1] == "init",
					when == "after-get" && len(args) > 0 && args[0] == "get":
					plant()
				}
				return err
			}
			_, _, err := fixRepo(&bytes.Buffer{}, dir, "m", run)
			if err == nil || !strings.Contains(err.Error(), "symlink") {
				t.Errorf("%s %s symlinked: err = %v, want the symlink refusal", when, file, err)
			}
			if _, serr := os.Lstat(target); serr == nil {
				t.Errorf("%s %s: a file outside the repository was created", when, file)
			}
		}
	}
}
