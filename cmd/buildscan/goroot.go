// Copyright (c) the go-fleettools authors.
// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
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
// It is vetted with <checkout>/bin/go and GOROOT=<checkout>, and the run says
// so; without that binary, or with one that cannot be trusted, it is refused
// with one loud line, never passed.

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

// gorootToolchain returns the checkout's own go command, or why it cannot be
// used (a one-line refusal). bin/go must be a regular executable that stays
// inside the checkout once symlinks are resolved: a link to another toolchain
// would vet with the wrong compiler and call it this one. It must also be at
// least as new as the HEAD commit, or it was built from older source.
func gorootToolchain(dir string) (tool, why string) {
	p := filepath.Join(dir, "bin", "go")
	// Stat follows links: absent and dangling are the same answer. Once it has
	// succeeded, resolving the same path cannot fail, so those errors are not read.
	fi, err := os.Stat(p)
	if err != nil {
		return "", gorootNoToolchain
	}
	real, _ := filepath.EvalSymlinks(p)
	root, _ := filepath.EvalSymlinks(dir)
	// A root that did not resolve is "" and makes Rel fail: refused here too.
	if rel, err := filepath.Rel(root, real); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", "GOROOT checkout: bin/go resolves outside the checkout (" + real + "); run src/make.bash, then push"
	}
	if !fi.Mode().IsRegular() || fi.Mode().Perm()&0o111 == 0 {
		return "", gorootNoToolchain + " (bin/go is not an executable file)"
	}
	// Staleness is judged only where the commit time can be read: a checkout that
	// is not a repository has no HEAD to be older than.
	if out, err := gitIn(dir, "log", "-1", "--format=%ct", "HEAD"); err == nil {
		if sec, err := strconv.ParseInt(strings.TrimSpace(out), 10, 64); err == nil && fi.ModTime().Before(time.Unix(sec, 0)) {
			return "", "GOROOT checkout: bin/go is older than HEAD; run src/make.bash, then push"
		}
	}
	return p, ""
}

// announceGoroot says on stderr which toolchain a GOROOT checkout is vetted
// with, or the refusal. Nothing for a repository that is not a GOROOT.
func announceGoroot(stderr io.Writer, dir string) {
	if !isGoroot(dir) {
		return
	}
	if tool, why := gorootToolchain(dir); why != "" {
		fmt.Fprintf(stderr, "buildscan: %s\n", why)
	} else {
		fmt.Fprintf(stderr, "buildscan: GOROOT checkout: vetting with %s (GOROOT=%s)\n", tool, dir)
	}
}

// gorootHits is the gate's view of a GOROOT checkout: the toolchain judges its
// own source, so EVERY change in the pushed range needs a vet pass, not only the
// files this tool can classify as platform-specific. The refusal then does not
// depend on the file mix (a push of one assembly file and a workflow was refused
// while a push touching other files passed).
func gorootHits(top, base string) []string {
	list, err := gitIn(top, "diff", "--name-only", "--diff-filter=AMCRD", base, "HEAD")
	if err != nil || strings.TrimSpace(list) == "" {
		return nil
	}
	n := len(strings.Fields(list))
	return []string{fmt.Sprintf("%d changed file(s) (GOROOT checkout: judged by its own toolchain, whatever the files are)", n)}
}
