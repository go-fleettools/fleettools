package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const skipEnv = "BUDGETGATE_SKIP"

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

// findingKey is the identity of a finding: package file, rule and enclosing
// function, with NO line or column and no message (which carries lines), so a
// finding that only moved is the same finding.
func findingKey(f Finding) string {
	return f.File + "|" + f.Rule + "|" + f.Func
}

// baseCandidates are the commits a push may be measured against: the merge-base
// of rev with every remote HEAD, main and master tracking ref, and with the
// upstream of the pushed branch. A finding is old when ANY of them has it.
//
// An error of git is NOT JUDGED (a base that cannot be read is no base), except
// the two documented "none" answers: no upstream (rev-parse --verify --quiet
// exits 1) and no common ancestor (merge-base exits 1).
func baseCandidates(top, rev, ref string) ([]string, error) {
	var cands []string
	s, err := gitIn(top, "for-each-ref", "--format=%(refname)", "refs/remotes")
	if err != nil {
		return nil, err
	}
	for _, r := range strings.Fields(s) {
		if strings.HasSuffix(r, "/HEAD") || strings.HasSuffix(r, "/main") || strings.HasSuffix(r, "/master") {
			cands = append(cands, r)
		}
	}
	if !strings.HasPrefix(ref, "-") {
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
func baseFindings(top, base, rev, d string) ([]Finding, error) {
	ren, err := renamesAt(top, base, rev)
	if err != nil {
		return nil, fmt.Errorf("renames: %w", err)
	}
	pathMap := map[string]string{} // old path -> new path
	dirMap := map[string]string{}  // old dir -> d
	dirs := map[string]bool{}
	for nw, old := range ren {
		pathMap[old] = nw
		if filepath.Dir(nw) == d {
			dirMap[filepath.Dir(old)] = d
			dirs[filepath.Dir(old)] = true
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
			rel, err := filepath.Rel(top, f.File)
			if err == nil {
				if nw, ok := pathMap[filepath.ToSlash(rel)]; ok {
					f.File = filepath.Join(top, nw)
				} else if nd, ok := dirMap[filepath.ToSlash(rel)]; ok { // a package-level finding names the directory
					f.File = filepath.Join(top, nd)
				}
			}
			out = append(out, f)
		}
	}
	return out, nil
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
				if f.File == g.File && f.Rule == g.Rule && f.Func != g.Func {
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
func judge(dir string, skip bool) (string, string) { return judgeRef(dir, "HEAD", skip) }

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

// judgeRef returns (refusal, notice) for pushing the commit ref names from dir.
func judgeRef(dir, ref string, skip bool) (string, string) {
	top, err := gitIn(dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", "budgetgate: NOT JUDGED in " + dir + " (" + err.Error() + "); allowed"
	}
	top = strings.TrimSpace(top)
	// The commit being pushed: what a push sends is that commit, not the
	// working tree and not necessarily HEAD.
	rev := ""
	if !strings.HasPrefix(ref, "-") {
		if s, err := gitIn(top, "rev-parse", "--verify", "--quiet", ref+"^{commit}"); err == nil {
			rev = strings.TrimSpace(s)
		}
	}
	if rev == "" {
		return "", "budgetgate: NOT JUDGED in " + top + " (`" + ref + "` is not a commit here); allowed"
	}
	bases, err := baseCandidates(top, rev, ref)
	if err != nil {
		return "", "budgetgate: NOT JUDGED in " + top + " (the merge-base could not be found: " + err.Error() + "); allowed"
	}
	if len(bases) == 0 {
		return "", "budgetgate: NOT JUDGED in " + top + " (no origin/HEAD, origin/main or origin/master); allowed"
	}
	seen := map[string]bool{}
	for _, base := range bases {
		list, err := gitIn(top, "diff", "-z", "--name-only", "--diff-filter=AMCR", base, rev, "--", "*.go")
		if err != nil {
			return "", "budgetgate: NOT JUDGED in " + top + " (could not list the range); allowed"
		}
		for _, f := range strings.Split(list, "\x00") {
			if d := filepath.Dir(f); f != "" && !skippedPath(d) {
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
	for i, d := range dirs {
		if !judgeUntil.IsZero() && time.Now().After(judgeUntil) {
			notes = append(notes, fmt.Sprintf("budgetgate: NOT JUDGED %d package(s) from %s on (the %v time budget is spent); allowed", len(dirs)-i, d, hookBudget))
			break
		}
		fs, err := safeScan(top, rev, d, Options{Rules: AllRules()})
		if err != nil {
			// Not a verdict: say so, the push is not judged in this package.
			notes = append(notes, "budgetgate: NOT JUDGED package "+d+" ("+err.Error()+"); allowed")
			continue
		}
		if len(fs) > 0 {
			// Only what this push brings is judged: a finding already at ANY
			// base is old news and must not stop an unrelated push. Any
			// uncertainty about a base is NOT JUDGED, never a denial.
			var perBase [][]Finding
			var uncertain error
			for _, base := range bases {
				bfs, err := baseFindings(top, base, rev, d)
				if err != nil {
					uncertain = err
					break
				}
				perBase = append(perBase, bfs)
			}
			if uncertain != nil {
				notes = append(notes, "budgetgate: NOT JUDGED package "+d+" (the merge-base could not be read: "+uncertain.Error()+"); allowed")
				continue
			}
			var old []Finding
			var why string
			fs, old, why = newAgainst(fs, perBase)
			if why != "" {
				notes = append(notes, "budgetgate: NOT JUDGED package "+d+" ("+why+"); allowed")
				continue
			}
			for _, f := range old {
				notes = append(notes, "budgetgate: already at the merge-base, not judged: "+f.String())
			}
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
	all := append(append([]string{}, refused...), warned...)
	switch {
	case len(all) == 0:
		return "", notice
	case skip:
		return "", join(notice, "budgetgate WAIVED by "+skipEnv+"=1 -- pushed with:\n  "+strings.Join(all, "\n  "))
	case len(refused) == 0:
		return "", join(notice, "budgetgate: warnings (not refused), in "+top+":\n  "+strings.Join(warned, "\n  "))
	}
	return "in " + top + ":\n  " + strings.Join(all, "\n  ") + "\n\nOne budget per untrusted document, made at the entry and passed down, charged in bytes BEFORE the work " +
		"(memory a-budget-per-call-multiplies). A deliberate line carries //budgetgate:ok <reason>; a whole push is waived by " + skipEnv + "=1 gitpush ...", notice
}

func hookMode(out, errOut io.Writer, stdin io.Reader) (code int) {
	// A PreToolUse exit 2 BLOCKS the tool: a hook that cannot judge must not
	// crash into one. Any panic is a NOT JUDGED notice and exit 0, no decision.
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(errOut, "budgetgate: NOT JUDGED: the hook failed (%v); allowed (a refusal is not a verdict)\n", r)
			code = 0
		}
	}()
	b, err := io.ReadAll(io.LimitReader(stdin, maxPayload+1))
	if err != nil {
		fmt.Fprintln(errOut, "budgetgate: could not read the hook payload; allowed (a refusal is not a verdict)")
		return 0
	}
	if len(b) > maxPayload {
		fmt.Fprintf(errOut, "budgetgate: NOT JUDGED: the hook payload is over %d bytes; allowed\n", maxPayload)
		return 0
	}
	judgeUntil = time.Now().Add(hookBudget)
	defer func() { judgeUntil = time.Time{} }()
	var p payload
	if err := json.Unmarshal(b, &p); err != nil {
		fmt.Fprintf(errOut, "budgetgate: could not decode the hook payload (%v); allowed (a refusal is not a verdict)\n", err)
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
	switch {
	case !certain && mentions:
		notes = append(notes, "budgetgate: NOT JUDGED `"+short(p.ToolInput.Command)+"`: the hook denies only a command that is one plain git/gitpush push; allowed")
	case certain && pu.why != "":
		notes = append(notes, "budgetgate: NOT JUDGED push from "+pu.dir+" ("+pu.why+"); allowed")
	case certain:
		for _, ref := range pu.refs {
			r, n := judgeFn(pu.dir, ref, pu.skip)
			if r != "" {
				deny = append(deny, r)
			}
			if n != "" {
				notes = append(notes, n)
			}
		}
	}
	switch {
	case len(deny) > 0:
		writeDecision(out, "deny", "⛔ budgetgate: this push is refused.\n\n"+strings.Join(deny, "\n\n"))
	}
	// Fail-open is NO decision: the notes go to stderr and stdout stays empty, so
	// the command goes through the normal permission flow. An "allow" here would
	// approve the command itself (BUDGETGATE_SKIP=1 git push --force).
	if len(notes) > 0 {
		fmt.Fprintln(errOut, strings.Join(notes, "\n"))
	}
	return 0
}

// short bounds a command echoed in a notice.
func short(s string) string {
	if r := []rune(s); len(r) > 120 {
		return string(r[:120]) + "..."
	}
	return s
}

func writeDecision(w io.Writer, decision, reason string) {
	b, _ := json.Marshal(map[string]any{"hookSpecificOutput": map[string]string{
		"hookEventName":            "PreToolUse",
		"permissionDecision":       decision,
		"permissionDecisionReason": reason,
	}})
	fmt.Fprintln(w, string(b))
}
