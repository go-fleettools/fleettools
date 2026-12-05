package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// ⛔ A pass is a statement about what a push ADDS. `--vet` recorded nothing when
// the tree already had findings, so a clean diff on top of a base with two
// inherited ones was refused for ever (go-simd, 2026-12-05): the author could
// not fix what the diff did not touch. A finding that the merge-base tree has
// too -- same configuration, same module, same message once the directory is
// taken out of it -- is INHERITED: it is printed as such, filed in the record,
// and does not stop the pass. Anything this cannot read (no merge-base, a base
// tree that cannot be checked out) keeps every finding, so the refusal stays.

// vetBase vets the base tree; replaceable by a test.
var vetBase = vetAll

// noGoRE is cmd/go's NoGoError text for a package whose files are all excluded
// by build constraints (cmd/go/internal/load.NoGoError.Error). It is what an
// EXPLICIT package list gets for a configuration no file of that package
// belongs to; a `./...` pattern would have skipped the package in silence.
var noGoRE = regexp.MustCompile(`^package \S+: build constraints exclude all Go files in `)

// noGoOnly reports whether every complaint in a vet/build output is a NoGoError
// for build constraints. "No file for this GOOS/GOARCH" is a configuration the
// package does not take part in, not a build that is broken (go/build.NoGoError
// and cmd/go's: "no applicable Go files"). Any other line keeps the failure.
func noGoOnly(out string) bool {
	seen := false
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if !noGoRE.MatchString(line) {
			return false
		}
		seen = true
	}
	return seen
}

// vetEachPackage vets the configuration's packages one at a time, after a run
// that printed nothing but NoGoErrors: go reports package-load errors INSTEAD of
// vetting the rest. It fails with the output of every package that fails for
// another reason; a package that is only a NoGoError is skipped.
func vetEachPackage(c config, modDir string, exempt map[string][]string, exclude []*regexp.Regexp) ([]byte, error) {
	var all []byte
	var first error
	for _, p := range c.pkgs {
		t := c
		t.pkgs = []string{p}
		b, err := vetModule(t, modDir, exempt, exclude)
		if err == nil || noGoOnly(string(b)) {
			continue
		}
		all = append(all, b...)
		if first == nil {
			first = err
		}
	}
	return all, first
}

// where names a configuration and module.
func (v vetFailure) where() string { return v.cfg.key() + "\x00" + v.module }

// complaints are the finding's lines with the tree's directory taken out.
func (v vetFailure) complaints(dir string) []string {
	line := v.line
	if line == "" {
		line = v.err
	}
	return strings.Split(strings.ReplaceAll(line, dir, "<dir>"), "\n")
}

// splitInherited separates the findings the base also has from those the
// diff adds. A finding is inherited only when the base has one for the same
// configuration and module whose complaints include EVERY complaint of this
// one: a new error behind an inherited first line is an addition.
func splitInherited(cur, base []vetFailure, curDir, baseDir string) (added, inherited []vetFailure) {
	have := map[string]map[string]bool{}
	for _, b := range base {
		m := have[b.where()]
		if m == nil {
			m = map[string]bool{}
			have[b.where()] = m
		}
		for _, l := range b.complaints(baseDir) {
			m[l] = true
		}
	}
	for _, c := range cur {
		m, ok := have[c.where()]
		for _, l := range c.complaints(curDir) {
			if !m[l] {
				ok = false
			}
		}
		if ok {
			inherited = append(inherited, c)
		} else {
			added = append(added, c)
		}
	}
	return added, inherited
}

// judgeAgainstBase moves the findings the merge-base tree already has out of
// f.vetFail into f.inherited. It touches nothing it cannot read: on any error
// f keeps every finding, and says why.
func judgeAgainstBase(stderr io.Writer, dir string, f finding) finding {
	if len(f.vetFail) == 0 {
		return f
	}
	if st, err := gitIn(dir, "status", "--porcelain"); err != nil || strings.TrimSpace(st) != "" {
		return f // no pass can be recorded for this tree anyway
	}
	base, err := pushBase(dir)
	if err != nil {
		fmt.Fprintf(stderr, "buildscan: findings kept: the base tree cannot be judged: %s\n", oneLine(err))
		return f
	}
	if head, herr := gitIn(dir, "rev-parse", "HEAD"); herr == nil && strings.TrimSpace(head) == base {
		return f // nothing was added: the findings are this tree's own
	}
	cfg, err := os.UserConfigDir()
	if err != nil {
		fmt.Fprintf(stderr, "buildscan: findings kept: no place for the base tree: %s\n", oneLine(err))
		return f
	}
	parent := filepath.Join(cfg, "buildscan", "base")
	if err := os.MkdirAll(parent, 0o755); err != nil {
		fmt.Fprintf(stderr, "buildscan: findings kept: no place for the base tree: %s\n", oneLine(err))
		return f
	}
	wt, err := os.MkdirTemp(parent, "base-")
	if err != nil {
		fmt.Fprintf(stderr, "buildscan: findings kept: no place for the base tree: %s\n", oneLine(err))
		return f
	}
	if _, err := gitIn(dir, "worktree", "add", "--detach", "--force", wt, base); err != nil {
		os.RemoveAll(wt)
		fmt.Fprintf(stderr, "buildscan: findings kept: the base tree %s cannot be read: %s\n", short(base), oneLine(err))
		return f
	}
	defer func() {
		gitIn(dir, "worktree", "remove", "--force", wt)
		os.RemoveAll(wt)
		gitIn(dir, "worktree", "prune")
	}()
	if resolved, err := filepath.EvalSymlinks(wt); err == nil {
		wt = resolved
	}
	added, inherited := splitInherited(f.vetFail, vetBase(f, wt), dir, wt)
	for _, v := range inherited {
		fmt.Fprintf(stderr, "buildscan: inherited from base %s: %s in %s: %s\n", short(base), v.cfg.goos+"/"+v.cfg.goarch, v.module, v.err)
	}
	f.vetFail = added
	f.inherited = append(f.inherited, inheritedKeys(inherited, short(base))...)
	return f
}

func inheritedKeys(vs []vetFailure, base string) []string {
	var out []string
	for _, v := range vs {
		out = append(out, base+": "+v.cfg.goos+"/"+v.cfg.goarch+" "+v.module+": "+v.err)
	}
	return out
}

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}
