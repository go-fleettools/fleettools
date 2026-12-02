package main

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/go-fleettools/fleettools/internal/cli"
	"github.com/go-fleettools/fleettools/internal/fleet"
	"github.com/spf13/cobra"
)

const longHelp = `Refuses, statically, the resource-bound mistake of 2026-11-28/29 (memory
a-budget-per-call-multiplies): a limit that is correct where it is written and
multiplied by a loop the attacker controls.

    budgetgate ./...            every package under the current directory
    budgetgate dir [dir...]     those directories (each with its sub-directories)

Rules (--rules selects; default all):

  per-item      a budget-like value (a struct named *Limits or *Budget, or one with
                a Charge/Spend method) made INSIDE a loop body or a closure, or a
                literal of any type that sets a *Limits field and no shared counter
                (Work, Budget, Used, Spent...) there; and a function that makes a
                counted budget while a loop or callback calls it (found through
                unambiguous names inside the package). actions#3, #5.
  no-ampl-test  a package declares such a type and holds no test with the
                amplification shape: a small generated input (strings.Repeat, a
                loop), an error assertion, and a name or identifier of the bound.
  charge-after  in a function that charges a budget, make() sized from a variable,
                before the first charge: the work is done and then counted.

The reading is syntactic (go/parser, one directory at a time, no build): it
works on a tree that does not compile, and it follows NAMES, not types. A line
that is deliberate carries a comment  //budgetgate:ok <reason>  on it or above it.

    budgetgate pre-push <remote> <url>   the git pre-push hook, the AUTHORITATIVE push gate
                                         (refs on stdin; see "budgetgate pre-push --help")

--hook is the early advisory in front of it: as a PreToolUse hook on Bash it refuses a gitpush whose
commits touch a package with a finding, unless BUDGETGATE_SKIP="<reason>" gitpush
... waives it. The reason must say why: under 3 non-blank characters waives nothing; any command text with BUDGETGATE_SKIP= is announced with its reason. The
waiver is stamped, with its reason, in a systemMessage (stdout JSON; stderr of an
exit-0 hook is not shown). In --hook the reason is ONE word (BUDGETGATE_SKIP=reason);
a quoted reason makes the command not simple, so the hook does not judge it. FAIL
CLOSED: a named commit it cannot judge (a git error, a package that does not parse,
a rename it cannot follow, a spent time budget) is REFUSED with the reason; a
waiver on that push lets it through and stamps it.

A finding that rests on a name or a guess (a function called from a loop, a loop
over something named like pushes/requests/connections, a literal that sets a
Limits field) is printed as a WARNING: it never fails the run and never refuses
a push. A loop that takes the next connection (Accept), and a function stored as a
handler (HandleFunc, http.HandlerFunc, a RunE field), are entries: quiet.

Recall limit, stated plainly: the gate sees a budget made inside a loop or
callback of the same function, and a function a loop in the SAME package calls. It
does not see a budget made per public entry point (an exported function that makes
its own budget, or "if b == nil { b = NewBudget() }") when the loop that calls it is
in another package: that is a design limit of reading one directory, not a pass. Also
unseen: a budget copied by value per item (b := base), passed by value to a callee, or
made in a goto loop. A loop over sub-messages of ONE document, named like documents
(messages, parts of a request), is a known WARN-only case: the name cannot tell it from
a collection of documents. A function that calls ITSELF and makes a counted budget (a
recursive parser with one budget per node) is refused.

--hook DENIES ONLY WHEN IT IS CERTAIN. It judges the commits a push sends, not the
working tree, and only for a command that is ONE simple command: no ; & && || | ( )
$ backtick { } heredoc, quote, backslash or newline; whose program is literally git
or gitpush (bare, or the ~/.local/bin path) and whose first argument is literally
push; with no -C, --git-dir, --work-tree or -c option, no GIT_DIR or GIT_WORK_TREE,
and no env prefix but BUDGETGATE_SKIP=<reason>. The directory is the cwd of the hook
payload. Everything else that mentions push is NOT JUDGED: a stderr notice, exit 0,
an empty stdout (so cd dir && git push, git -C dir push, bash -c, env, sudo, xargs,
ssh, pushd, aliases, variables and the like are not judged; there is no shell
tracking to get wrong). Each (repo, ref) is judged once per command. The package
filter is the command line's: testdata, vendor, _ and dot directories are skipped.

--hook judges only NEW findings: a finding is identified by (file, rule, enclosing
function), never by line, and is new only when its count rose above the MOST that any
one base (the merge-base with the remote HEAD/main/master tracking refs and with the
branch upstream) has. Renamed files and moved packages are followed by git's own rename
detection (a package-level finding follows a package only when it moved wholly);
a function moved to another file of its package is the same finding, but removing
a site and adding one in ANOTHER function of the same package cannot be told from a
renamed function and is REFUSED as not judged (this covers the whole package, in any
file). A package split (some files renamed out of a package, others left) whose
split cannot be read is REFUSED too. Every uncertainty about a NAMED commit is a
refusal that gives its reason (a git error, a rename list that cannot be read, no
base, a package that does not parse, a spent time budget, a panic). Only when the
reader cannot know the refs does it allow with a stderr NOT JUDGED notice: --tags,
--follow-tags, --all, a push with no refspec while remote.<name>.push is set or
push.default is matching, a path remote, a directory that is not a repository.

Exit status: 0 nothing refused (warnings may be printed), 1 something refused,
2 nothing could be read.`

// RootCmd builds the command. Tests drive it through run, below.
func RootCmd() *cobra.Command {
	var (
		rules string
		hook  bool
	)
	c := cli.New("budgetgate [flags] [dir...|./...]",
		"Refuse a resource bound made per item instead of once per untrusted document", longHelp)
	c.RunE = func(cmd *cobra.Command, args []string) error {
		if hook {
			// A usage error is exit 1, never 2 (a PreToolUse exit 2 BLOCKS every
			// tool call) and never a silent 0: the hook takes no operand and no
			// --rules, and a settings typo must be seen, not ignored.
			if len(args) > 0 || rules != "" {
				fmt.Fprintln(cli.Err(cmd), "⛔ budgetgate: --hook takes no directory and no --rules: nothing was judged")
				return cli.FromStatus(1)
			}
			return cli.FromStatus(hookMode(cli.Out(cmd), cli.Err(cmd), cmd.InOrStdin()))
		}
		sel, err := parseRules(rules)
		if err != nil {
			return err
		}
		if len(args) == 0 {
			args = []string{"./..."}
		}
		return scanArgs(cmd, sel, args)
	}
	f := c.Flags()
	f.StringVar(&rules, "rules", "", "comma-separated subset of per-item,no-ampl-test,charge-after (default all)")
	f.BoolVar(&hook, "hook", false, "answer a Claude Code PreToolUse payload on stdin: refuse a gitpush whose commits touch a\n"+
		"package with a finding (BUDGETGATE_SKIP=\"<reason>\" waives, shown)")
	c.AddCommand(prePushCmd())
	return c
}

func run(args []string, out, errOut io.Writer) int {
	return cli.Drive(RootCmd(), args, out, errOut)
}

func parseRules(s string) (map[string]bool, error) {
	if s == "" {
		return AllRules(), nil
	}
	all := AllRules()
	sel := map[string]bool{}
	for _, r := range strings.Split(s, ",") {
		r = strings.TrimSpace(r)
		if !all[r] {
			return nil, fmt.Errorf("unknown rule %q (per-item, no-ampl-test, charge-after)", r)
		}
		sel[r] = true
	}
	return sel, nil
}

// skippedDirName is THE directory filter, shared by the command line and the
// hook: the go tool does not build testdata, vendor, `_` and dot directories.
func skippedDirName(base string) bool {
	return base == "testdata" || base == "vendor" || strings.HasPrefix(base, ".") || strings.HasPrefix(base, "_")
}

// skippedPath: a slash-separated directory below the repository root has a
// component the filter skips ("." is the root itself).
func skippedPath(dir string) bool {
	for _, c := range strings.Split(filepath.ToSlash(dir), "/") {
		if c != "." && skippedDirName(c) {
			return true
		}
	}
	return false
}

// packageDirs lists dir and, when recursive, every directory below it that
// holds Go files, skipping what the go tool does not build.
func packageDirs(root string) ([]string, error) {
	var dirs []string
	seen := map[string]bool{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			if dir := filepath.Dir(p); strings.HasSuffix(p, ".go") && !seen[dir] {
				seen[dir] = true
				dirs = append(dirs, dir)
			}
			return nil
		}
		if p != root && skippedDirName(d.Name()) {
			return filepath.SkipDir
		}
		return nil
	})
	return dirs, err
}

func scanArgs(cmd *cobra.Command, sel map[string]bool, args []string) error {
	out := cli.Out(cmd)
	var dirs []string
	for _, a := range args {
		if a == "./..." || strings.HasSuffix(a, "/...") {
			a = strings.TrimSuffix(strings.TrimSuffix(a, "..."), "/")
			if a == "" {
				a = "."
			}
		}
		ds, err := packageDirs(a)
		if err != nil {
			return cli.Wrap(err)
		}
		dirs = append(dirs, ds...)
	}
	if len(dirs) == 0 {
		return cli.Unanswerable("no directory with Go files in %s -- nothing was read, which is NOT the same as nothing found",
			strings.Join(args, " "))
	}
	sort.Strings(dirs)
	found, warned := 0, 0
	for _, d := range dirs {
		fs, err := Scan(d, Options{Rules: sel})
		if err != nil {
			return cli.Wrap(err)
		}
		for _, f := range fs {
			fmt.Fprintln(out, f)
		}
		found += len(fs)
		for _, f := range fs {
			if f.Warn {
				warned++
			}
		}
	}
	fmt.Fprintf(out, "%d package(s) read, %d finding(s)", len(dirs), found)
	if warned > 0 {
		fmt.Fprintf(out, " (%d warning(s), which do not fail the run)", warned)
	}
	fmt.Fprintln(out)
	if found > warned {
		return cli.FromStatus(1)
	}
	return nil
}

func main() {
	fleet.WarnIfStale(os.Stderr)
	cli.Run(RootCmd())
}
