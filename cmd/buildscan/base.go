package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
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
// another reason; a package that is only a NoGoError is skipped. built holds the
// packages that did compile: a skipped one is not among them.
func vetEachPackage(c config, modDir string, exempt map[string][]string, exclude []*regexp.Regexp, built map[string]bool) ([]byte, error) {
	var all []byte
	var first error
	for _, p := range c.pkgs {
		t := c
		t.pkgs = []string{p}
		b, err := vetModule(t, modDir, exempt, exclude)
		if err == nil {
			markBuilt(built, t, string(b))
			continue
		}
		if noGoOnly(string(b)) {
			continue
		}
		all = append(all, b...)
		if first == nil {
			first = err
		}
	}
	return all, first
}

var unmatchedRE = regexp.MustCompile(`(?m)^go: warning: "(.*)" matched no packages`)

// markBuilt adds to built the packages of c that a successful run compiled:
// those it did not warn about.
func markBuilt(built map[string]bool, c config, out string) {
	empty := map[string]bool{}
	for _, m := range unmatchedRE.FindAllStringSubmatch(out, -1) {
		empty[m[1]] = true
	}
	for _, p := range pkgsOf(c) {
		if !empty[p] {
			built[p] = true
		}
	}
}

// pkgsOf is the packages c names, "./..." when it names none.
func pkgsOf(c config) []string {
	if len(c.pkgs) == 0 {
		return []string{"./..."}
	}
	return c.pkgs
}

// where names a configuration and module.
func (v vetFailure) where() string { return v.cfg.key() + "\x00" + v.module }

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
	if dirt, err := treeDirt(dir); err != nil || dirt != "" {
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
	_ = sweepStale(dir, parent, time.Now()) // a sweep that could not look does not stop the judging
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
	// Only OUR worktree goes: a repository-wide `git worktree prune` would also
	// drop another session's registration whose directory is momentarily away.
	defer func() {
		gitIn(dir, "worktree", "remove", "--force", wt)
		os.RemoveAll(wt)
	}()
	if resolved, err := filepath.EvalSymlinks(wt); err == nil {
		wt = resolved
	}
	// ⛔ The base is vetted under the BASE's configurations, read from the base
	// tree's own workflows: a lane the diff adds has no base finding to inherit.
	bf, err := scan(wt, "")
	if err != nil {
		fmt.Fprintf(stderr, "buildscan: findings kept: the configurations of the base tree cannot be read: %s\n", oneLine(err))
		return f
	}
	if relativeReplace(wt) {
		fmt.Fprintf(stderr, "buildscan: note: go.mod has a `replace` to a relative path; the base tree is vetted under %s, "+
			"where that path may not resolve, and a finding the base cannot load counts as new\n", parent)
	}
	added, inherited := splitInherited(f.vetFail, vetBase(bf, wt), dir, wt)
	for _, v := range inherited {
		cs, _ := parseComplaints(v.out, dir)
		if touchedBy(dir, base, v, cs) {
			fmt.Fprintf(stderr, "buildscan: not inherited: %s in %s: the diff changes Go code, go.mod, vendor or a file a build may read, "+
				"or the finding is not in a file of the module, so vet's output there is no longer the base's to vouch for: %s\n", v.cfg.goos+"/"+v.cfg.goarch, v.module, v.err)
			added = append(added, v)
			continue
		}
		fmt.Fprintf(stderr, "buildscan: inherited from base %s: %s in %s: %s\n", short(base), v.cfg.goos+"/"+v.cfg.goarch, v.module, v.err)
		f.inherited = append(f.inherited, short(base)+": "+v.cfg.goos+"/"+v.cfg.goarch+" "+v.module+": "+v.err)
		f.inheritedCfg = append(f.inheritedCfg, v.cfg.key())
	}
	f.vetFail = added
	if len(f.inherited) > 0 {
		f.base = base
	}
	return f
}

// relativeReplace reports whether the root go.mod of dir replaces a module by a
// path relative to it (`=> ./x`, `=> ../x`), which the base tree, made elsewhere,
// may not resolve.
func relativeReplace(dir string) bool {
	b, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	return err == nil && relReplace.Match(b)
}

var relReplace = regexp.MustCompile(`=>\s*\.\.?/`)

// staleAfter is how old a base-* directory must be to be a casualty of a killed
// run rather than the work of a run still going in another session.
const staleAfter = time.Hour

// sweepStale removes the base worktrees a killed run left under parent: those
// this repository still has registered are removed through git, the rest are
// deleted. Nothing younger than staleAfter is touched.
// It answers why it could not look, so that the caller (which carries on either
// way) and the tests can tell "nothing to sweep" from "could not look".
func sweepStale(dir, parent string, now time.Time) error {
	ents, err := os.ReadDir(parent)
	if err != nil {
		return err
	}
	for _, e := range ents {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), "base-") {
			continue
		}
		fi, err := e.Info()
		if err != nil || now.Sub(fi.ModTime()) < staleAfter {
			continue
		}
		p := filepath.Join(parent, e.Name())
		gitIn(dir, "worktree", "remove", "--force", p)
		os.RemoveAll(p)
	}
	return nil
}

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}
