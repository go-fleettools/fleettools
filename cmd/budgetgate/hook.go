package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"io"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"
)

const skipEnv = "BUDGETGATE_SKIP"

// isSkipWord: a command word that sets the override, whatever its value.
func isSkipWord(w string) bool { return strings.HasPrefix(w, skipEnv+"=") }

// minReason is the fewest non-blank characters a reason has.
const minReason = 3

// skipReason: the override is BUDGETGATE_SKIP="<reason>", a reason that says
// why. Fewer than minReason non-blank characters (so empty, blanks, "1", "x")
// waive nothing: a flag that needs no thought gets set once and stays.
func skipReason(v string) (string, bool) {
	r := strings.TrimSpace(v)
	n := 0
	for _, c := range r {
		if !unicode.IsSpace(c) {
			n++
		}
	}
	return r, n >= minReason
}

// skipRefusal is what is said of a BUDGETGATE_SKIP that carries no reason.
const skipRefusal = "budgetgate: " + skipEnv + " needs a reason (" + skipEnv + "=\"<why>\", at least 3 characters; empty, blanks, 1 and x are not one): nothing is waived"

// maxMentionReason bounds the reason echoed by skipMention.
const maxMentionReason = 80

// skipMention reads the reason that the command TEXT sets with BUDGETGATE_SKIP=,
// wherever it stands (after cd X &&, quoted, in a command that is not judged),
// bounded and made printable, so the user sees a waiver whatever else the hook
// could or could not read. found is false when the text has none.
func skipMention(cmd string) (reason string, found bool) {
	_, rest, found := strings.Cut(cmd, skipEnv+"=")
	if !found {
		return "", false
	}
	if rest != "" && (rest[0] == '"' || rest[0] == '\'') {
		q := rest[0]
		rest = rest[1:]
		if i := strings.IndexByte(rest, q); i >= 0 {
			rest = rest[:i]
		}
	} else if i := strings.IndexFunc(rest, unicode.IsSpace); i >= 0 {
		rest = rest[:i]
	}
	r := []rune(printable(rest))
	if len(r) > maxMentionReason {
		return string(r[:maxMentionReason]) + "...", true
	}
	return string(r), true
}

type payload struct {
	ToolName  string `json:"tool_name"`
	Cwd       string `json:"cwd"`
	ToolInput struct {
		Command string `json:"command"`
	} `json:"tool_input"`
}

// Bounds: a payload or a git answer above them is not read, and what depends on
// it is NOT JUDGED.
const (
	maxPayload = 1 << 20  // the hook payload
	maxGitOut  = 16 << 20 // one git answer (a blob, a listing)
)

// hookBudget bounds the whole judgment of one command: the hook has a timeout
// of its own, and a judgment that overruns it is NOT JUDGED, never a hang.
var hookBudget = 20 * time.Second

// judgeUntil is the deadline of the command being judged (zero: none).
var judgeUntil time.Time

// capWriter keeps at most max bytes and fails past them.
type capWriter struct {
	buf bytes.Buffer
	max int
}

func (c *capWriter) Write(p []byte) (int, error) {
	if c.buf.Len()+len(p) > c.max {
		return 0, fmt.Errorf("output over %d bytes", c.max)
	}
	return c.buf.Write(p)
}

// gitIn runs git under the ONE deadline of the judgment (judgeUntil): a child
// that outlives it is killed, and the error says so.
//
// gitIn is a variable so that a test can make one git call fail.
var gitIn = realGit

// exitCode is the exit status of a failed git child, or -1 when the error is
// not one (git absent, the deadline, a bound).
func exitCode(err error) int {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return -1
}

func realGit(dir string, args ...string) (string, error) {
	ctx := context.Background()
	if !judgeUntil.IsZero() {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, judgeUntil)
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.WaitDelay = time.Second
	var e bytes.Buffer
	out := &capWriter{max: maxGitOut}
	cmd.Stderr = &e
	cmd.Stdout = out
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return "", fmt.Errorf("git %s: the %v time budget is spent", strings.Join(args, " "), hookBudget)
		}
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(e.String()))
	}
	return out.buf.String(), nil
}

// findingKey is the identity of a finding: package directory, rule and enclosing
// function, with NO file, line or column and no message (which carries lines), so
// a finding that only moved, even to another file of its package, is the same
// finding.
func findingKey(f Finding) string {
	return findingDir(f) + "|" + f.Rule + "|" + f.Func
}

// baseCandidates are the commits a push may be measured against: the merge-base
// of rev with every remote HEAD, main and master tracking ref, and with the
// upstream of the pushed branch. A finding is old when ANY of them has it.
//
// An error of git is NOT JUDGED (a base that cannot be read is no base), except
// the two documented "none" answers: no upstream (rev-parse --verify --quiet
// exits 1) and no common ancestor (merge-base exits 1).
//
// extra are commits already known to be a base: the remote's own tip of the ref
// being pushed (pre-push), which holds whatever the remote already has.
func baseCandidates(top, rev, ref string, extra ...string) ([]string, error) {
	cands := append([]string{}, extra...)
	s, err := gitIn(top, "for-each-ref", "--format=%(refname)", "refs/remotes")
	if err != nil {
		return nil, err
	}
	for _, r := range strings.Fields(s) {
		if strings.HasSuffix(r, "/HEAD") || strings.HasSuffix(r, "/main") || strings.HasSuffix(r, "/master") {
			cands = append(cands, r)
		}
	}
	if ref != "" && !strings.HasPrefix(ref, "-") {
		s, err := gitIn(top, "rev-parse", "--verify", "--quiet", ref+"@{upstream}")
		switch {
		case err == nil:
			cands = append(cands, strings.TrimSpace(s))
		case exitCode(err) != 1: // 1 is "no upstream"
			return nil, err
		}
	}
	var bases []string
	seen := map[string]bool{}
	for _, c := range cands {
		mb, err := gitIn(top, "merge-base", rev, c)
		if err != nil {
			if exitCode(err) == 1 { // no common ancestor: this candidate is no base
				continue
			}
			return nil, err
		}
		if b := strings.TrimSpace(mb); b != "" && !seen[b] {
			seen[b] = true
			bases = append(bases, b)
		}
	}
	return bases, nil
}

// renamesAt maps, for the range base..rev, each renamed .go file to its path at
// base, by git's own rename detection (no limit: the deadline bounds it).
func renamesAt(top, base, rev string) (map[string]string, error) {
	s, err := gitIn(top, "diff", "-M", "-l0", "--name-status", "--diff-filter=R", "-z", base, rev, "--", "*.go")
	if err != nil {
		return nil, err
	}
	f := strings.Split(s, "\x00")
	m := map[string]string{} // new path -> old path
	for i := 0; i+2 < len(f); i += 3 {
		if !strings.HasPrefix(f[i], "R") || f[i+1] == "" || f[i+2] == "" {
			return nil, fmt.Errorf("unreadable rename list from git diff -M")
		}
		m[f[i+2]] = f[i+1]
	}
	return m, nil
}

// baseFindings scans the package d (of the pushed commit) as it was at base,
// following renames: the package it came from, and findings re-addressed to the
// paths they have now. A package that did not exist at base has none.
//
// A file-level finding follows its renamed file. A package-level finding follows
// a directory only when the package moved WHOLLY: every Go file it had at base is
// renamed into d and it has no Go file left at rev. Only findings that end in d
// are returned, so a base finding is consumed by one package, never two. ren is
// the rename list of base..rev (renamesAt, once per base).
func baseFindings(top, base, rev, d string, ren map[string]string) ([]Finding, error) {
	pathMap := map[string]string{} // old path -> new path
	dirs := map[string]bool{}
	for nw, old := range ren {
		pathMap[old] = nw
		if filepath.Dir(nw) == d {
			dirs[filepath.Dir(old)] = true
		}
	}
	dirMap := map[string]string{} // old dir -> d, for a package that moved wholly
	for od := range dirs {
		// od == d (a rename inside d) is never wholly moved: its renamed
		// file is still in d, so movedWholly is false without a guard.
		whole, err := movedWholly(top, base, rev, od, d, pathMap)
		if err != nil {
			return nil, err
		}
		if whole {
			dirMap[od] = d
		}
	}
	if !absentAt(top, base, d) {
		dirs[d] = true
	}
	var order []string
	for bd := range dirs {
		order = append(order, bd)
	}
	sort.Strings(order)
	var out []Finding
	for _, bd := range order {
		fs, err := safeScan(top, base, bd, Options{Rules: AllRules()})
		if err != nil {
			return nil, err
		}
		for _, f := range fs {
			if rel, err := filepath.Rel(top, f.File); err == nil {
				if nw, ok := pathMap[filepath.ToSlash(rel)]; ok {
					f.File = filepath.Join(top, nw)
				} else if nd, ok := dirMap[filepath.ToSlash(rel)]; ok { // a package-level finding names the directory
					f.File = filepath.Join(top, nd)
				}
			}
			if rel, err := filepath.Rel(top, findingDir(f)); err == nil && filepath.ToSlash(rel) == d {
				out = append(out, f)
			}
		}
	}
	return out, nil
}

// splitSources: the budget names (name -> source package) of the package-level
// findings base had in a package P from which SOME, but not all, files were
// renamed into d (a package split). Such a finding may have travelled with the
// moved file, which no rename list can tell, so d's fresh finding naming the same
// budget is NOT JUDGED rather than denied. A package that moved wholly is not a
// source (dirMap already carries its findings).
func splitSources(top, base, rev, d string, ren map[string]string) (map[string]string, error) {
	pathMap := map[string]string{}
	dirs := map[string]bool{}
	for nw, old := range ren {
		pathMap[old] = nw
		if filepath.Dir(nw) == d && filepath.Dir(old) != d && !skippedPath(filepath.Dir(old)) {
			dirs[filepath.Dir(old)] = true
		}
	}
	var order []string
	for od := range dirs {
		order = append(order, od)
	}
	sort.Strings(order)
	out := map[string]string{}
	for _, od := range order {
		whole, err := movedWholly(top, base, rev, od, d, pathMap)
		if err != nil {
			return nil, err
		}
		if whole {
			continue
		}
		fs, err := safeScan(top, base, od, Options{Rules: AllRules()})
		if err != nil {
			return nil, err
		}
		for _, f := range fs {
			// only no-ampl-test findings say "declares ...": budgetNames is
			// empty for any other rule, so no rule check is needed here.
			if rel, err := filepath.Rel(top, findingDir(f)); err == nil && filepath.ToSlash(rel) == od {
				for _, n := range budgetNames(f) {
					moved, err := budgetMoved(top, base, rev, od, d, n, ren)
					if err != nil {
						return nil, err
					}
					if moved {
						out[n] = od
					}
				}
			}
		}
	}
	return out, nil
}

// budgetMoved: the budget type n of package od travelled to d. True only when
// the file declaring n in d is itself a rename target from a file of od that
// declared n at base. A same-named type written fresh in d, an unrelated file
// moved, or a type renamed away in od proves nothing.
func budgetMoved(top, base, rev, od, d, n string, ren map[string]string) (bool, error) {
	var news []string
	for nw := range ren {
		news = append(news, nw)
	}
	sort.Strings(news)
	for _, nw := range news {
		old := ren[nw]
		if filepath.Dir(nw) != d || filepath.Dir(old) != od {
			continue
		}
		in, err := declaresType(top, rev, nw, n)
		if err != nil {
			return false, err
		}
		if !in {
			continue
		}
		was, err := declaresType(top, base, old, n)
		if err != nil {
			return false, err
		}
		if !was {
			continue
		}
		// a fresh Budget written back into od after the rename is no move.
		left, err := sourceKeepsBudget(top, base, rev, od)
		if err != nil {
			return false, err
		}
		if !left {
			return true, nil
		}
	}
	return false, nil
}

// memFiles is a package read from memory: file base name -> content.
type memFiles struct {
	names []string
	b     map[string][]byte
}

func (m memFiles) goFiles() ([]string, error)    { return m.names, nil }
func (m memFiles) read(n string) ([]byte, error) { return m.b[n], nil }

// constraintLine: the //go:build line of a file, or nil. Go's rules, through
// go/build/constraint: the line sits before the package clause, after nothing but
// blank lines and line comments; a // +build line counts only when a blank line
// separates it from the package clause (otherwise it is package documentation).
func constraintLine(fset *token.FileSet, f *ast.File) constraint.Expr {
	var plus constraint.Expr
	for _, cg := range f.Comments {
		if cg.End() >= f.Package {
			break
		}
		for _, c := range cg.List {
			if strings.HasPrefix(c.Text, "/*") {
				return nil // a block comment ends the place a constraint may stand
			}
			if constraint.IsGoBuild(c.Text) {
				e, err := constraint.Parse(c.Text)
				if err != nil {
					return nil
				}
				return e
			}
			if plus == nil && constraint.IsPlusBuild(c.Text) && fset.Position(f.Package).Line > fset.Position(cg.End()).Line+1 {
				if e, err := constraint.Parse(c.Text); err == nil {
					plus = e
				}
			}
		}
	}
	return plus
}

// buildConstrained: the file carries a build constraint.
func buildConstrained(fset *token.FileSet, f *ast.File) bool {
	return constraintLine(fset, f) != nil
}

// neverBuilt: the file is skipped (it need not even parse) only under the
// documented `//go:build ignore` convention: the constraint is exactly the tag
// ignore. Every other constraint, however improbable (darwin && !ios, tools,
// go1.99), is treated as BUILT: wrongly judging a file is acceptable, silently
// skipping one is not. Go's constraint syntax: pkg.go.dev/go/build/constraint.
func neverBuilt(src []byte) bool {
	fset := token.NewFileSet()
	// The error is deliberately not tested: with PackageClauseOnly any error
	// returns early (go/parser/parser.go:2870-2874 and :2887-2891, Go 1.27.4) and
	// ParseFile then hands back an empty *ast.File with no comments
	// (go/parser/interface.go:110-114), for which constraintLine is nil, so a file
	// whose package clause does not parse is never "ignore". Pinned by
	// TestR18NeverBuiltNeedsAParsablePackageClause.
	f, _ := parser.ParseFile(fset, "x.go", src, parser.PackageClauseOnly|parser.ParseComments)
	t, ok := constraintLine(fset, f).(*constraint.TagExpr)
	return ok && t.Tag == "ignore"
}

// touches: the file declares the budget type m or a charge method of it.
func touches(f *ast.File, m string) bool {
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.GenDecl:
			for _, s := range d.Specs {
				if ts, ok := s.(*ast.TypeSpec); ok && ts.Name.Name == m {
					return true
				}
			}
		case *ast.FuncDecl:
			if d.Recv != nil && chargeName.MatchString(d.Name.Name) && budgetEvidence(d) && recvName(d) == m {
				return true
			}
		}
	}
	return false
}

// budgetsOf: the counting budgets of a package, name -> true (none when p is nil).
func budgetsOf(p *pkgInfo) map[string]bool {
	out := map[string]bool{}
	if p != nil {
		for n, c := range p.budgets {
			if c {
				out[n] = true
			}
		}
	}
	return out
}

// sourceKeepsBudget: the package dir still holds a counting budget (any name,
// including a charge method added to a type of another file) in a non-test
// file at rev that is new or changed since base, or that has no build
// constraint. Only an untouched, build-constrained twin (the other half of one
// budget declared per platform) is left out.
func sourceKeepsBudget(top, base, rev, dir string) (bool, error) {
	fs, err := goFilesAt(top, rev, dir)
	if err != nil {
		return false, err
	}
	mem := memFiles{b: map[string][]byte{}}
	blob := map[string]string{} // path -> blob id at rev
	for _, f := range fs {
		id, err := gitIn(top, "rev-parse", rev+":"+f)
		if err != nil {
			return false, err
		}
		blob[f] = id
		s, err := gitIn(top, "show", rev+":"+f)
		if err != nil {
			return false, err
		}
		mem.names = append(mem.names, filepath.Base(f))
		mem.b[filepath.Base(f)] = []byte(s)
	}
	p, err := loadFrom(dir, mem)
	if err != nil {
		return false, err
	}
	// Judged per budget NAME over the whole package: a budget whose type or
	// charge sits in any new or changed file, or in an unconstrained one, is
	// kept. Only a budget held entirely by untouched, build-constrained files
	// (the platform halves of one budget) is left out.
	for m := range budgetsOf(p) {
		for _, f := range p.files {
			if !touches(f, m) {
				continue
			}
			path := filepath.ToSlash(p.names[f])
			ob, oerr := gitIn(top, "rev-parse", base+":"+path)
			if oerr != nil || ob != blob[path] || !buildConstrained(p.fset, f) {
				return true, nil
			}
		}
	}
	return false, nil
}

// declaresType: the non-test Go file path at rev declares a package-level type
// n. A _test.go file never counts, as in the scanner, which sees only non-test
// files.
func declaresType(top, rev, path, n string) (bool, error) {
	if strings.HasSuffix(path, "_test.go") {
		return false, nil
	}
	s, err := gitIn(top, "show", rev+":"+path)
	if err != nil {
		return false, err
	}
	// the loader's own predicate and typed error: one parse path.
	if neverBuilt([]byte(s)) {
		return false, nil
	}
	f, err := parser.ParseFile(token.NewFileSet(), path, s, 0)
	if err != nil {
		return false, &parseError{fmt.Errorf("%s: %w", path, err)}
	}
	for _, dc := range f.Decls {
		g, ok := dc.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, sp := range g.Specs {
			if ts, ok := sp.(*ast.TypeSpec); ok && ts.Name.Name == n {
				return true, nil
			}
		}
	}
	return false, nil
}

// budgetNames are the budget types a no-ampl-test finding names ("declares A, B and
// no test ...", see noAmplTest).
func budgetNames(f Finding) []string {
	m, ok := strings.CutPrefix(f.Msg, "declares ")
	if !ok {
		return nil
	}
	m, _, _ = strings.Cut(m, " and no test")
	return strings.Split(m, ", ")
}

// dropSplit removes from fs (the fresh findings of d) every package-level
// finding whose rule a split source had at a base: NOT JUDGED, with a note naming
// both packages. A split that cannot be read waives NOTHING: the findings stay
// (refused) and the unreadable split is added to unjudged.
func dropSplit(top, rev, d string, bases []string, renCache map[string]map[string]string, fs []Finding, notes, unjudged *[]string) []Finding {
	var split map[string]string
	var kept []Finding
	for _, f := range fs {
		if f.Rule != RuleNoAmplTest {
			kept = append(kept, f)
			continue
		}
		if split == nil {
			// a budget is a split's only when EVERY base says it moved: one base
			// that does not (the upstream of a branch, say) is a base against
			// which d's budget is new.
			split = map[string]string{}
			for i, base := range bases {
				ss, err := splitSources(top, base, rev, d, renCache[base])
				if err != nil {
					*unjudged = append(*unjudged, "package "+d+": a package split could not be read: "+err.Error())
					split = map[string]string{}
					break
				}
				if i == 0 {
					for n, p := range ss {
						split[n] = p
					}
					continue
				}
				for n := range split {
					if _, ok := ss[n]; !ok {
						delete(split, n)
					}
				}
			}
		}
		var p string
		// dropped only when EVERY named budget moved; a name that did not
		// is still judged.
		names := budgetNames(f)
		hit := len(names) > 0
		for _, n := range names {
			q, ok := split[n]
			if !ok {
				hit = false
				break
			}
			p = q
		}
		if hit {
			*notes = append(*notes, "budgetgate: package-split EXEMPTION ["+f.Rule+"] in "+d+": files were renamed there from "+p+", which declared the same budget at the merge-base, so the finding is ASSUMED to have moved with them and is NOT counted against this push (inferred from the renames, not verified)")
			continue
		}
		kept = append(kept, f)
	}
	return kept
}

// goFilesAt lists the Go files directly in the package dir at rev.
func goFilesAt(top, rev, dir string) ([]string, error) {
	s, err := gitIn(top, "ls-tree", "-z", "--name-only", rev, dir+"/")
	if err != nil {
		return nil, err
	}
	var out []string
	for _, f := range strings.Split(s, "\x00") {
		if strings.HasSuffix(f, ".go") && filepath.Dir(f) == dir {
			out = append(out, f)
		}
	}
	return out, nil
}

// movedWholly: every Go file od had at base is renamed into d, and od has none
// at rev.
func movedWholly(top, base, rev, od, d string, pathMap map[string]string) (bool, error) {
	was, err := goFilesAt(top, base, od)
	if err != nil {
		return false, err
	}
	if len(was) == 0 {
		return false, nil
	}
	for _, f := range was {
		if nw, ok := pathMap[f]; !ok || filepath.Dir(nw) != d {
			return false, nil
		}
	}
	now, err := goFilesAt(top, rev, od)
	if err != nil {
		return false, err
	}
	return len(now) == 0, nil
}

// findingDir is the package a finding belongs to: the directory itself for a
// package-level finding (File names it), the directory of File otherwise.
func findingDir(f Finding) string {
	if f.Rule == RuleNoAmplTest {
		return f.File
	}
	return filepath.Dir(f.File)
}

// newAgainst judges fs (the findings of the package now) against what each base
// had. The old count of an identity is the MAXIMUM over the bases, never the
// sum: a finding is new only when its count rises above every base's. A new
// identity beside a base finding of the same (file, rule) that has no
// counterpart now may be a renamed function: that is uncertain.
func newAgainst(fs []Finding, perBase [][]Finding) (fresh, old []Finding, uncertain string) {
	max := map[string]int{}
	for _, bfs := range perBase {
		c := map[string]int{}
		for _, f := range bfs {
			c[findingKey(f)]++
		}
		for k, n := range c {
			if n > max[k] {
				max[k] = n
			}
		}
	}
	have := map[string]int{}
	for _, f := range fs {
		have[findingKey(f)]++
	}
	for _, f := range fs {
		if k := findingKey(f); max[k] > 0 {
			max[k]--
			old = append(old, f)
		} else {
			fresh = append(fresh, f)
		}
	}
	for _, bfs := range perBase {
		for _, g := range bfs {
			if have[findingKey(g)] >= countKey(bfs, findingKey(g)) {
				continue // matched: it is still there
			}
			for _, f := range fresh {
				if findingDir(f) == findingDir(g) && f.Rule == g.Rule && f.Func != g.Func {
					return nil, nil, "a base finding in " + g.Func + " has no counterpart and " + f.Func + " has one more: a renamed function cannot be told from a new finding"
				}
			}
		}
	}
	return fresh, old, ""
}

func countKey(fs []Finding, k string) int {
	n := 0
	for _, f := range fs {
		if findingKey(f) == k {
			n++
		}
	}
	return n
}

// absentAt reports that the package d has no file at the commit rev (and that
// git could say so).
func absentAt(top, rev, d string) bool {
	s, err := gitIn(top, "ls-tree", "-z", "--name-only", rev, d+"/")
	return err == nil && s == ""
}

// judge returns (refusal, notice) for pushing HEAD from dir.
func judge(dir string, skip string) (string, string) { return judgeRef(dir, "HEAD", skip) }

// scanRev and judgeFn are variables so that a test can make them fail.
var (
	scanRev = ScanRev
	judgeFn = judgeRef
)

// safeScan is ScanRev that reports a panic as an error: a reader that cannot
// read a package has no verdict about it.
func safeScan(top, rev, rel string, o Options) (fs []Finding, err error) {
	defer func() {
		if r := recover(); r != nil {
			fs, err = nil, fmt.Errorf("the reader failed: %v", r)
		}
	}()
	return scanRev(top, rev, rel, o)
}

// unjudgedVerdict: what a push that cannot be judged gets. Refused, with the
// reasons; under the per-push override BUDGETGATE_SKIP="<reason>" it passes with
// a stamped notice that names the reason and every cause.
func unjudgedVerdict(where string, reasons []string, skip string) (string, string) {
	body := "  NOT JUDGED, so refused: " + strings.Join(reasons, "\n  NOT JUDGED, so refused: ")
	if skip != "" {
		return "", "budgetgate WAIVED by " + skipEnv + "=\"" + printable(skip) + "\" in " + where + " -- pushed unjudged:\n" + body
	}
	return "in " + where + ":\n" + body + "\n\nA push budgetgate cannot judge is refused, never allowed. Fix the cause. " + skipHelp, ""
}

// skipHelp closes every refusal: the override comes LAST, and says what it needs.
const skipHelp = "Only as a last resort, waive THIS one push with " + skipEnv + "=\"<reason>\" gitpush ... " +
	"(a reason that says why, at least 3 non-blank characters: empty, blanks, 1 and x waive nothing; the reason is stamped in the notice)."

// judgeRef returns (refusal, notice) for pushing the commit ref names from dir.
//
// FAIL CLOSED: whatever cannot be judged (a git read, a file that does not parse,
// a spent time budget) is a refusal that names it, never an allow. The only
// override is the per-push BUDGETGATE_SKIP="<reason>", stamped in the notice.
func judgeRef(dir, ref string, skip string) (string, string) {
	early := func(where, why string) (string, string) {
		return unjudgedVerdict(where, []string{why}, skip)
	}
	top, err := gitIn(dir, "rev-parse", "--show-toplevel")
	if err != nil {
		if exitCode(err) == 128 { // not a repository: no commit is being pushed from here
			return "", "budgetgate: NOT JUDGED in " + dir + " (" + err.Error() + "); allowed"
		}
		return early(dir, err.Error())
	}
	top = strings.TrimSpace(top)
	// The commit being pushed: what a push sends is that commit, not the
	// working tree and not necessarily HEAD.
	rev := ""
	if !strings.HasPrefix(ref, "-") {
		s, err := gitIn(top, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
		switch {
		case err == nil:
			rev = strings.TrimSpace(s)
		case exitCode(err) != 1: // 1 is the documented "no such commit"
			return early(top, err.Error())
		}
	}
	if rev == "" {
		// no commit to judge (a deletion, a typo): git refuses or sends nothing.
		return "", "budgetgate: NOT JUDGED in " + top + " (`" + printable(ref) + "` is not a commit here); allowed"
	}
	return judgeRev(top, rev, ref, skip)
}

// judgeRev is the ONE judging core, shared by the PreToolUse hook (judgeRef) and
// the git pre-push hook (prePush): it judges the commit rev of the repository
// top. ref names the pushed branch so that its upstream is a base too; "" or a
// name beginning with "-" has none.
func judgeRev(top, rev, ref string, skip string, extra ...string) (string, string) {
	early := func(where, why string) (string, string) {
		return unjudgedVerdict(where, []string{why}, skip)
	}
	bases, err := baseCandidates(top, rev, ref, extra...)
	if err != nil {
		return early(top, "the merge-base could not be found: "+err.Error())
	}
	if len(bases) == 0 {
		return early(top, "no origin/HEAD, origin/main or origin/master to measure against; fetch one (e.g. `git fetch origin main`, or `git fetch --deepen=50` after a shallow clone) and push again")
	}
	seen := map[string]bool{}
	var unjudged []string
	checked := map[string]bool{}
	for _, base := range bases {
		// --no-renames: a moved file is a deletion at its source too (moving the
		// amplification test away creates no-ampl-test there).
		list, err := gitIn(top, "diff", "-z", "--name-only", "--no-renames", "--diff-filter=AMCRD", base, rev, "--", "*.go")
		if err != nil {
			return early(top, "could not list the range: "+err.Error())
		}
		// A deletion (D) creates findings too (no-ampl-test appears when the test
		// file goes): the directory of a deleted .go file is judged when it still
		// exists at rev. Only a definite answer "no file there" drops it; a check
		// that fails leaves the package unjudged, and it is said.
		for _, f := range strings.Split(list, "\x00") {
			d := filepath.Dir(f)
			if f == "" || skippedPath(d) || checked[d] {
				continue
			}
			checked[d] = true
			if d == "." { // the root tree always exists
				seen[d] = true
				continue
			}
			s, err := gitIn(top, "ls-tree", "-z", "--name-only", rev, d+"/")
			switch {
			case err != nil:
				unjudged = append(unjudged, "package "+d+": could not tell whether it still exists: "+err.Error())
			case s != "":
				seen[d] = true
			}
		}
	}
	var dirs []string
	for d := range seen {
		dirs = append(dirs, d)
	}
	sort.Strings(dirs)
	var refused, warned, notes []string
	renCache := map[string]map[string]string{} // the rename list of each base, read once
	for i, d := range dirs {
		if !judgeUntil.IsZero() && time.Now().After(judgeUntil) {
			unjudged = append(unjudged, fmt.Sprintf("%d package(s) from %s on (the %v time budget is spent)", len(dirs)-i, d, hookBudget))
			break
		}
		fs, err := safeScan(top, rev, d, Options{Rules: AllRules()})
		if err != nil {
			unjudged = append(unjudged, "package "+d+": "+err.Error())
			continue
		}
		if len(fs) > 0 {
			// Only what this push brings is judged: a finding already at ANY
			// base is old news and must not stop an unrelated push. Any
			// uncertainty about a base leaves the package unjudged: refused.
			var perBase [][]Finding
			var uncertain error
			for _, base := range bases {
				ren, ok := renCache[base]
				if !ok {
					ren, err = renamesAt(top, base, rev)
					if err == nil {
						renCache[base] = ren
					}
				}
				var bfs []Finding
				if err == nil {
					bfs, err = baseFindings(top, base, rev, d, ren)
				}
				if err != nil {
					uncertain = err
					break
				}
				perBase = append(perBase, bfs)
			}
			if uncertain != nil {
				unjudged = append(unjudged, "package "+d+": the merge-base could not be read: "+uncertain.Error())
				continue
			}
			var old []Finding
			var why string
			fs, old, why = newAgainst(fs, perBase)
			if why != "" {
				unjudged = append(unjudged, "package "+d+": "+why)
				continue
			}
			for _, f := range old {
				notes = append(notes, "budgetgate: already at the merge-base, not judged: "+f.String())
			}
			fs = dropSplit(top, rev, d, bases, renCache, fs, &notes, &unjudged)
		}
		for _, f := range fs {
			if f.Warn {
				warned = append(warned, f.String())
			} else {
				refused = append(refused, f.String())
			}
		}
	}
	notice := strings.Join(notes, "\n")
	join := func(a, b string) string {
		if a == "" {
			return b
		}
		return a + "\n" + b
	}
	for _, u := range unjudged {
		refused = append(refused, "NOT JUDGED, so refused: "+u)
	}
	all := append(append([]string{}, refused...), warned...)
	switch {
	case len(all) == 0:
		return "", notice
	case skip != "":
		return "", join(notice, "budgetgate WAIVED by "+skipEnv+"=\""+printable(skip)+"\" -- pushed with:\n  "+strings.Join(all, "\n  "))
	case len(refused) == 0:
		return "", join(notice, "budgetgate: warnings (not refused), in "+top+":\n  "+strings.Join(warned, "\n  "))
	}
	return "in " + top + ":\n  " + strings.Join(all, "\n  ") + "\n\nOne budget per untrusted document, made at the entry and passed down, charged in bytes BEFORE the work " +
		"(memory a-budget-per-call-multiplies). A deliberate line carries //budgetgate:ok <reason>. " + skipHelp, notice
}

func hookMode(out, errOut io.Writer, stdin io.Reader) (code int) {
	// A PreToolUse exit 2 BLOCKS the tool: a hook that cannot judge must not
	// crash into one. Any panic is a NOT JUDGED notice and exit 0, no decision.
	defer func() {
		if r := recover(); r != nil {
			writeHookOutput(out, "", "", fmt.Sprintf("budgetgate: NOT JUDGED: the hook failed (%v); allowed (a refusal is not a verdict)", r))
			code = 0
		}
	}()
	b, err := io.ReadAll(io.LimitReader(stdin, maxPayload+1))
	if err != nil {
		writeHookOutput(out, "", "", "budgetgate: could not read the hook payload; allowed (a refusal is not a verdict)")
		return 0
	}
	if len(b) > maxPayload {
		writeHookOutput(out, "", "", fmt.Sprintf("budgetgate: NOT JUDGED: the hook payload is over %d bytes; allowed", maxPayload))
		return 0
	}
	judgeUntil = time.Now().Add(hookBudget)
	defer func() { judgeUntil = time.Time{} }()
	var p payload
	if err := json.Unmarshal(b, &p); err != nil {
		writeHookOutput(out, "", "", fmt.Sprintf("budgetgate: could not decode the hook payload (%v); allowed (a refusal is not a verdict)", err))
		return 0
	}
	if p.ToolName != "" && p.ToolName != "Bash" {
		return 0
	}
	pu, certain, mentions := readPush(p.ToolInput.Command, p.Cwd)
	if certain && pu.why == "" && pu.bare && len(pu.refs) > 0 {
		pu.why = pushConfigWhy(pu.dir)
	}
	var deny, notes []string
	if why, ok := skipMention(p.ToolInput.Command); ok {
		// shown to the user whatever the rest of the hook says or cuts
		notes = append(notes, fmt.Sprintf("budgetgate: this command sets %s=%q", skipEnv, why))
	}
	if pu.skipBad {
		notes = append(notes, skipRefusal)
	}
	switch {
	case !certain && mentions:
		notes = append(notes, "budgetgate: NOT JUDGED `"+short(p.ToolInput.Command)+"`: the hook denies only a command that is one plain git/gitpush push; allowed")
	case certain && pu.why != "":
		// The READER cannot tell which refs this push sends (--tags, an unknown
		// option, a push config): there is no commit to judge, so this is the
		// one NOT JUDGED that stays a notice. Every failure to judge a commit
		// that IS named is a refusal (judgeRef).
		notes = append(notes, "budgetgate: NOT JUDGED push from "+pu.dir+" ("+pu.why+"); allowed")
	case certain:
		for _, ref := range pu.refs {
			r, n := safeJudge(pu.dir, ref, pu.skip)
			if r != "" {
				deny = append(deny, r)
			}
			if n != "" {
				notes = append(notes, n)
			}
		}
	}
	// Fail-open is NO decision: the notes travel as a systemMessage (shown to the
	// user; stderr of an exit-0 hook is not), and there is no permissionDecision,
	// so the command goes through the normal permission flow. An "allow" here
	// would approve the command itself.
	reason := ""
	if len(deny) > 0 {
		reason = "⛔ budgetgate: this push is refused.\n\n" + strings.Join(deny, "\n\n")
	}
	decision := ""
	if reason != "" {
		decision = "deny"
	}
	writeHookOutput(out, decision, reason, strings.Join(notes, "\n"))
	return 0
}

// safeJudge is judgeFn that turns a panic into an unjudged verdict: a push that
// crashed the judge is refused, not allowed.
func safeJudge(dir, ref string, skip string) (r, n string) {
	defer func() {
		if p := recover(); p != nil {
			r, n = unjudgedVerdict(dir, []string{fmt.Sprintf("the judge failed: %v", p)}, skip)
		}
	}()
	return judgeFn(dir, ref, skip)
}

// printable maps every control or format rune (ESC, bidi marks...) to '?'.
func printable(s string) string {
	return strings.Map(func(c rune) rune {
		if unicode.IsPrint(c) {
			return c
		}
		return '?'
	}, s)
}

// short bounds a command echoed in a notice, made printable.
func short(s string) string {
	s = printable(s)
	if r := []rune(s); len(r) > 120 {
		return string(r[:120]) + "..."
	}
	return s
}

// writeHookOutput writes the one JSON object of a PreToolUse hook: a decision
// with its reason (decision "" writes none) and a systemMessage for the user
// (message "" writes none). Neither: nothing is written. Docs:
// https://code.claude.com/docs/en/hooks
func writeHookOutput(w io.Writer, decision, reason, message string) {
	o := map[string]any{}
	if decision != "" {
		o["hookSpecificOutput"] = map[string]string{
			"hookEventName":            "PreToolUse",
			"permissionDecision":       decision,
			"permissionDecisionReason": reason,
		}
	}
	if message != "" {
		o["systemMessage"] = message
	}
	if len(o) == 0 {
		return
	}
	b, _ := json.Marshal(o)
	fmt.Fprintln(w, string(b))
}
