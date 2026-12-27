// Copyright (c) the go-fleettools authors.
// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
)

// A pass is filed under HEAD's tree, so the bytes the vet read must be HEAD's.
// ⛔ Plain `git status --porcelain` does not say that: it is silent about ignored
// files, about untracked ones under status.showUntrackedFiles=no, about files
// marked assume-unchanged or skip-worktree, and about a submodule set to
// ignore=all. Every caller asks plain status first, in its own guard; treeDirt
// asks by name for each thing status can leave out.
//
// ⚠ Not seen, and stated rather than guessed at: an edit made and reverted while
// the vet ran; bytes outside the repository (a `replace` to a sibling directory,
// an ignored symlink to a directory); what a clean/eol filter rewrites; an edit
// that keeps the size and times git caches. A private checkout of HEAD would
// close some of these and break the `replace`, the submodules (not populated in a
// new worktree) and every repository whose findings are read from the working
// tree before committing, so the cases are closed one by one instead.

// dirtGit is how treeDirt asks git; a test makes one question fail.
var dirtGit = gitIn

// treeDirt says why the bytes under dir may not be HEAD's although plain
// `git status --porcelain` is silent, "" when nothing says so. ⛔ It does not
// repeat that status: the caller asks it first. An error is "could not look",
// which is not clean.
func treeDirt(dir string) (string, error) {
	// status.showUntrackedFiles=no hides these from status; ":/" is the whole
	// repository, as status is.
	untracked, err := dirtGit(dir, "ls-files", "-z", "--others", "--exclude-standard", "--", ":/")
	if err != nil {
		return "", err
	}
	if name, _, _ := strings.Cut(untracked, "\x00"); name != "" {
		return "the untracked file " + name + " is an uncommitted change, so this pass describes bytes HEAD does not hold", nil
	}
	flags, err := dirtGit(dir, "ls-files", "-z", "-v")
	if err != nil {
		return "", err
	}
	for _, e := range strings.Split(flags, "\x00") {
		tag, name, ok := strings.Cut(e, " ")
		if !ok || tag == "" {
			continue
		}
		// Lower case is assume-unchanged, S is skip-worktree.
		if r := rune(tag[0]); r == 'S' || unicode.IsLower(r) {
			return name + " is marked assume-unchanged or skip-worktree, so git does not see whether it is HEAD's", nil
		}
	}
	ignored, err := dirtGit(dir, "ls-files", "-z", "--others", "--ignored", "--exclude-standard")
	if err != nil {
		return "", err
	}
	in := inputs{dir: dir, goroot: isGoroot(dir), embeds: map[string][]string{}}
	for _, name := range strings.Split(ignored, "\x00") {
		if found := in.first(name); found != "" {
			return "the ignored file " + found + " can be read by the build and HEAD does not hold it", nil
		}
	}
	return submoduleDirt(dir)
}

// submoduleDirt asks each submodule the same questions: what it ignores or has
// marked is invisible from above.
func submoduleDirt(dir string) (string, error) {
	staged, err := dirtGit(dir, "ls-files", "-z", "-s")
	if err != nil {
		return "", err
	}
	for _, e := range strings.Split(staged, "\x00") {
		meta, name, ok := strings.Cut(e, "\t")
		if !ok || !strings.HasPrefix(meta, "160000 ") {
			continue
		}
		// ignore=all hides a gitlink staged or checked out at another commit.
		sha := strings.Fields(meta)[1]
		head, err := dirtGit(dir, "ls-tree", "HEAD", "--", name)
		if err != nil {
			return "", err
		}
		if !strings.Contains(head, sha) {
			return "the submodule " + name + " is staged at another commit than HEAD records", nil
		}
		sub := filepath.Join(dir, filepath.FromSlash(name))
		if _, err := os.Lstat(filepath.Join(sub, ".git")); err != nil {
			// Not checked out: git calls it clean whatever it holds.
			if ents, _ := os.ReadDir(sub); len(ents) > 0 {
				return "the submodule " + name + " is not checked out but holds files", nil
			}
			continue
		}
		at, err := dirtGit(sub, "rev-parse", "HEAD")
		if err != nil {
			return "", err
		}
		if strings.TrimSpace(at) != sha {
			return "the submodule " + name + " is checked out at another commit than HEAD records", nil
		}
		// The submodule is a tree of its own: plain status, then the rest.
		st, err := dirtGit(sub, "status", "--porcelain")
		if err != nil {
			return "", err
		}
		if strings.TrimSpace(st) != "" {
			return "in the submodule " + name + ": uncommitted changes", nil
		}
		why, err := treeDirt(sub)
		if err != nil {
			return "", err
		}
		if why != "" {
			return "in the submodule " + name + ": " + why, nil
		}
	}
	return "", nil
}

// inputs decides which ignored files a build can read.
type inputs struct {
	dir    string
	goroot bool
	embeds map[string][]string // directory -> its //go:embed patterns
}

// buildExts are the files cmd/go compiles or links from a package directory.
var buildExts = setOf(".go", ".s", ".S", ".sx", ".c", ".h", ".cc", ".cpp", ".cxx", ".hh", ".hpp", ".hxx",
	".m", ".mm", ".f", ".F", ".for", ".f90", ".swig", ".swigcxx", ".syso", ".a", ".o", ".so", ".dylib")

// first is name, or the first file under it (git names a nested repository as
// "dir/"), that the build can read; "" for none.
func (in inputs) first(name string) string {
	if !strings.HasSuffix(name, "/") {
		if name != "" && in.reads(name) {
			return name
		}
		return ""
	}
	found := ""
	root := filepath.Join(in.dir, filepath.FromSlash(name))
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		rel, rerr := filepath.Rel(in.dir, p)
		switch {
		case err != nil || rerr != nil:
			found = name // what cannot be looked at is not known to be harmless
			return fs.SkipAll
		case d.IsDir() && d.Name() == ".git":
			return fs.SkipDir
		case d.IsDir():
			if _, e := os.Stat(filepath.Join(p, "go.mod")); e == nil {
				return fs.SkipDir // a module of its own
			}
		case in.reads(filepath.ToSlash(rel)):
			found = filepath.ToSlash(rel)
			return fs.SkipAll
		}
		return nil
	})
	return found
}

// reads reports whether the build can read the ignored file rel (slash-separated).
func (in inputs) reads(rel string) bool {
	base := path.Base(rel)
	// The workflows say which lanes run and which checks are off.
	if strings.HasPrefix(rel, ".github/") {
		return strings.HasSuffix(base, ".yml") || strings.HasSuffix(base, ".yaml")
	}
	// What make.bash leaves in a Go toolchain checkout, which its CI builds too.
	if in.goroot && (strings.HasPrefix(rel, "bin/") || strings.HasPrefix(rel, "pkg/") ||
		strings.HasPrefix(base, "z") && strings.HasSuffix(base, ".go")) {
		return false
	}
	if in.embedded(rel) {
		return true
	}
	// cmd/go ignores what starts with "." or "_".
	for _, part := range strings.Split(rel, "/") {
		if strings.HasPrefix(part, ".") || strings.HasPrefix(part, "_") {
			return false
		}
	}
	switch {
	case base == "go.mod", base == "go.sum", base == "go.work":
		return true
	case rel == "vendor/modules.txt", strings.HasSuffix(rel, "/vendor/modules.txt"):
		return true
	}
	return buildExts[path.Ext(base)]
}

var embedRE = regexp.MustCompile(`(?m)^\s*//go:embed\s+(.+)$`)

// embedded reports whether a //go:embed of a directory above rel takes it in.
func (in inputs) embedded(rel string) bool {
	parts := strings.Split(rel, "/")
	for i := range parts {
		for _, pat := range in.patterns(strings.Join(parts[:i], "/")) {
			// A pattern naming a directory embeds everything under it.
			for j := i + 1; j <= len(parts); j++ {
				if ok, _ := path.Match(pat, strings.Join(parts[i:j], "/")); ok {
					return true
				}
			}
		}
	}
	return false
}

// patterns are the //go:embed patterns of the Go files of the directory d.
func (in inputs) patterns(d string) []string {
	if p, ok := in.embeds[d]; ok {
		return p
	}
	var out []string
	full := filepath.Join(in.dir, filepath.FromSlash(d))
	ents, _ := os.ReadDir(full)
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") {
			continue
		}
		src, _ := os.ReadFile(filepath.Join(full, e.Name()))
		for _, m := range embedRE.FindAllStringSubmatch(string(src), -1) {
			for _, f := range strings.Fields(m[1]) {
				out = append(out, strings.TrimPrefix(strings.Trim(f, "\"`"), "all:"))
			}
		}
	}
	in.embeds[d] = out
	return out
}
