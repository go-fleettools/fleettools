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
)

const skipEnv = "BUDGETGATE_SKIP"

type payload struct {
	ToolName  string `json:"tool_name"`
	Cwd       string `json:"cwd"`
	ToolInput struct {
		Command string `json:"command"`
	} `json:"tool_input"`
}

func gitIn(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	var e bytes.Buffer
	cmd.Stderr = &e
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(e.String()))
	}
	return string(out), nil
}

// moveTo is dir after `cd arg` or `git -C arg`.
func moveTo(dir, arg string) string {
	a := strings.Trim(arg, `"'`)
	if filepath.IsAbs(a) {
		return a
	}
	return filepath.Join(dir, a)
}

// gitSub reads the arguments after `git`: global options (-C dir, -c k=v,
// --git-dir=..., --no-pager...) come before the subcommand. It reports the
// directory, the subcommand ("" if none), the arguments after it, and whether
// a -c defines an alias (`git -c alias.p=push p`: the subcommand is not what it says).
func gitSub(args []string, dir string) (d, sub string, rest []string, alias bool) {
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "-C" && i+1 < len(args):
			dir = moveTo(dir, args[i+1])
			i++
		case a == "-c" && i+1 < len(args):
			alias = alias || strings.HasPrefix(args[i+1], "alias.")
			i++
		case (a == "--git-dir" || a == "--work-tree" || a == "--namespace") && i+1 < len(args):
			i++
		case strings.HasPrefix(a, "-"):
			alias = alias || strings.HasPrefix(a, "-calias.")
		default:
			return dir, a, args[i+1:], alias
		}
	}
	return dir, "", nil, alias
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
		if f != "" {
			seen[filepath.Dir(f)] = true
		}
	}
	var dirs []string
	for d := range seen {
		dirs = append(dirs, d)
	}
	sort.Strings(dirs)
	var refused, warned, notes []string
	for _, d := range dirs {
		fs, err := safeScan(top, rev, d, Options{Rules: AllRules()})
		if err != nil {
			// Not a verdict: say so, the push is not judged in this package.
			notes = append(notes, "budgetgate: NOT JUDGED package "+d+" ("+err.Error()+"); allowed")
			continue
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
	b, err := io.ReadAll(stdin)
	if err != nil {
		fmt.Fprintln(errOut, "budgetgate: could not read the hook payload; allowed (a refusal is not a verdict)")
		return 0
	}
	var p payload
	if err := json.Unmarshal(b, &p); err != nil {
		fmt.Fprintf(errOut, "budgetgate: could not decode the hook payload (%v); allowed (a refusal is not a verdict)\n", err)
		return 0
	}
	if p.ToolName != "" && p.ToolName != "Bash" {
		return 0
	}
	ps, unsure := pushes(p.ToolInput.Command, p.Cwd)
	var deny, notes []string
	for _, u := range unsure {
		notes = append(notes, "budgetgate: NOT JUDGED `"+u+"`: it may push in a shape this reader does not follow; allowed")
	}
	for _, pu := range ps {
		if pu.why != "" {
			notes = append(notes, "budgetgate: NOT JUDGED push from "+pu.dir+" ("+pu.why+"); allowed")
			continue
		}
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

func writeDecision(w io.Writer, decision, reason string) {
	b, _ := json.Marshal(map[string]any{"hookSpecificOutput": map[string]string{
		"hookEventName":            "PreToolUse",
		"permissionDecision":       decision,
		"permissionDecisionReason": reason,
	}})
	fmt.Fprintln(w, string(b))
}
