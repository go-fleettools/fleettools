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
var dataPrograms = []string{"ls", "cat", "head", "tail", "wc", "du", "shasum", "sha256sum", "sha1sum", "md5sum", "cksum", "stat", "file", "grep", "rg", "which", "type", "diff", "rm", "mkdir", "cd", "test", "echo", "printf", "man", "priorart", "agentsync", "ghget", "fleetverbs", "prwait", "recur", "gofmt", "gotest", "ghpr"}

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
	case "sed":
		return sedPrintCall(ws)
	case "go":
		sub := ""
		persists := false
		for i := 1; i < len(ws); i++ {
			t := ws[i].text
			if !ws[i].static {
				return false
			}
			if isArgsFlag(t) && sub == "test" && plainFlagsOnly(ws[i+1:]) {
				break
			}
			if runsProgramFlag(t) || isArgsFlag(t) {
				return false
			}
			if sub == "" && !strings.HasPrefix(t, "-") {
				sub = t
			}
			if n := strings.TrimLeft(t, "-"); n != t && (n == "w" || n == "u") {
				persists = true
			}
		}
		// `go env -w` / `-u` write the configuration every later go call
		// reads (GOFLAGS=-exec=…): not data.
		if sub == "env" && persists {
			return false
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
			case p == "gotest" && (runsProgramFlag(t) || isArgsFlag(t)):
				return false
			}
		}
		return true
	}
	return contains(dataPrograms, p)
}

var sedPrintRe = regexp.MustCompile(`^([0-9]+|\$)(,([0-9]+|\$))?[pdq]$`)

// sedPrintCall: `sed -n 1,5p FILE…`, the only sed script that runs nothing and
// writes nothing: no -i, -f, -e, -s or `e`/`w` command, one line-address
// script made of p, d or q, then the files.
func sedPrintCall(ws []word) bool {
	script := false
	for _, w := range ws[1:] {
		t := w.text
		switch {
		case !w.static && !(script && w.why == "a glob"):
			return false
		case script && strings.HasPrefix(t, "-"):
			return false // GNU sed permutes options: `1p -i f` edits in place
		case script:
		case t == "-n" || t == "-E" || t == "-r":
		case sedPrintRe.MatchString(t):
			script = true
		default:
			return false
		}
	}
	return script
}

// plainFlagsOnly: every word is a static dash flag that names no gated tool
// (`-v`, `-test.count=1`): `go test ./pkg -args -v` hands the test binary
// nothing it could run as a program of the gate.
func plainFlagsOnly(ws []word) bool {
	for _, w := range ws {
		if !w.static || !strings.HasPrefix(w.text, "-") || mentionsGate(w.text) {
			return false
		}
	}
	return true
}

// isArgsFlag: `-args` hands everything after it to the test binary, which is
// code of the repository, so its words are not data.
func isArgsFlag(t string) bool {
	return strings.TrimLeft(t, "-") == "args" && strings.HasPrefix(t, "-")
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

// gitValueLetters are the short options that take a value: the rest of a
// cluster after one is that value, not more options.
const gitValueLetters = "efABCmSG"

// gitGrepValueLetters are those of git-grep(1): -e -f -A -B -C -m take a
// value; -G (--basic-regexp), -S… are not value letters there, so `-GnO…` is a
// cluster of flags ending in the pager.
const gitGrepValueLetters = "efABCm"

// shortClusterPager: a single-dash cluster (`-iO…`) whose letters, read up to
// the first value-taking one (letters), hold `-O` (the pager). wantsValue
// reports a cluster that ends in a value letter with nothing glued after it:
// the NEXT word is then that option's value.
func shortClusterPager(t, letters string) (pager, wantsValue bool) {
	cluster, dashed := strings.CutPrefix(t, "-")
	if !dashed || strings.HasPrefix(cluster, "-") {
		return false, false
	}
	for i, r := range cluster {
		if r == 'O' {
			return true, false
		}
		if strings.ContainsRune(letters, r) {
			return false, i+len(string(r)) == len(cluster)
		}
	}
	return false, false
}

// gitDataCall: a git call whose subcommand is a gitData one, reached through
// recognised global options only, with no option that names a program.
func gitDataCall(ws []word) bool {
	sub := ""
	wantsValue := false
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
		letters := gitValueLetters
		if sub == "grep" {
			letters = gitGrepValueLetters
		}
		// `--` right after an option that takes a value (`-e --`) is that
		// value, a pattern, not the end of the options; any other `--` ends them.
		if t == "--" {
			if wantsValue {
				wantsValue = false
				continue
			}
			break
		}
		wantsValue = false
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
		// After the subcommand a bare `-c` is a count / combined-diff flag
		// (the config option only exists BEFORE the subcommand); `-c` glued
		// to text, and `-O` anywhere in a short-option cluster, name a
		// pager or a config.
		pager, wv := shortClusterPager(t, letters)
		if strings.HasPrefix(t, "-c") && t != "-c" || pager {
			return false
		}
		wantsValue = wv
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
//
// A data call is data only under the environment it was given: GIT_PAGER,
// GIT_EXTERNAL_DIFF, GIT_SSH_COMMAND, GOFLAGS… make git or go run a program, so
// an assignment other than a locale or terminal one in front of a data call
// that carries evidence is an error.
func dataEvidence(cs []call) (int, error) {
	n := 0
	persist := persistentAssignErr(cs)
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
		k := evidenceCount(strings.Join(parts, " "))
		if k > 0 {
			if err := assignmentErr(c); err != nil {
				return 0, err
			}
			if persist != nil {
				return 0, persist
			}
		}
		n += k
	}
	return n, nil
}

// harmlessAssign: the variables that only shape the output of a program.
func harmlessAssign(name string) bool {
	switch name {
	case "LANG", "LANGUAGE", "TZ", "NO_COLOR", "CLICOLOR", "TERM", "COLUMNS":
		return true
	}
	return strings.HasPrefix(name, "LC_")
}

// persistentAssignErr: `NAME=v` on a line of its own, `export NAME=v` and the
// like set a variable for every later call of the shell, so each later data
// call runs under it.
func persistentAssignErr(cs []call) error {
	for _, c := range cs {
		names := c.assigns
		if len(c.words) > 0 && c.words[0].static && contains([]string{"export", "declare", "typeset", "readonly", "local"}, c.words[0].text) {
			for _, w := range c.words[1:] {
				if !w.static {
					return fmt.Errorf("%s of %s: the variable it sets cannot be resolved", c.words[0].text, w.why)
				}
				if assignRe.MatchString(w.text) {
					name, _, _ := strings.Cut(w.text, "=")
					names = append(names, name)
				}
			}
		} else if len(c.words) > 0 {
			continue
		}
		for _, name := range names {
			if !harmlessAssign(name) {
				return fmt.Errorf("the variable %s is set for the rest of the command, whose data calls are data only without it", name)
			}
		}
	}
	return nil
}

// assignmentErr refuses a call preceded by an assignment (`NAME=v cmd`,
// `env NAME=v cmd`) of any variable that is not harmless.
func assignmentErr(c call) error {
	names := c.assigns
	if len(c.words) > 1 && c.words[0].static && lowerBase(c.words[0].text) == "env" {
		for _, w := range c.words[1:] {
			if !w.static || !assignRe.MatchString(w.text) {
				break
			}
			name, _, _ := strings.Cut(w.text, "=")
			names = append(names, name)
		}
	}
	for _, name := range names {
		if !harmlessAssign(name) {
			return fmt.Errorf("the variable %s is set for a call that is data only without it: git and go read programs from their environment", name)
		}
	}
	return nil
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

// handledPrograms have their own judgement in dynamicCall.
var handledPrograms = []string{"source", ".", "find", "cp", "mv", "ln", "install", "rsync", "dd", "tee", "go", "eval"}

// unlistedProgramErr: a program that is not a known wrapper may still run one
// of its arguments (`arch`, `flock`, `chroot`, `setpriv`, …), and the list of
// wrappers cannot be complete. In a command that names a gated tool, a call of
// a program known to be none of data, wrapper, shell or interpreter is refused
// when a glob stands among its arguments, or when its first argument that is not
// a flag is not static: where a wrapped program name would be.
func unlistedProgramErr(ce *syntax.CallExpr, ws []word) error {
	if !ws[0].static { // the caller passes the words of a call: never none
		return nil
	}
	p := lowerBase(ws[0].text)
	if contains(wrappers, p) || contains(shells, p) || contains(gatedTools, p) || contains(interpreters, p) || contains(handledPrograms, p) || dataCall(ws) {
		return nil
	}
	first := true
	for i := 1; i < len(ws); i++ {
		w := ws[i]
		if w.static {
			if !isFlag(w.text) {
				first = false
			}
			continue
		}
		if w.why == "a glob" {
			return fmt.Errorf("%s has %s among its arguments: it may run what the glob names, which cannot be told from %s", p, w.why, strings.Join(gatedTools, "/"))
		}
		if l, ok := ce.Args[i].Parts[0].(*syntax.Lit); first && !(ok && strings.HasPrefix(l.Value, "-")) {
			return fmt.Errorf("the first argument of %s is %s: it may be a program name behind it that cannot be told from %s", p, w.why, strings.Join(gatedTools, "/"))
		}
		first = false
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
				end := i + 1
				for end < len(ws) && !(ws[end].static && (ws[end].text == ";" || ws[end].text == "+")) {
					end++
				}
				if err := runnerCommandErr("find "+ws[i].text, ws[i+1:end]); err != nil {
					return err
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
		at := -1
		switch prog {
		case "parallel":
			var err error
			if at, err = parallelCommand(ws); err != nil {
				return err
			}
		case "xargs":
			at = xargsCommand(ws)
		}
		if at > 0 {
			return runnerCommandErr(prog, ws[at:])
		}
	}
	return nil
}

// runnerPrograms are the programs, beside wrappers, that run one of their
// arguments as a program.
var runnerPrograms = []string{"arch", "flock", "chroot", "setpriv", "su", "doas", "script", "watch", "busybox", "unbuffer", "pkexec"}

var durationRe = regexp.MustCompile(`^[0-9.]+[smhd]?$`)

// xargsValueLetters and xargsLongValues are the xargs options (GNU and BSD)
// whose value is the next word when it is not glued.
const xargsValueLetters = "nILPsdEaJRS"

var xargsLongValues = []string{"max-args", "max-procs", "max-lines", "max-chars", "delimiter", "arg-file", "process-slot-var"}

// xargsCommand returns the index in ws of the command of an xargs call, or -1
// when it names none (xargs then runs echo).
func xargsCommand(ws []word) int {
	for i := 1; i < len(ws); i++ {
		if !ws[i].static {
			return i
		}
		t := ws[i].text
		switch {
		case t == "--":
			if i+1 < len(ws) {
				return i + 1
			}
			return -1
		case strings.HasPrefix(t, "--"):
			name, _, hasValue := strings.Cut(t[2:], "=")
			if !hasValue && contains(xargsLongValues, name) {
				i++
			}
		case strings.HasPrefix(t, "-") && len(t) > 1:
			for k := 1; k < len(t); k++ {
				if strings.IndexByte(xargsValueLetters, t[k]) >= 0 {
					if k == len(t)-1 {
						i++
					}
					break
				}
			}
		default:
			return i
		}
	}
	return -1
}

// runnerCommandErr judges the command that xargs, parallel and find -exec run
// on each input like a top-level program name: a wrapper (`env`, `timeout 60`,
// `arch -arm64`, `xargs`, `parallel`…) or an interpreter with no static program
// or script after it runs what it is fed, an input line (as the program) or the
// stream (as the program text); so does `make -f -`; and a replacement string
// (`{}`) in the program position is whatever the input says.
func runnerCommandErr(who string, cmd []word) error {
	for i, w := range cmd {
		if w.static && strings.HasPrefix(w.text, ":::") {
			cmd = cmd[:i]
			break
		}
	}
	at := 0
	for at < len(cmd) {
		if !cmd[at].static {
			return fmt.Errorf("%s: the program word is computed (or a replacement string): it is whatever the input says", who)
		}
		t := cmd[at].text
		p := lowerBase(t)
		if strings.Contains(t, "{") {
			return fmt.Errorf("%s: the program is the replacement string %s: it is whatever the input says", who, t)
		}
		rest := cmd[at+1:]
		switch {
		case contains(wrappers, p) || contains(runnerPrograms, p):
			j := 0
			for j < len(rest) && rest[j].static && (isFlag(rest[j].text) || assignRe.MatchString(rest[j].text) || durationRe.MatchString(rest[j].text)) {
				j++
			}
			if j >= len(rest) {
				return fmt.Errorf("%s runs %s with no program after it: the program is an input line, which cannot be judged", who, p)
			}
			at += 1 + j
			continue
		case contains(interpreters, p):
			for _, r := range rest {
				if r.static && !isFlag(r.text) {
					return nil
				}
			}
			return fmt.Errorf("%s runs %s with no script after it: its program is the input stream, which cannot be judged", who, p)
		case p == "make":
			for k, r := range rest {
				if r.static && (r.text == "-f-" || r.text == "-f" && k+1 < len(rest) && rest[k+1].static && (rest[k+1].text == "-" || rest[k+1].text == "/dev/stdin")) {
					return fmt.Errorf("%s runs make -f -: its makefile is the input stream, which cannot be judged", who)
				}
			}
		}
		return nil
	}
	return nil
}

// runText: ws[from:to] joined by spaces is text a call runs as a command.
type runText struct{ from, to int }

// runTexts judges a shell or `eval` named behind a wrapper (`env sh -c …`,
// `timeout 5 bash script.sh`) exactly as at top level (stdin program, dynamic
// -c text), and returns the texts it runs so the caller parses them as
// commands too. EVERY shell-named word is judged: `env -C bash sh` names two.
func runTexts(command string, c call) ([]runText, error) {
	ws := c.words
	prog := lowerBase(ws[0].text)
	if !contains(wrappers, prog) {
		return nil, nil
	}
	var texts []runText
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
			return nil, fmt.Errorf("a shell behind %s runs a program that cannot be judged", prog)
		}
		if isShell {
			j, err := shellTextIndex(n, ws, i)
			if err != nil {
				return nil, fmt.Errorf("a shell behind %s: %w", prog, err)
			}
			if j >= 0 {
				texts = append(texts, runText{j, j + 1})
				i = j
			}
			continue
		}
		for _, a := range ws[i+1:] {
			if !a.static {
				return nil, fmt.Errorf("eval behind %s of %s: it cannot be resolved statically", prog, a.why)
			}
		}
		texts = append(texts, runText{i + 1, len(ws)})
		break
	}
	return texts, nil
}

// parallelCommand: GNU parallel with no command runs each line of its input as
// a command, a shell reading its program from standard input. The options are
// parsed (a value-taking option swallows the next word, `-j 4`, `-S host`,
// `-a file`), and the first word left is the command: its index is returned.
// `:::` before a command, an unknown option, or no word left is an error;
// --version and --help name nothing to run (-1).
func parallelCommand(ws []word) (int, error) {
	readsInput := false // an option that makes it read a file or the standard input
	for i := 1; i < len(ws); i++ {
		w := ws[i]
		if !w.static {
			return 0, fmt.Errorf("parallel: a word that is %s stands where its command or an option should: it cannot be judged", w.why)
		}
		t := w.text
		switch {
		case t == "--":
		case strings.HasPrefix(t, ":::"):
			// `parallel ::: 'cmd' …` runs the literal words of the command line
			// as commands: judged like any other literal, unless a file or the
			// standard input feeds it too.
			if readsInput || t != ":::" {
				return 0, fmt.Errorf("parallel without a command runs each line it reads as a command: it cannot be judged")
			}
			for _, a := range ws[i+1:] {
				if !a.static || strings.HasPrefix(a.text, "::::") {
					return 0, fmt.Errorf("parallel without a command runs each line it reads as a command: it cannot be judged")
				}
			}
			return -1, nil
		case t == "--version" || t == "--help" || t == "-h" || t == "-V":
			return -1, nil
		case strings.HasPrefix(t, "--"):
			name, _, hasValue := strings.Cut(t[2:], "=")
			switch {
			case name == "arg-sep" || name == "arg-file-sep":
				// they rename `:::` and `::::`: the word that stands for the
				// separator would be taken for the command
				return 0, fmt.Errorf("parallel option %s renames the argument separator: the command cannot be told from its arguments", t)
			case contains(parallelInfoFlags, name):
				return -1, nil
			case contains(parallelLongFlags, name):
				readsInput = readsInput || strings.HasPrefix(name, "pipe") || name == "spreadstdin"
			case contains(parallelLongOptional, name):
			case contains(parallelLongValues, name):
				readsInput = readsInput || name == "arg-file"
				if !hasValue {
					i++
				}
			default:
				return 0, fmt.Errorf("parallel option %s is not modelled: it cannot be told from a command", t)
			}
		case strings.HasPrefix(t, "-") && len(t) > 1:
			for k := 1; k < len(t); k++ {
				if strings.IndexByte(parallelValueLetters, t[k]) >= 0 {
					readsInput = readsInput || t[k] == 'a'
					if k == len(t)-1 {
						i++
					}
					break
				}
				if strings.IndexByte(parallelFlagLetters, t[k]) < 0 {
					return 0, fmt.Errorf("parallel option -%c is not modelled: it cannot be told from a command", t[k])
				}
			}
		default:
			if t == "" {
				return 0, fmt.Errorf("parallel with an empty command word runs each line it reads as a command: it cannot be judged")
			}
			return i, nil
		}
	}
	return 0, fmt.Errorf("parallel without a command runs each line it reads as a command: it cannot be judged")
}

// GNU parallel options: the short letters that take a value (the rest of the
// word, or the next word), the ones that do not, and the long names of each.
//
// Audited as a WHOLE against the OPTIONS section of parallel.pod (the gitGNU
// mirror of GNU parallel's manual, fetched 2026-12-14, 195 option items read
// from line 373 to 2508): a letter or a name the manual does not list is
// refused, `-n` is a value letter, `-l`/`-e`/`-i` and `--eof`/`--replace`/
// `--max-lines` take their value only glued (`=`), so they never swallow the
// next word, and `--arg-sep`/`--arg-file-sep` rename `:::`/`::::` so they are
// refused. That mirror is old: `--ctagstring`, `--limit` and `--results-format`
// are kept from the current releases, and are not in it.
const (
	parallelValueLetters = "aSjINLdEJCnPs"
	parallelFlagLetters  = "kqvtuxr0mXpiM"
)

var parallelLongFlags = []string{"dry-run", "pipe", "pipepart", "spreadstdin", "keep-order", "quote", "verbose", "tag", "ungroup", "group", "line-buffer", "null", "xargs", "bar", "eta", "progress", "shuf", "link", "resume", "resume-failed", "plus", "cleanup", "interactive", "no-run-if-empty", "round-robin", "files", "output-as-files", "outputasfiles", "onall", "fg", "bg", "citation", "silent", "semaphore", "nonall", "tty", "will-cite", "use-cpus-instead-of-cores", "skip-first-line", "no-keep-order", "retry-failed", "shellquote", "bibtex", "filter-hosts", "controlmaster", "fifo", "cat", "tee", "transfer", "tmux", "tmuxpane", "wait", "noswap", "lb", "xapply", "gnu", "round", "compress", "plain", "hgrp", "hostgroups", "record-env", "regexp", "show-limits", "number-of-cores", "number-of-cpus", "max-line-length-allowed", "remove-rec-sep", "removerecsep", "rrs", "exit"}

// parallelInfoFlags print something and exit: no command is read or run.
var parallelInfoFlags = []string{"citation", "bibtex", "show-limits", "number-of-cores", "number-of-cpus", "max-line-length-allowed"}

// parallelLongOptional take a value only glued with `=`.
var parallelLongOptional = []string{"eof", "replace", "max-lines"}

var parallelLongValues = []string{"arg-file", "sshlogin", "sshloginfile", "slf", "joblog", "jobs", "tmpdir", "results", "header", "colsep", "delimiter", "retries", "timeout", "load", "memfree", "max-args", "max-replace-args", "rpl", "parens", "trim", "workdir", "wd", "basefile", "return", "delay", "limit", "halt", "halt-on-error", "tagstring", "max-procs", "block", "block-size", "recstart", "recend", "nice", "ssh", "env", "max-chars", "results-format", "sqlandworker", "sqlworker", "sql", "sqlmaster", "sshdelay", "ctagstring", "bf", "res", "tf", "trc", "st", "er", "id", "profile", "termseq", "compress-program", "decompress-program", "minversion", "seqreplace", "slotreplace", "semaphorename", "semaphoretimeout", "basenamereplace", "bnr", "basenameextensionreplace", "bner", "dirnamereplace", "dnr", "extensionreplace", "transferfile"}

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

func hasWord(ws []word, t string) bool {
	for _, w := range ws {
		if w.static && w.text == t {
			return true
		}
	}
	return false
}

// flagValues records what another program may write: the value of an option
// (`--output=f`, `-o f`, `-of`) of any call is a name the command may create
// (`git log --output=f`, `sort -o f`, `tar -cf f`), whatever the program.
func flagValues(ws []word, written map[string]bool) {
	if !ws[0].static { // the words of a call: never none
		return
	}
	// what a shell, wrapper or eval is given is a program text or a wrapped
	// call, judged elsewhere
	if p := lowerBase(ws[0].text); contains(shells, p) || contains(wrappers, p) || p == "eval" {
		return
	}
	add := func(v string) {
		if v != "" && !strings.HasPrefix(v, "/dev/") {
			written[lowerBase(v)] = true
		}
	}
	for i := 1; i < len(ws); i++ {
		t := ws[i].text
		if !ws[i].static || !isFlag(t) || t == "-" || t == "--" {
			continue
		}
		next := func() string {
			if i+1 < len(ws) && ws[i+1].static && !isFlag(ws[i+1].text) {
				return ws[i+1].text
			}
			return ""
		}
		if strings.HasPrefix(t, "--") {
			name, v, hasValue := strings.Cut(t[2:], "=")
			if len(name) < 3 || !strings.HasPrefix("output", name) && name != "outfile" && name != "output-file" {
				continue // git accepts any unique prefix: --out, --outp…
			}
			if hasValue {
				add(v)
			} else {
				add(next())
			}
			continue
		}
		if t[1] == 'o' {
			if len(t) > 2 {
				add(t[2:]) // -ofile
			} else {
				add(next())
			}
		}
	}
}

// runsWritten refuses the execution of a path this command created.
func runsWritten(c call, written map[string]bool) error {
	if len(written) == 0 || len(c.words) == 0 {
		return nil
	}
	cands := c.words[:1]
	if c.words[0].static {
		p := lowerBase(c.words[0].text)
		// a program that reads a program from one of its arguments: a wrapper, a
		// shell, source, an interpreter (`python f.py`), make/just (`-f f`), and
		// `go run f.go`
		if contains(wrappers, p) || contains(shells, p) || p == "source" || p == "." || contains(interpreters, p) || p == "make" || p == "just" || p == "go" && hasWord(c.words, "run") {
			cands = c.words
		}
	}
	for _, w := range cands {
		if w.static && written[lowerBase(w.text)] {
			return fmt.Errorf("%q is run, but this same command creates it: its content is not a literal", clip(w.text))
		}
	}
	return nil
}
