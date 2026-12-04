// Copyright (c) the go-fleettools authors.
// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// ⛔ A fork of the Go toolchain is a GOROOT. It may add a GOOS/GOARCH pair, and
// only the toolchain it builds knows that pair: the host `go` refuses it, so no
// vet pass could ever be recorded and the push gate refused (fleettools#547,
// tannevaled/tamago-go: GOOS=tamago GOARCH=s390x).
//
// A GOROOT checkout is recognised by src/make.bash plus src/cmd/dist (the layout
// https://go.dev/doc/install/source builds from: make.bash writes bin/go, and
// the go command finds its GOROOT from where its binary sits, or from $GOROOT).
//
// ⛔ But executing a file a repository holds is executing what its author chose
// (#551, security review). So it is never done by default: only
// `--dir <checkout> --vet --goroot-checkout` runs the checkout's bin/go, and only
// when that file was BUILT here, which git can say: bin/go and pkg/tool must be
// untracked AND ignored (make.bash's outputs are, a clone's files are not), and
// nothing under them may lead out of the checkout. The toolchain then runs
// under an environment neither the host nor the checkout can steer (gorootEnv),
// from the path that was validated, re-checked before every exec.
//
// What is vetted is what the toolchain's own CI vets (`go vet std` run from src/),
// for the host and for each GOOS/GOARCH its workflows name, not every module
// under the root: misc, the _asm/_gen generators and src/cmd are not std.

// gorootNoToolchain is the refusal for a checkout with no built toolchain.
const gorootNoToolchain = "GOROOT checkout without a built toolchain: run src/make.bash, then push"

// isGoroot reports whether dir has the layout of a Go source tree.
func isGoroot(dir string) bool {
	mk, err := os.Stat(filepath.Join(dir, "src", "make.bash"))
	if err != nil || !mk.Mode().IsRegular() {
		return false
	}
	d, err := os.Stat(filepath.Join(dir, "src", "cmd", "dist"))
	return err == nil && d.IsDir()
}

// inside reports whether p, already resolved, is root or below it.
func inside(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	// A root that did not resolve is "" and makes Rel fail: not inside.
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// gorootToolchain returns the checkout's own go command (its resolved path), or
// why it cannot be used (a one-line refusal).
func gorootToolchain(dir string) (tool, why string) {
	tool, _, why = gorootResolve(dir)
	return tool, why
}

// gorootResolve is gorootToolchain plus the file's identity, which gorootRecheck
// compares just before each exec. bin/go must be a regular executable that stays
// inside the checkout once symlinks are resolved (a link to another toolchain
// would vet with the wrong compiler and call it this one), and that git neither
// tracks nor shows as unignored (gorootProvenance).
//
// ⛔ There is NO freshness test. Comparing bin/go's mtime with the HEAD commit
// time was wrong both ways (a README commit forced a rebuild; checking out older
// commits made a stale bin/go pass), and `bin/go version` against VERSION would
// only see a version bump, not source edits. With --goroot-checkout the user
// states that bin/go was built from this tree; the run says which binary it used.
func gorootResolve(dir string) (tool string, fi os.FileInfo, why string) {
	p := filepath.Join(dir, "bin", "go")
	// Stat follows links: absent and dangling are the same answer. Once it has
	// succeeded, resolving the same path cannot fail, so those errors are not read.
	if _, err := os.Stat(p); err != nil {
		return "", nil, gorootNoToolchain
	}
	real, _ := filepath.EvalSymlinks(p)
	root, _ := filepath.EvalSymlinks(dir)
	if !inside(root, real) {
		return "", nil, "GOROOT checkout: bin/go resolves outside the checkout (" + real + "); run src/make.bash, then push"
	}
	fi, err := os.Stat(real)
	if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm()&0o111 == 0 {
		return "", nil, gorootNoToolchain + " (bin/go is not an executable file)"
	}
	if why := gorootProvenance(dir, root); why != "" {
		return "", nil, why
	}
	if why := gorootGoEnv(dir); why != "" {
		return "", nil, why
	}
	return real, fi, ""
}

// gorootGoEnvKeys are what a GOROOT's go.env legitimately holds (its defaults for
// the module proxy, the checksum database and the toolchain switch); gorootEnv
// replaces all three, so their values are never read.
var gorootGoEnvKeys = map[string]bool{"GOPROXY": true, "GOSUMDB": true, "GOTOOLCHAIN": true}

// gorootGoEnv refuses a $GOROOT/go.env that sets anything else. GOENV=off turns
// off the user's go/env file, not this one, and the go command takes any setting
// of the go command from it (CC, CXX, GOEXPERIMENT, GONOSUMDB ...): a tracked
// go.env would choose the C compiler cgo runs.
func gorootGoEnv(dir string) string {
	b, err := os.ReadFile(filepath.Join(dir, "go.env"))
	if errors.Is(err, fs.ErrNotExist) {
		return "" // no go.env, nothing to steer
	}
	if err != nil {
		return "GOROOT checkout: go.env cannot be read (" + oneLine(err) + "), so nothing says it steers nothing"
	}
	for _, ln := range strings.Split(string(b), "\n") {
		ln = strings.TrimSpace(ln)
		if ln == "" || strings.HasPrefix(ln, "#") {
			continue
		}
		k, _, _ := strings.Cut(ln, "=")
		if k = strings.TrimSpace(k); !gorootGoEnvKeys[k] {
			return "GOROOT checkout: go.env sets " + k + ", which would steer the toolchain this run executes (only GOPROXY, GOSUMDB and GOTOOLCHAIN are accepted there)"
		}
	}
	return ""
}

// gorootProvenance refuses a toolchain git does not show as built here: bin/go
// (and pkg/tool, where go finds vet, compile, asm and cgo) must be untracked and
// ignored, and nothing under pkg/tool may resolve outside the checkout. Where git
// cannot read the directory there is no provenance to read, which is a refusal.
func gorootProvenance(dir, root string) string {
	// Fails CLOSED: with the flag given, a repository git cannot read ("not a
	// repository", dubious ownership, a damaged .git) says nothing about where
	// bin/go came from.
	if _, err := gitIn(dir, "rev-parse", "--show-toplevel"); err != nil {
		return "GOROOT checkout: git cannot read " + dir + " (" + oneLine(err) + "), so nothing says bin/go was built here"
	}
	const fix = "; run src/make.bash, then push"
	if why := gorootLinks(dir, root); why != "" {
		return why + fix
	}
	if why := gorootTracked(dir); why != "" {
		return why
	}
	for _, rel := range []string{"bin/go", "pkg/tool"} {
		if rel == "pkg/tool" {
			if _, err := os.Lstat(filepath.Join(dir, "pkg", "tool")); err != nil {
				continue
			}
		}
		switch ignored(dir, rel) {
		case 0:
		case 1:
			return "GOROOT checkout: " + rel + " is not ignored by git, so it is not what src/make.bash writes"
		default:
			return "GOROOT checkout: git cannot say whether " + rel + " is ignored"
		}
	}
	return ""
}

// gorootTracked judges the FILE, not a spelling: on a case-insensitive volume
// (the macOS default, Windows) a tracked BIN/go or bin/GO is the file bin/go
// opens, while git's pathspecs and ignore rules are case-sensitive. So every
// tracked path is folded: one that folds to bin (a link or a submodule), bin/go,
// pkg, pkg/tool or anything under them is a toolchain that arrived with the
// repository. Case-sensitive volumes are refused too, which costs nothing.
func gorootTracked(dir string) string {
	out, err := gitIn(dir, "ls-files", "-z")
	if err != nil {
		return "GOROOT checkout: git cannot say whether bin/go is tracked (" + oneLine(err) + ")"
	}
	for _, p := range strings.Split(out, "\x00") {
		l := strings.ToLower(strings.TrimSpace(p))
		rel := ""
		switch {
		case l == "bin", l == "bin/go", strings.HasPrefix(l, "bin/go/"):
			rel = "bin/go"
		case l == "pkg", l == "pkg/tool", strings.HasPrefix(l, "pkg/tool/"):
			rel = "pkg/tool"
		default:
			continue
		}
		return "GOROOT checkout: " + rel + " is tracked by git (as " + strings.TrimSpace(p) +
			"), so it arrived with the repository and was not built here"
	}
	return ""
}

// ignored runs `git check-ignore -q`: 0 ignored, 1 not ignored, 2 unreadable.
func ignored(dir, rel string) int {
	err := exec.Command("git", "-C", dir, "check-ignore", "-q", "--", rel).Run()
	var ee *exec.ExitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &ee) && ee.ExitCode() == 1:
		return 1
	}
	return 2
}

// gorootLinks refuses a pkg/tool, pkg/tool/<os_arch> or pkg/tool/<os_arch>/<tool>
// that resolves outside the checkout: go runs those, and a link to another
// toolchain's is the same defect as a bin/go that leaves it.
func gorootLinks(dir, root string) string {
	check := func(p string) string {
		real, err := filepath.EvalSymlinks(p)
		if err != nil || !inside(root, real) {
			rel, _ := filepath.Rel(dir, p)
			return "GOROOT checkout: " + filepath.ToSlash(rel) + " resolves outside the checkout (" + real + ")"
		}
		return ""
	}
	top := filepath.Join(dir, "pkg", "tool")
	if _, err := os.Lstat(top); err != nil {
		return ""
	}
	if why := check(top); why != "" {
		return why
	}
	plats, _ := os.ReadDir(top)
	for _, pl := range plats {
		pp := filepath.Join(top, pl.Name())
		if why := check(pp); why != "" {
			return why
		}
		tools, _ := os.ReadDir(pp)
		for _, tl := range tools {
			if why := check(filepath.Join(pp, tl.Name())); why != "" {
				return why
			}
		}
	}
	return ""
}

// gorootRecheck is called just before each exec of the validated tool: the
// check and the use are otherwise two lookups of one path.
func gorootRecheck(tool string, fi os.FileInfo) error {
	now, err := os.Lstat(tool)
	if err != nil {
		return fmt.Errorf("GOROOT checkout: %s is gone since it was validated: %v", tool, err)
	}
	if !os.SameFile(fi, now) || now.Size() != fi.Size() || !now.ModTime().Equal(fi.ModTime()) {
		return fmt.Errorf("GOROOT checkout: %s changed since it was validated", tool)
	}
	return nil
}

// gorootEnv is the environment the checkout's toolchain runs under. What steers
// which toolchain answers, or what it runs, is replaced: GOTOOLCHAIN=local (the
// environment outranks the user's go/env file and the checkout's go.env, and a
// switch would hand the work to another toolchain), GOENV=off, GOROOT=<dir>, no
// GOROOT_FINAL, and GOFLAGS set to the build's default (-toolexec, -vettool and
// -overlay cannot come from the host or from go.env; an EMPTY GOFLAGS would fall
// through to go.env, which is why it carries a harmless value).
func gorootEnv(env []string, dir string) []string {
	out := make([]string, 0, len(env)+4)
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		switch k {
		case "GOTOOLCHAIN", "GOFLAGS", "GOENV", "GOROOT", "GOROOT_FINAL", "GOPROXY", "GOSUMDB":
			continue
		}
		out = append(out, kv)
	}
	// GOPROXY and GOSUMDB off: a std vet fetches nothing, and the checkout's go.env
	// (gorootGoEnv accepts only these keys there) cannot point them elsewhere.
	return append(out, "GOTOOLCHAIN=local", "GOENV=off", "GOROOT="+dir, "GOFLAGS=-buildvcs=auto", "GOPROXY=off", "GOSUMDB=off")
}

// announceGoroot says on stderr what a GOROOT checkout is vetted with: the
// host go (the flag was not given, bin/go is NOT executed), the checkout's
// toolchain, or the refusal. Nothing for a repository that is not a GOROOT.
func announceGoroot(stderr io.Writer, dir string, optedIn bool) {
	if !isGoroot(dir) {
		return
	}
	if !optedIn {
		fmt.Fprintf(stderr, "buildscan: GOROOT checkout %s: its bin/go is NOT executed (a repository does not choose what runs here), "+
			"so the vet is judged by the host go; to vet with the checkout's own toolchain once you built it: buildscan --dir %s --vet --goroot-checkout\n", dir, dir)
		return
	}
	if tool, why := gorootToolchain(dir); why != "" {
		fmt.Fprintf(stderr, "buildscan: %s\n", why)
	} else {
		fmt.Fprintf(stderr, "buildscan: GOROOT checkout: vetting with %s (GOROOT=%s)\n", tool, dir)
	}
}

// gorootBuild says a changed path is something a toolchain compiles or is built
// from: Go, assembly, C sources and headers, go.mod/go.sum/go.env/VERSION, the
// build scripts, and the workflows. Anything else (documentation, data) is not.
func gorootBuild(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".go", ".s", ".c", ".h", ".bash", ".bat", ".rc", ".mod", ".sum", ".env", ".yml", ".yaml":
		return true
	}
	switch filepath.Base(path) {
	case "VERSION", "go.env", "Makefile":
		return true
	}
	return strings.HasPrefix(path, ".github/")
}

// gorootHits is the gate's view of a GOROOT checkout: the toolchain judges its
// own source, so a change to anything it compiles or is built from (gorootBuild)
// in the pushed range needs a vet pass, not only the files this tool can classify
// as platform-specific. The refusal then does not depend on the file mix (a push
// of one assembly file and a workflow was refused while a push touching other
// files passed). A push that changes no such file needs none. An unreadable range
// is an error, for the gate to say NOT JUDGED.
func gorootHits(top, base string) ([]string, error) {
	// -z: a path git would quote (a non-ASCII name) must reach gorootBuild unquoted.
	list, err := gitIn(top, "diff", "-z", "--name-only", "--diff-filter=AMCRD", base, "HEAD")
	if err != nil {
		return nil, err
	}
	n := 0
	for _, p := range strings.Split(list, "\x00") {
		if p = strings.TrimSpace(p); p != "" && gorootBuild(p) {
			n++
		}
	}
	if n == 0 {
		return nil, nil
	}
	return []string{fmt.Sprintf("%d changed file(s) (GOROOT checkout: judged by its own toolchain, whatever the files are)", n)}, nil
}

// maxGorootPairs bounds the GOOS/GOARCH pairs a pushed workflow can make this
// run execute: each is a full `vet std` of a real toolchain.
const maxGorootPairs = 32

// gorootExecTimeout is the deadline of one execution of the checkout's toolchain.
// A variable so a test can shorten it.
var gorootExecTimeout = 30 * time.Minute

// gooSPKGNeeded says, from the checkout's source and this host and not from what
// the toolchain prints, that the toolchain would refuse the pair: the fork's
// src/cmd/go/internal/goos/goos.go fatals for GOOS=tamago without a GOOSPKG unless
// the host is linux on one of the architectures it carries a runtime/goos for.
// A toolchain without that file has no such refusal.
func gooSPKGNeeded(dir, goos, goarch string) bool {
	if goos != "tamago" || os.Getenv("GOOSPKG") != "" {
		return false
	}
	// A file that cannot be read holds no such sentence: the read error and the
	// absent sentence are the same answer.
	src, _ := os.ReadFile(filepath.Join(dir, "src", "cmd", "go", "internal", "goos", "goos.go"))
	if !strings.Contains(string(src), "unsupported without external GOOSPKG") {
		return false
	}
	if runtime.GOOS == "linux" {
		switch goarch {
		case "amd64", "arm", "arm64", "loong64", "riscv64", "s390x":
			return false
		}
	}
	return true
}

// vetGoroot vets a GOROOT checkout the way its own CI does: `bin/go vet std` run
// from src/, with the checkout's toolchain, for the host and for each GOOS/GOARCH
// pair the workflows name (at most maxGorootPairs). A pair the toolchain would
// refuse on this host for want of a GOOSPKG the workflow does not set (and this
// tool cannot read) is not run: it is returned as unjudged and said NOT JUDGED in
// one loud line. It is neither a failure nor a pass: a record lists it as unjudged
// and never among the passed ones.
func vetGoroot(f finding, dir string, stderr io.Writer) (fails []vetFailure, unjudged []string) {
	tool, fi, why := gorootResolve(dir)
	if why != "" {
		return []vetFailure{{module: ".", err: why}}, nil
	}
	cfgs := []config{{goos: runtime.GOOS, goarch: runtime.GOARCH, native: true}}
	for _, c := range f.configs {
		if c.goos != "" && c.goarch != "" {
			cfgs = append(cfgs, config{goos: c.goos, goarch: c.goarch, where: c.where})
		}
	}
	var todo []config
	done := map[string]bool{}
	for _, c := range cfgs {
		if pair := c.goos + "/" + c.goarch; !done[pair] {
			done[pair] = true
			todo = append(todo, c)
		}
	}
	if len(todo) > maxGorootPairs {
		return []vetFailure{{module: ".", err: fmt.Sprintf("GOROOT checkout: the workflows name %d distinct GOOS/GOARCH pairs, above the %d this run executes the checkout's toolchain for; nothing was run",
			len(todo), maxGorootPairs)}}, nil
	}
	for _, c := range todo {
		pair := c.goos + "/" + c.goarch
		if gooSPKGNeeded(dir, c.goos, c.goarch) {
			fmt.Fprintf(stderr, "buildscan: NOT JUDGED: %s (the toolchain refuses this GOOS on %s/%s without an external GOOSPKG the workflow does not set); it is recorded as NOT JUDGED, never as passed\n",
				pair, runtime.GOOS, runtime.GOARCH)
			unjudged = append(unjudged, pair)
			continue
		}
		c.tests, c.pkgs = true, []string{"std"}
		c.goroot, c.gorootTool, c.gorootFI = dir, tool, fi
		if b, err := vetOnce(c, filepath.Join(dir, "src"), nil, nil); err != nil {
			fails = append(fails, vetFailure{cfg: c, module: "src (std)", err: firstError(string(b), err)})
		}
	}
	return fails, unjudged
}
