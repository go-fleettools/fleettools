// Copyright (c) the go-fleettools authors.
// SPDX-License-Identifier: BSD-3-Clause

package reviewledger

import (
	"fmt"
	"regexp"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// DYNAMIC EXECUTION. A name assembled from pieces can never be matched by
// text, so the judge refuses the EXECUTION of text that is not a literal of the
// command line, whether or not a gated name appears: a shell reading its
// program from standard input or a file, `source` / `.` of a device or a file
// this command wrote, `xargs` and `find -exec` into a shell, `eval` or `sh -c`
// of a text that is not one literal, and the run of a file this command created
// (a redirect, tee, cp, mv, ln, install, rsync, dd, go build -o). What remains
// outside the seal is a fully encoded payload (base64 into a shell is a shell
// reading standard input, so it IS refused; a payload built inside an unmodelled
// interpreter is not).

// dataPrograms never execute their arguments: a gated name that is only an
// argument of one of them is data. The list is an ALLOWLIST, so an unknown
// program is not data. git, go and brief are judged by dataCall.
var dataPrograms = []string{"ls", "cat", "head", "tail", "wc", "stat", "file", "grep", "rg", "which", "type", "diff", "rm", "mkdir", "cd", "test", "echo", "printf", "man", "priorart", "agentsync", "ghget", "fleetverbs", "prwait", "recur", "gofmt", "gotest", "ghpr"}

// gitData are the git subcommands that never run an argument. Aliases cannot
// shadow a built-in; `-c` and `--config-env` can make any subcommand run a
// shell, so they disqualify the call.
var gitData = []string{"grep", "log", "commit", "diff", "show", "status", "add", "blame", "ls-files", "rev-parse", "rev-list", "shortlog", "describe", "branch"}

// goData are the go subcommands that never run an argument (-exec, -toolexec
// and -vettool name a program, so they disqualify the call).
var goData = []string{"doc", "version", "test", "vet", "list", "env", "build", "install", "fmt", "mod"}

// interpreters run a program text; with a gated mention in the command they
// are refused.
var interpreters = []string{"python", "python2", "python3", "perl", "ruby", "node", "deno", "bun", "lua", "php", "osascript", "awk", "gawk", "expect", "tclsh", "pwsh", "powershell"}

var assignRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)

// dataCall reports whether the call is a program known not to execute its
// arguments. `brief -n N -- CMD` is judged by CMD.
func dataCall(ws []word) bool {
	if len(ws) == 0 || !ws[0].static {
		return false
	}
	p := lowerBase(ws[0].text)
	switch p {
	case "brief":
		for i, w := range ws {
			if w.static && w.text == "--" {
				return dataCall(ws[i+1:])
			}
		}
		return false
	case "git":
		return gitDataCall(ws)
	case "go":
		sub := ""
		for i := 1; i < len(ws); i++ {
			t := ws[i].text
			if !ws[i].static {
				return false
			}
			if runsProgramFlag(t) {
				return false
			}
			if sub == "" && !strings.HasPrefix(t, "-") {
				sub = t
			}
		}
		return contains(goData, sub)
	case "man", "rg", "gotest":
		// each has a flag that runs a program: man -P/--pager, -H, -B, -C (a
		// config file); rg --pre, --hostname-bin; gotest -exec, -toolexec,
		// -vettool. A call that names any of them is not data.
		for _, w := range ws[1:] {
			t := w.text
			switch {
			case !w.static:
				return false
			case p == "man" && strings.HasPrefix(t, "-"):
				return false
			case p == "rg" && (strings.HasPrefix(t, "--pre") || strings.HasPrefix(t, "--hostname-bin")):
				return false
			case p == "gotest" && runsProgramFlag(t):
				return false
			}
		}
		return true
	}
	return contains(dataPrograms, p)
}

// runsProgramFlag: a go flag that names a program to run. Go's flag package
// accepts one or two leading dashes (`-exec`, `--exec`, `-exec=x`), so the
// comparison is made after trimming ALL of them.
func runsProgramFlag(t string) bool {
	n := strings.TrimLeft(t, "-")
	if n == t {
		return false
	}
	return strings.HasPrefix(n, "exec") || strings.HasPrefix(n, "toolexec") || strings.HasPrefix(n, "vettool")
}

// gitGlobalFlags are the git options that may stand before the subcommand and
// take no value and run nothing. Every other word in front of the subcommand
// is refused (fail closed): the value of an option that takes one
// (--namespace, --work-tree, --git-dir, -c, --exec-path, …) would otherwise be
// taken for the subcommand. `-C DIR` is the one option with a value that is
// modelled.
var gitGlobalFlags = []string{"--no-pager", "-p", "--paginate", "--no-replace-objects", "--literal-pathspecs", "--no-optional-locks"}

// gitProgramOptions are the full names of the git options whose value is a
// program or a config that names one. git accepts any unique PREFIX of a long
// option name, so a long option is refused when its name, up to an `=`, is a
// prefix of one of these (`--open-files-in-p=…`).
var gitProgramOptions = []string{"open-files-in-pager", "config-env", "exec-path", "upload-pack", "receive-pack", "exec", "extcmd", "config", "ext-cmd", "run", "pager"}

// gitDataCall: a git call whose subcommand is a gitData one, reached through
// recognised global options only, with no option that names a program.
func gitDataCall(ws []word) bool {
	sub := ""
	for i := 1; i < len(ws); i++ {
		if !ws[i].static {
			return false
		}
		t := ws[i].text
		if sub == "" {
			switch {
			case t == "-C":
				if i+1 >= len(ws) || !ws[i+1].static {
					return false
				}
				i++
			case contains(gitGlobalFlags, t):
			case strings.HasPrefix(t, "-"):
				return false
			default:
				sub = t
			}
			continue
		}
		if t == "--" {
			break
		}
		if !strings.HasPrefix(t, "-") {
			continue
		}
		if strings.HasPrefix(t, "--") {
			name, _, _ := strings.Cut(t[2:], "=")
			for _, full := range gitProgramOptions {
				if strings.HasPrefix(full, name) {
					return false
				}
			}
			continue
		}
		// -c (config / count), -O (pager) and any short option glued to one
		if strings.HasPrefix(t, "-c") || strings.HasPrefix(t, "-O") {
			return false
		}
	}
	return contains(gitData, sub)
}

// withoutEnvAssignments looks through `env NAME=value … CMD`: only static
// assignments are skipped (an `env` flag such as -S, which runs a string, or
// -u, stops the look), and the words of the assignments are not part of the
// returned call, so evidence in one of them is not counted as data.
func withoutEnvAssignments(ws []word) []word {
	if len(ws) < 2 || !ws[0].static || lowerBase(ws[0].text) != "env" {
		return ws
	}
	i := 1
	for i < len(ws) && ws[i].static && assignRe.MatchString(ws[i].text) {
		i++
	}
	if i == 1 {
		return ws
	}
	return ws[i:]
}

// dataEvidence counts the review evidence that stands in the arguments of data
// calls (a grep for `ghmerge --review`, a commit message). echo and printf are
// not counted: they are how a command text is written to a file that a shell
// runs later.
func dataEvidence(cs []call) int {
	n := 0
	for _, c := range cs {
		ws := withoutEnvAssignments(c.words)
		if len(ws) == 0 || !dataCall(ws) {
			continue
		}
		if p := lowerBase(ws[0].text); p == "echo" || p == "printf" {
			continue
		}
		parts := make([]string, len(ws))
		for i, w := range ws {
			parts[i] = w.text
		}
		n += evidenceCount(strings.Join(parts, " "))
	}
	return n
}

// dynamicProgramOK: a word in front of the program of a wrapped call that is
// not static is only acceptable as a flag or an assignment (`-n`, `FOO=$HOME`).
func dynamicProgramOK(w *syntax.Word) bool {
	if len(w.Parts) == 0 {
		return false
	}
	l, ok := w.Parts[0].(*syntax.Lit)
	if !ok || strings.HasPrefix(l.Value, "-") {
		// a flag spelled with a fixed dash may be glued to a run-time program name
		return false
	}
	return assignRe.MatchString(l.Value)
}

// wrapperProgramErr refuses a non-static word in program position behind a
// wrapper (`env ${G}e`, `nice gh{merge,}`), exactly as at top level.
func wrapperProgramErr(command string, ce *syntax.CallExpr, ws []word) error {
	if len(ws) == 0 || !ws[0].static || !contains(wrappers, lowerBase(ws[0].text)) {
		return nil
	}
	for i := 1; i < len(ws); i++ {
		if ws[i].static {
			n := lowerBase(ws[i].text)
			if contains(gatedTools, n) || contains(shells, n) || n == "eval" || dataCall(ws[i:]) {
				return nil
			}
			continue
		}
		if !dynamicProgramOK(ce.Args[i]) && mentionsGate(command) {
			return fmt.Errorf("a word of the program position behind %s is %s: it cannot be resolved statically, so it cannot be told from %s", lowerBase(ws[0].text), ws[i].why, strings.Join(gatedTools, "/"))
		}
	}
	return nil
}

func isFlag(t string) bool { return strings.HasPrefix(t, "-") }

// dynamicCall refuses a call that runs code the command line does not spell
// out, and records what the call writes.
func dynamicCall(command string, c call, written map[string]bool) error {
	ws := c.words
	prog := lowerBase(ws[0].text)
	addWritten := func(t string) {
		if t != "" && !strings.HasPrefix(t, "/dev/") {
			written[lowerBase(t)] = true
		}
	}
	switch {
	case prog == "source" || prog == ".":
		if len(ws) < 2 || !ws[1].static || strings.HasPrefix(ws[1].text, "/dev/") || strings.HasPrefix(ws[1].text, "/proc/") {
			return fmt.Errorf("%s reads a program from a device or a text that is not a literal path: it cannot be judged", prog)
		}
	case prog == "find":
		// what -exec/-execdir/-ok/-okdir runs is a program the parse of the
		// find call cannot resolve (`-exec {} o/r 8 $F \;` after a glob)
		for i := 1; i < len(ws); i++ {
			switch ws[i].text {
			case "-exec", "-execdir", "-ok", "-okdir":
				if mentionsGate(command) {
					return fmt.Errorf("find %s runs a command that cannot be judged", ws[i].text)
				}
				if i+1 < len(ws) && (!ws[i+1].static || contains(shells, lowerBase(ws[i+1].text)) || lowerBase(ws[i+1].text) == "eval") {
					return fmt.Errorf("find %s into a shell runs a program that is not a literal", ws[i].text)
				}
			}
		}
	case contains([]string{"cp", "mv", "ln", "install", "rsync", "dd", "tee"}, prog):
		var names []string
		for _, w := range ws[1:] {
			if !w.static {
				continue
			}
			t := w.text
			if prog == "dd" {
				if i := strings.IndexByte(t, '='); i >= 0 {
					if t[:i] == "of" {
						addWritten(t[i+1:])
					}
					t = t[i+1:]
				}
			} else if isFlag(t) {
				continue
			}
			names = append(names, t)
		}
		switch {
		case prog == "tee":
			for _, n := range names {
				addWritten(n)
			}
		case prog != "dd" && len(names) > 0:
			addWritten(names[len(names)-1])
		}
	case prog == "go":
		for i := 1; i+1 < len(ws); i++ {
			if ws[i].static && ws[i].text == "-o" && ws[i+1].static {
				addWritten(ws[i+1].text)
			}
		}
	case contains(interpreters, prog):
		if mentionsGate(command) {
			return fmt.Errorf("%s runs a program text that cannot be judged", prog)
		}
	case contains(wrappers, prog):
		if (prog == "xargs" || prog == "parallel") && mentionsGate(command) {
			return fmt.Errorf("%s runs what it reads from standard input: it cannot be judged", prog)
		}
		if prog == "parallel" && !parallelNamesACommand(ws) {
			return fmt.Errorf("parallel without a command runs each line it reads as a command: it cannot be judged")
		}
		for i := 1; i < len(ws); i++ {
			w := ws[i]
			if !w.static {
				continue
			}
			n := lowerBase(w.text)
			isShell := contains(shells, n)
			if !isShell && n != "eval" {
				continue
			}
			if prog == "xargs" || prog == "parallel" || mentionsGate(command) {
				return fmt.Errorf("a shell behind %s runs a program that cannot be judged", prog)
			}
			// the same judgement as at top level (stdin program, dynamic -c text)
			if isShell {
				if _, err := shellTextIndex(n, ws, i); err != nil {
					return fmt.Errorf("a shell behind %s: %w", prog, err)
				}
				break
			}
			for _, a := range ws[i+1:] {
				if !a.static {
					return fmt.Errorf("eval behind %s of %s: it cannot be resolved statically", prog, a.why)
				}
			}
			break
		}
	}
	return nil
}

// parallelNamesACommand: GNU parallel with no command runs each line of its
// input as a command, a shell reading its program from standard input. A command
// is a static word that is neither a flag nor a number (the value of -j N).
func parallelNamesACommand(ws []word) bool {
	for _, w := range ws[1:] {
		if !w.static || isFlag(w.text) || strings.HasPrefix(w.text, ":::") {
			continue
		}
		if strings.Trim(w.text, "0123456789") != "" {
			return true
		}
	}
	return false
}

// shellTextIndex judges the shell named by ws[at], at top level or behind a
// wrapper, in one home. It returns the index in ws of the -c text, or -1 for a
// shell that runs a literal script path; it refuses a shell whose program comes
// from standard input, or whose -c text is not a plain literal.
func shellTextIndex(prog string, ws []word, at int) (int, error) {
	ci := -1
	for i := at + 1; i < len(ws); i++ {
		if t := ws[i].text; ws[i].static && strings.HasPrefix(t, "-") && !strings.HasPrefix(t, "--") && strings.Contains(t, "c") {
			ci = i
			break
		}
	}
	if ci < 0 {
		// `sh script.sh`: a literal path of a file this command does not
		// write (runsWritten) is as far as the text goes, as for `source`.
		// Standard input (no path, -s, an option that takes a value,
		// anything computed) is refused. Measured on 1M real commands:
		// refusing every one cost 1,000+ false refusals.
		if shellRunsLiteralFile(ws[at+1:]) {
			return -1, nil
		}
		return -1, fmt.Errorf("%s runs without -c text: its program comes from standard input or a file that is not a literal path of this command", prog)
	}
	j := ci + 1
	if j < len(ws) && ws[j].static && ws[j].text == "--" {
		j++
	}
	switch {
	case j >= len(ws):
		return -1, fmt.Errorf("%s -c has no text", prog)
	case !ws[j].static:
		return -1, fmt.Errorf("the text given to %s -c is %s: it cannot be resolved statically", prog, ws[j].why)
	case len(ws) > j+1:
		return -1, fmt.Errorf("%s -c takes positional arguments: the program is not the literal alone", prog)
	}
	return j, nil
}

// shellRunsLiteralFile: the words after a shell name are plain option letters
// (e, x, u, v, n, l, f: none takes a value or reads a program) then a static
// script path.
func shellRunsLiteralFile(ws []word) bool {
	for _, w := range ws {
		if !w.static {
			return false
		}
		t := w.text
		if !isFlag(t) {
			return t != ""
		}
		if strings.HasPrefix(t, "--") || strings.Trim(t[1:], "exuvnlf") != "" || len(t) == 1 {
			return false
		}
	}
	return false
}

// runsWritten refuses the execution of a path this command created.
func runsWritten(c call, written map[string]bool) error {
	if len(written) == 0 || len(c.words) == 0 {
		return nil
	}
	cands := c.words[:1]
	if c.words[0].static && (contains(wrappers, lowerBase(c.words[0].text)) || contains(shells, lowerBase(c.words[0].text)) || lowerBase(c.words[0].text) == "source" || c.words[0].text == ".") {
		cands = c.words
	}
	for _, w := range cands {
		if w.static && written[lowerBase(w.text)] {
			return fmt.Errorf("%q is run, but this same command creates it: its content is not a literal", clip(w.text))
		}
	}
	return nil
}
