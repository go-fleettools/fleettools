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

--hook is the push gate: as a PreToolUse hook on Bash it refuses a gitpush whose
commits touch a package with a finding, unless BUDGETGATE_SKIP=1 gitpush ...
waives it (shown). What it cannot read, it allows and says so.

Exit status: 0 nothing found, 1 something found, 2 nothing could be read.`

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
		"package with a finding (BUDGETGATE_SKIP=1 waives, shown)")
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

// packageDirs lists dir and, when recursive, every directory below it that
// holds Go files, skipping what the go tool does not build.
func packageDirs(root string) ([]string, error) {
	var dirs []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			return nil
		}
		base := d.Name()
		if p != root && (base == "testdata" || base == "vendor" || strings.HasPrefix(base, ".") || strings.HasPrefix(base, "_")) {
			return filepath.SkipDir
		}
		ents, err := os.ReadDir(p)
		if err != nil {
			return err
		}
		for _, e := range ents {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".go") {
				dirs = append(dirs, p)
				break
			}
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
	found := 0
	for _, d := range dirs {
		fs, err := Scan(d, Options{Rules: sel})
		if err != nil {
			return cli.Wrap(err)
		}
		for _, f := range fs {
			fmt.Fprintln(out, f)
		}
		found += len(fs)
	}
	fmt.Fprintf(out, "%d package(s) read, %d finding(s)\n", len(dirs), found)
	if found > 0 {
		return cli.FromStatus(1)
	}
	return nil
}

func main() {
	fleet.WarnIfStale(os.Stderr)
	cli.Run(RootCmd())
}
