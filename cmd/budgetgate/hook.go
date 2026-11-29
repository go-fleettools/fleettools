package main

import (
	"bytes"
	"encoding/json"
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

func gitIn(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	var e bytes.Buffer
	out := &capWriter{max: maxGitOut}
	cmd.Stderr = &e
	cmd.Stdout = out
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(e.String()))
	}
	return out.buf.String(), nil
}

// findingKey names a finding apart from its line, so one that only moved is the
// same finding.
func findingKey(f Finding) string {
	return fmt.Sprintf("%s|%s|%v|%s", f.File, f.Rule, f.Warn, f.Msg)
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
		return "", "budgetgate: NOT JUDGED in " + dir + "; allowed"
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
	base := ""
	for _, ob := range []string{"origin/HEAD", "origin/main", "origin/master"} {
		if mb, err := gitIn(top, "merge-base", rev, ob); err == nil {
			base = strings.TrimSpace(mb)
			break
		}
	}
	if base == "" {
		return "", "budgetgate: NOT JUDGED in " + top + " (no origin/HEAD, origin/main or origin/master); allowed"
	}
	list, err := gitIn(top, "diff", "-z", "--name-only", "--diff-filter=AMCR", base, rev, "--", "*.go")
	if err != nil {
		return "", "budgetgate: NOT JUDGED in " + top + " (could not list the range); allowed"
	}
	seen := map[string]bool{}
	for _, f := range strings.Split(list, "\x00") {
		if d := filepath.Dir(f); f != "" && !skippedPath(d) {
			seen[d] = true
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
			// Only what this push brings is judged: a finding already at the
			// merge-base is old news and must not stop an unrelated push.
			old := map[string]bool{}
			if bfs, err := safeScan(top, base, d, Options{Rules: AllRules()}); err == nil {
				for _, f := range bfs {
					old[findingKey(f)] = true
				}
			}
			var fresh []Finding
			for _, f := range fs {
				if old[findingKey(f)] {
					notes = append(notes, "budgetgate: already at the merge-base, not judged: "+f.String())
				} else {
					fresh = append(fresh, f)
				}
			}
			fs = fresh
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
