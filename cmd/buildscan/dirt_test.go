// Copyright (c) the go-fleettools authors.
// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// gitlinkClone is a clone holding a committed submodule checkout at sub.
func gitlinkClone(t *testing.T) (dir, sub string) {
	t.Helper()
	dir = newClone(t, true)
	sub = filepath.Join(dir, "sub")
	write(t, dir, "sub/s.go", "package s\n")
	git(t, sub, "init", "-q")
	git(t, sub, "add", "-A")
	git(t, sub, "commit", "-q", "-m", "s")
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "sub")
	if why, err := treeDirt(dir); why != "" || err != nil {
		t.Fatalf("control: %q %v", why, err)
	}
	return dir, sub
}

// A question git did not answer is not a clean tree, whichever it was.
func TestTreeDirtCouldNotLookIsNotClean(t *testing.T) {
	dir, sub := gitlinkClone(t)
	old := dirtGit
	t.Cleanup(func() { dirtGit = old })
	for name, q := range map[string]struct{ dir, arg string }{
		"untracked":            {dir, ":/"},
		"flags":                {dir, "-v"},
		"ignored":              {dir, "--ignored"},
		"staged":               {dir, "-s"},
		"the gitlink in HEAD":  {dir, "ls-tree"},
		"the submodule's HEAD": {sub, "rev-parse"},
		"the submodule status": {sub, "status"},
		"inside the submodule": {sub, "-v"},
	} {
		t.Run(name, func(t *testing.T) {
			dirtGit = func(d string, args ...string) (string, error) {
				if d == q.dir && slices.Contains(args, q.arg) {
					return "", errors.New("git did not answer")
				}
				return old(d, args...)
			}
			if why, err := treeDirt(dir); err == nil {
				t.Errorf("why = %q, want an error", why)
			}
		})
	}
}

// Under ignore=all, status says nothing of a gitlink that moved.
func TestASubmoduleAtAnotherCommitIsNotClean(t *testing.T) {
	for name, stage := range map[string]bool{"checked out": false, "staged": true} {
		t.Run(name, func(t *testing.T) {
			dir, sub := gitlinkClone(t)
			git(t, dir, "config", "-f", ".gitmodules", "submodule.sub.path", "sub")
			git(t, dir, "config", "-f", ".gitmodules", "submodule.sub.url", "./sub")
			git(t, dir, "config", "-f", ".gitmodules", "submodule.sub.ignore", "all")
			git(t, dir, "add", ".gitmodules")
			git(t, dir, "commit", "-q", "-m", "ignore")
			write(t, sub, "t.go", "package s\n")
			git(t, sub, "add", "-A")
			git(t, sub, "commit", "-q", "-m", "t")
			want := "checked out at another commit"
			if stage {
				// -f: newer git does not add an ignored submodule otherwise.
				git(t, dir, "add", "-f", "sub")
				want = "staged at another commit"
			}
			why, err := treeDirt(dir)
			if err != nil || !strings.Contains(why, want) {
				t.Errorf("%q %v, want %q", why, err, want)
			}
			if tree := cleanTree(dir); tree != "" {
				t.Errorf("cleanTree = %q, want none", tree)
			}
		})
	}
}

// git calls a submodule that is not checked out clean, whatever it holds.
func TestASubmoduleNotCheckedOutMustBeEmpty(t *testing.T) {
	dir, sub := gitlinkClone(t)
	if err := os.RemoveAll(sub); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if why, err := treeDirt(dir); why != "" || err != nil {
		t.Fatalf("empty: %q %v", why, err)
	}
	write(t, dir, "sub/x.go", "package s\n")
	why, err := treeDirt(dir)
	if err != nil || !strings.Contains(why, "not checked out but holds files") {
		t.Errorf("%q %v", why, err)
	}
}

// An ignored nested repository is named as "dir/": it is walked.
// Declared before the walk test below: a directory that is listed but cannot be
// read reaches the callback with an entry and an error, so only the error check
// keeps it from being taken for an empty one.
func TestAnUnreadableIgnoredDirectoryIsNotHarmless(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "shut/sub/a.go", "package a\n")
	sub := filepath.Join(dir, "shut", "sub")
	if err := os.Chmod(sub, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(sub, 0o700) })
	if _, err := os.ReadDir(sub); err == nil {
		t.Skip("this user or system reads a directory without permission bits")
	}
	in := inputs{dir: dir, embeds: map[string][]string{}}
	if got := in.first("shut/"); got != "shut/" {
		t.Errorf("first(%q) = %q, want the directory itself", "shut/", got)
	}
}

func TestTheWalkOfAnIgnoredDirectory(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "main.go", "package a\n\nimport \"embed\"\n\n//go:embed all:vcs\nvar F embed.FS\n")
	write(t, dir, "vcs/.git/config", "x")
	write(t, dir, "plain/a.go", "package a\n")
	write(t, dir, "mod/m/go.mod", "module m\n")
	write(t, dir, "mod/m/a.go", "package m\n")
	in := inputs{dir: dir, embeds: map[string][]string{}}
	for name, want := range map[string]string{
		"gone/":  "gone/", // cannot be looked at
		"vcs/":   "",      // git's own files
		"plain/": "plain/a.go",
		"mod/":   "", // a module of its own
	} {
		if got := in.first(name); got != want {
			t.Errorf("first(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestWhatABuildReads(t *testing.T) {
	dir := t.TempDir()
	for _, c := range []struct {
		rel          string
		goroot, want bool
	}{
		{"go.mod", false, true},
		{"m/go.sum", false, true},
		{"go.work", false, true},
		{"vendor/modules.txt", false, true},
		{"m/vendor/modules.txt", false, true},
		{"notes/modules.txt", false, false},
		{"bin/x.so", false, true},
		{"bin/x.so", true, false},
		{"pkg/x.a", true, false},
		{"src/x/zdefault.go", true, false},
		{"src/x/zdefault.go", false, true},
		{"src/x/default.go", true, true},
	} {
		in := inputs{dir: dir, goroot: c.goroot, embeds: map[string][]string{}}
		if got := in.reads(c.rel); got != c.want {
			t.Errorf("reads(%q) goroot=%v = %v, want %v", c.rel, c.goroot, got, c.want)
		}
	}
}

// A directory's embed patterns are read once.
func TestEmbedPatternsAreReadOnce(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "e.go", "package a\n\n//go:embed data\nvar V string\n")
	in := inputs{dir: dir, embeds: map[string][]string{}}
	first := in.patterns("")
	if err := os.Remove(filepath.Join(dir, "e.go")); err != nil {
		t.Fatal(err)
	}
	if again := in.patterns(""); !slices.Equal(first, again) || len(again) != 1 {
		t.Errorf("first %q, again %q", first, again)
	}
}

// Only the root module has the checkout's exemptions and exclusions.
func TestVetRulesAreTheRootModulesOnly(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, ".github/workflows/ci.yml", steps("go vet $(go list -e ./... | grep -vE '/x$')"))
	if _, exclude := vetRules(dir, "."); len(exclude) != 1 {
		t.Fatalf("control: exclude = %v", exclude)
	}
	if exempt, exclude := vetRules(dir, "sub"); exempt != nil || exclude != nil {
		t.Errorf("sub: %v %v", exempt, exclude)
	}
}

// Every package excluded runs nothing, which is said and not a silent pass.
func TestExcludingEveryPackageIsSaid(t *testing.T) {
	dir := newClone(t, false)
	c := config{goos: runtime.GOOS, goarch: runtime.GOARCH, dir: "."}
	out, err := vetOnce(c, dir, nil, []*regexp.Regexp{regexp.MustCompile(".")})
	if err != nil || !strings.Contains(string(out), "matched no packages") {
		t.Errorf("%q %v", out, err)
	}
}

// What status leaves out is as dirty for the base as what it shows: the findings
// stay findings, also when git does not answer the question.
func TestWhatStatusHidesKeepsTheFindingsWithoutTouchingTheBase(t *testing.T) {
	check := func(t *testing.T, dir string) {
		t.Helper()
		f, msg, calls, _ := judged(t, dir, []vetFailure{boom})
		if calls != 0 || msg != "" || len(f.vetFail) != 1 {
			t.Fatalf("calls %d msg %q f %+v", calls, msg, f)
		}
	}
	t.Run("an ignored build input", func(t *testing.T) {
		dir := aDiffOnABase(t)
		commit(t, dir, ".gitignore", "gen.go\n")
		write(t, dir, "gen.go", "package a\n")
		check(t, dir)
	})
	t.Run("git did not answer", func(t *testing.T) {
		dir := aDiffOnABase(t)
		old := dirtGit
		t.Cleanup(func() { dirtGit = old })
		dirtGit = func(string, ...string) (string, error) { return "", errors.New("git did not answer") }
		check(t, dir)
	})
}

// A tree the record step could not look at is not recorded, and it says so.
func TestNoRecordWhenTheTreeCouldNotBeLookedAt(t *testing.T) {
	dir := newClone(t, true)
	commit(t, dir, "x_windows.go", "package a\n")
	old := dirtGit
	t.Cleanup(func() { dirtGit = old })
	dirtGit = func(string, ...string) (string, error) { return "", errors.New("git did not answer") }
	var errOut strings.Builder
	recordVet(&errOut, dir, finding{configs: []config{{goos: "windows", goarch: "amd64", dir: "."}}})
	if got := errOut.String(); got != "buildscan: no record: git did not answer\n" {
		t.Errorf("stderr = %q", got)
	}
	if d := decide(pushOf(dir)); !d.deny {
		t.Errorf("a pass was recorded for a tree nobody could look at: %+v", d)
	}
}

// A configuration that names no package names ./...
func TestAConfigurationWithNoPackageBuildsAllOfThem(t *testing.T) {
	built := map[string]bool{}
	markBuilt(built, config{}, "")
	if !built["./..."] {
		t.Errorf("built = %v", built)
	}
}
