// Copyright (c) the go-fleettools authors.
// SPDX-License-Identifier: BSD-3-Clause

// cmdshape refuses a hyphenated subcommand in a fleet CLI.
//
//	cmdshape [--allowlist file] [dir]     scan dir (default .); exit 1 on a refusal
//
// ⛔ WHY IT EXISTS. Fleet CLIs name subcommands NOUN VERB, as nested cobra
// commands (`osvm image upload`), never as one flat hyphenated word
// (`image-upload`, `upload-image`). The user had to say so twice (2026-12-18,
// « encore une fois on prefere osvm image upload plutot que image-upload »), so
// it is a gate and not a third note (fleettools#615 moved the osvm volume verbs
// under `osvm volume`: the precedent for the fix).
//
// ⛔ NOTE ON THE SOURCE. cobra's user guide describes commands as actions and
// writes the shape APPNAME VERB NOUN (`git clone URL`). The fleet rule is the
// opposite order, NOUN VERB, as `openstack`, `gh` and `kubectl` do it: the noun
// is a parent command with no action of its own and the verbs are its
// children, so `--help` and completion group by noun. This tool enforces the
// fleet's choice, not cobra's recommendation.
//
// # What it reads
//
// Every non-test Go file under the directory is PARSED (go/parser; nothing is
// built or type-checked; testdata, vendor and dot directories are skipped).
// Each cobra.Command composite literal, and each call of cli.New or hcli.New
// (the fleet constructor whose first argument is Use), gives one command; the
// first word of its Use string literal is its name.
//
// # What it refuses
//
// A name with a hyphen that is not the root of a binary. The root may be
// hyphenated (a repository's name: git-pre-push-guard). A command is the root
// only when it is conservatively recognisable as one:
//
//   - it is returned by a function named RootCmd or newRootCmd, either
//     directly (`return &cobra.Command{...}`) or through the identifier that
//     function returns (`c := cli.New(...); ...; return c`); or
//   - it is the value of a package-level variable named rootCmd.
//
// Every other command is a subcommand. A root built elsewhere is therefore
// refused; that costs one allowlist line, where guessing root wrongly would let
// a subcommand through. A Use that is not a string literal (a variable, a
// concatenation) cannot be judged and is refused, never passed.
//
// # The allowlist
//
// Hyphenated subcommands that already ship are grandfathered by a committed
// file, one entry per line:
//
//	<file> <use word> # deprecated alias, to move under <noun>
//
// (blank lines and lines starting with # are comments; the file is relative to
// the scanned directory, slash-separated; the reason after # is required). An
// entry that matches no hyphenated subcommand any more is REFUSED as stale, so
// the list can only shrink.
//
// Exit status: 0 clean, 1 a refusal (file:line and the suggested split), 2 bad
// usage, an unreadable allowlist or a file that could not be read or parsed.
// Unread is never clean, and 2 outranks 1.
package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"github.com/go-fleettools/fleettools/internal/fleet"
	cli "github.com/go-fleettools/fleettools/internal/hcli"
	"github.com/go-hamadryad/hamadryad/cobra"
)

const longHelp = `cmdshape refuses a hyphenated subcommand: fleet CLIs name subcommands
NOUN VERB as nested cobra commands (osvm image upload), never image-upload.

  cmdshape                              scan the current directory
  cmdshape --allowlist cmd/cmdshape/allowlist.txt .

The root of a binary may be hyphenated; it is recognised only when a function
named RootCmd or newRootCmd returns it, or a package variable named rootCmd
holds it. Anything else with a hyphen in the first word of its Use string is a
subcommand and is refused with the nested spelling to use.

The allowlist grandfathers shipped commands, one per line:
  <file> <use word> # deprecated alias, to move under <noun>
An entry that no longer matches anything is refused, so it can only shrink.

Exit status: 0 clean, 1 refused, 2 bad usage or something could not be read
(a file that does not parse is never clean).`

// Entry is one line of the allowlist.
type Entry struct {
	File, Word, Reason string
	Line               int
}

// ParseAllowlist reads the allowlist. A malformed line is an error: the file is
// a gate, and a line that is silently ignored is a hole.
func ParseAllowlist(r io.Reader) ([]Entry, error) {
	var out []Entry
	sc := bufio.NewScanner(r)
	n := 0
	for sc.Scan() {
		n++
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		body, reason, ok := strings.Cut(line, "#")
		reason = strings.TrimSpace(reason)
		f := strings.Fields(body)
		if !ok || reason == "" || len(f) != 2 {
			return nil, fmt.Errorf("allowlist line %d: want \"<file> <use word> # <reason>\", got %q", n, line)
		}
		out = append(out, Entry{File: f[0], Word: f[1], Reason: reason, Line: n})
	}
	return out, sc.Err()
}

// Result is the verdict of one run.
type Result struct {
	Refused []string
	Stale   []string
	Unread  []string
	Total   int // commands read
	Dynamic int // commands whose Use is not a literal
}

// gitHooks are the hyphenated hook names of githooks(5). Git runs a hook by its
// file name, so a command that a hook script calls by that name (budgetgate
// pre-push) cannot be renamed without breaking every installed hook: the name
// is a protocol, not a spelling choice. Exact names only, the list is closed,
// and it is not an allowlist: nothing else is ever exempt.
var gitHooks = map[string]bool{
	"applypatch-msg": true, "pre-applypatch": true, "post-applypatch": true,
	"pre-commit": true, "pre-merge-commit": true, "prepare-commit-msg": true,
	"commit-msg": true, "post-commit": true, "pre-rebase": true,
	"post-checkout": true, "post-merge": true, "pre-push": true,
	"pre-receive": true, "post-receive": true, "post-update": true,
	"reference-transaction": true, "push-to-checkout": true, "pre-auto-gc": true,
	"post-rewrite": true, "sendemail-validate": true, "fsmonitor-watchman": true,
	"p4-changelist": true, "p4-prepare-changelist": true, "p4-post-changelist": true,
	"p4-pre-submit": true, "post-index-change": true,
}

// Check judges the commands against the allowlist.
func Check(cmds []Command, allow []Entry) Result {
	var r Result
	used := make([]bool, len(allow))
	for _, c := range cmds {
		r.Total++
		if c.Dynamic {
			r.Dynamic++
			r.Refused = append(r.Refused, fmt.Sprintf(
				"%s:%d: the Use of this command is not a string literal, so its shape cannot be judged; write the Use as a literal",
				c.File, c.Line))
			continue
		}
		if c.Root || !strings.Contains(c.Word, "-") || gitHooks[c.Word] {
			continue
		}
		listed := false
		for i, e := range allow {
			if e.File == c.File && e.Word == c.Word {
				used[i] = true
				listed = true
			}
		}
		if listed {
			continue
		}
		r.Refused = append(r.Refused, fmt.Sprintf(
			"%s:%d: %q is a hyphenated subcommand; nest it as a noun and a verb: %q",
			c.File, c.Line, c.Word, strings.Join(SplitUse(c.Word), " ")))
	}
	for i, e := range allow {
		if !used[i] {
			r.Stale = append(r.Stale, fmt.Sprintf(
				"allowlist line %d: %s %q matches no hyphenated subcommand any more; delete the entry",
				e.Line, e.File, e.Word))
		}
	}
	sort.Strings(r.Refused)
	return r
}

func run(out io.Writer, dir, allowPath string) error {
	var allow []Entry
	if allowPath != "" {
		fh, err := os.Open(allowPath)
		if err != nil {
			return cli.Unanswerable("%s", err)
		}
		allow, err = ParseAllowlist(fh)
		fh.Close()
		if err != nil {
			return cli.Unanswerable("%s", err)
		}
	}
	cmds, unread := Scan(dir)
	r := Check(cmds, allow)
	r.Unread = unread
	for _, u := range r.Unread {
		fmt.Fprintf(out, "UNREAD: %s\n", u)
	}
	for _, s := range r.Refused {
		fmt.Fprintln(out, s)
	}
	for _, s := range r.Stale {
		fmt.Fprintln(out, s)
	}
	switch {
	case len(r.Unread) > 0:
		fmt.Fprintf(out, "cmdshape: %d source(s) could not be read: not a verdict\n", len(r.Unread))
		return cli.FromStatus(2)
	case len(r.Refused)+len(r.Stale) > 0:
		fmt.Fprintf(out, "cmdshape: %d hyphenated subcommand(s), %d stale allowlist entr(y/ies)\n", len(r.Refused), len(r.Stale))
		return cli.FromStatus(1)
	}
	fmt.Fprintf(out, "cmdshape: clean: %d commands read, every Use judged, %d allowlisted\n",
		r.Total, len(allow))
	return nil
}

func main() {
	fleet.WarnIfStale(os.Stderr)
	cli.Run(RootCmd())
}

// RootCmd builds the command. Tests drive it through SetArgs.
func RootCmd() *cobra.Command {
	var allow string
	c := cli.New("cmdshape [--allowlist file] [dir]",
		"Refuse a hyphenated subcommand: fleet CLIs nest NOUN VERB", longHelp)
	c.Args = cobra.MaximumNArgs(1)
	c.RunE = func(cmd *cobra.Command, args []string) error {
		dir := "."
		if len(args) == 1 {
			dir = args[0]
		}
		return run(cli.Out(cmd), dir, allow)
	}
	c.Flags().StringVar(&allow, "allowlist", "", "file of grandfathered `<file> <use word> # <reason>` lines")
	return c
}
