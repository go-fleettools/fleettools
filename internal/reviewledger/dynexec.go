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
				end := i + 1
				for end < len(ws) && !(ws[end].static && (ws[end].text == ";" || ws[end].text == "+")) {
					end++
				}
				// a data program (grep, rg...) that merely names a gated tool
				// as an argument runs nothing the input could change
				if mentionsGate(command) && !namedOnlyByData(command, ws[i+1:end]) {
					return fmt.Errorf("find %s runs a command that cannot be judged", ws[i].text)
				}
				if i+1 < len(ws) && (!ws[i+1].static || contains(shells, lowerBase(ws[i+1].text)) || lowerBase(ws[i+1].text) == "eval") {
					return fmt.Errorf("find %s into a shell runs a program that is not a literal", ws[i].text)
				}
				if err := runnerCommandErr("find "+ws[i].text, ws[i+1:end], nil); err != nil {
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
		at := -1
		var repls []string
		switch prog {
		case "parallel":
			var err error
			if at, repls, err = parallelScan(ws); err != nil {
				return err
			}
		case "xargs":
			at, repls = xargsScan(ws)
		}
		if (prog == "xargs" || prog == "parallel") && mentionsGate(command) && !(at > 0 && namedOnlyByData(command, ws[at:])) {
			return fmt.Errorf("%s runs what it reads from standard input: it cannot be judged", prog)
		}
		if at > 0 {
			return runnerCommandErr(prog, ws[at:], repls)
		}
	}
	return nil
}

// xargsRunsData: ws starts at an xargs call whose program, found by xargs'
// own option table (a replacement string is not it), is a data call.
func xargsRunsData(ws []word) bool {
	at, _ := xargsScan(ws)
	return at > 0 && dataCall(ws[at:])
}

// runnerData: ws is an xargs call, or a find with an -exec family clause,
// whose program is a data call: ws[from:to] is that call. from is -1 when it
// is not (every other shape, a computed word, a runner with no command).
func runnerData(ws []word) (from, to int) {
	if len(ws) == 0 || !ws[0].static {
		return -1, -1
	}
	switch lowerBase(ws[0].text) {
	case "xargs":
		at, _ := xargsScan(ws)
		if at > 0 && dataCall(ws[at:]) {
			return at, len(ws)
		}
	case "find":
		for i := 1; i < len(ws); i++ {
			switch ws[i].text {
			case "-exec", "-execdir", "-ok", "-okdir":
				end := i + 1
				for end < len(ws) && !(ws[end].static && (ws[end].text == ";" || ws[end].text == "+")) {
					end++
				}
				if end == len(ws) || end == i+1 || !dataCall(ws[i+1:end]) {
					return -1, -1
				}
				return i + 1, end
			}
		}
	}
	return -1, -1
}

// namedOnlyByData: cmd is a data call (grep, rg...) and, with the gated words
// of ITS arguments taken out of command (one occurrence each), nothing in
// command names a gated tool: `git ls-files | xargs grep -n ghmerge` searches
// for the name, it runs nothing. A mention anywhere else (`echo ghmerge |
// xargs grep x`, `find -name ghmerge -exec grep x {} +`) still refuses; a word
// whose text is not found in command (quoting) is left in, so it refuses too.
func namedOnlyByData(command string, cmd []word) bool {
	if len(cmd) == 0 || !dataCall(cmd) {
		return false
	}
	rest := command
	for _, w := range cmd {
		if w.static && mentionsGate(w.text) {
			rest = strings.Replace(rest, w.text, "", 1)
		}
	}
	return !mentionsGate(rest)
}

// wrapperSpec is the option table of a program that runs one of its arguments
// as a program: which options take a value, how many words precede the program.
// An option or a letter that is not in the table is refused: the table is the
// only thing that tells an option's value from the program.
type wrapperSpec struct {
	values, flags         string // short letters that take a value (glued or next word) and that do not
	longValues, longFlags []string
	positional            int  // words before the program (`timeout 5`, `flock FILE`, `chroot DIR`)
	assigns               bool // NAME=value words before the program
	numeric               bool // `-5`
	arch                  bool // `-arm64`
}

// hasWrapperSpec is false for a wrapper without a table: it is refused,
// never skipped by guessing.
func hasWrapperSpec(p string) bool {
	_, ok := wrapperSpecs[p]
	return ok
}

var wrapperSpecs = map[string]wrapperSpec{
	// GNU env: --default-signal, --ignore-signal and --block-signal take their
	// value only GLUED (`--default-signal=INT`, `[=SIG]` in env(1)): the next
	// word is the program, so they are flags here (the glued form is handled by
	// the `=` split of wrapperSkip).
	"env":        {values: "uCPa", flags: "i0v-", longValues: []string{"unset", "chdir", "argv0"}, longFlags: []string{"ignore-environment", "null", "debug", "list-signal-handling", "block-signal", "default-signal", "ignore-signal"}, assigns: true},
	"command":    {flags: "pvV"},
	"exec":       {values: "a", flags: "cl"},
	"nohup":      {},
	"time":       {values: "fo", flags: "pavVq", longValues: []string{"format", "output"}, longFlags: []string{"portability", "append", "verbose", "quiet"}},
	"nice":       {values: "n", longValues: []string{"adjustment"}, numeric: true},
	"sudo":       {values: "ugphCDRTUrt", flags: "AbEHnPSBkK", longValues: []string{"user", "group", "host", "prompt", "close-from", "chdir", "chroot", "role", "type", "command-timeout", "other-user"}, longFlags: []string{"background", "set-home", "non-interactive", "stdin", "askpass", "reset-timestamp", "remove-timestamp", "preserve-env", "bell"}, assigns: true},
	"brief":      {values: "n", flags: "h", longValues: []string{"n"}, longFlags: []string{"head", "help"}},
	"timeout":    {values: "sk", flags: "fpv", longValues: []string{"signal", "kill-after"}, longFlags: []string{"foreground", "preserve-status", "verbose"}, positional: 1},
	"builtin":    {},
	"setsid":     {flags: "cfw", longFlags: []string{"ctty", "fork", "wait"}},
	"stdbuf":     {values: "ioe", longValues: []string{"input", "output", "error"}},
	"ionice":     {values: "cnpP", flags: "t", longValues: []string{"class", "classdata", "pid", "pgid", "uid"}, longFlags: []string{"ignore"}},
	"caffeinate": {values: "tw", flags: "dimsu"},
	"arch":       {values: "de", flags: "c", arch: true},
	"flock":      {values: "wE", flags: "sxunoF", longValues: []string{"timeout", "wait", "conflict-exit-code"}, longFlags: []string{"shared", "exclusive", "unlock", "nonblock", "nb", "close"}, positional: 1},
	"chroot":     {longValues: []string{"userspec", "groups"}, longFlags: []string{"skip-chdir"}, positional: 1},
	"setpriv":    {longValues: []string{"reuid", "regid", "ruid", "rgid", "euid", "egid", "groups", "inh-caps", "ambient-caps", "bounding-set", "securebits", "selinux-label", "apparmor-profile", "pdeathsig"}, longFlags: []string{"clear-groups", "init-groups", "keep-groups", "no-new-privs", "reset-env", "list-caps", "dump"}},
	"doas":       {values: "uC", flags: "ns"},
	"script":     {values: "t", flags: "aeFkqr", positional: 1},
	"watch":      {values: "n", flags: "bcdeghpqtwx", longValues: []string{"interval"}, longFlags: []string{"beep", "errexit", "chgexit", "color", "differences", "exec", "no-color", "no-title", "precise"}},
	"busybox":    {},
	"unbuffer":   {flags: "p"},
	"pkexec":     {values: "u", longValues: []string{"user"}, longFlags: []string{"disable-internal-agent"}},
}

var (
	archRe       = regexp.MustCompile(`^-(arm64e?|x86_64h?|i386|ppc64?|32|64)$`)
	numericOptRe = regexp.MustCompile(`^-[0-9]+$`)
)

// runnerPrograms are the only programs xargs, parallel and find -exec may run
// (besides a gated tool, an interpreter with a literal script, and the wrappers
// of wrapperSpecs, which are unwrapped to reach one of these).
//
// WHY A SHORT LIST. Under an input-feeding runner the arguments of the program
// are the input lines (or the found file names), which this gate never sees.
// A program that can run one of its ARGUMENTS as a program, through an option
// (`git -c alias.x=!cmd`, `go run`, `go test -exec`, `make --eval`, `npm exec`,
// `cargo run`, `sed -e 1e…`, `tar --to-command`, `sort --compress-program`,
// `split --filter`, `rg --pre`, `man -P`, `find -exec`, `open -a`…), can
// therefore be made to run ANYTHING by what the input says, whatever the words
// of the command line are. Reading the static words and judging the call by
// them (dataCall) is unsound here for the same reason. So the rule is: the
// program must be unable to run an argument as a program WHATEVER its arguments
// are. The list below holds only programs that have no such option, each for
// that reason; everything else, known or not, is refused. The gate refuses on
// doubt, and the cost is false refusals (`xargs git …`, `xargs sort`,
// `parallel -j 2 7z`), which is accepted: run those outside a runner, or with
// the program's arguments spelled out in the command.
//
// A program that only prints its arguments or reads the files they name, or
// that makes, removes, moves or modifies files (their writes are judged by the
// callers): none of them has an option that names a program to run.
var runnerPrograms = []string{
	// print their arguments
	"echo", "printf", "true", "false", "pwd", "seq", "yes", "sleep", "uname", "hostname", "whoami", "id",
	// read the files they name and print
	"cat", "head", "tail", "wc", "ls", "stat", "du", "file", "cksum", "md5", "md5sum", "shasum", "sha1sum", "sha256sum",
	"grep", "egrep", "fgrep", "diff", "cmp", "test",
	// text filters and path arithmetic
	"basename", "dirname", "readlink", "realpath", "tr", "cut", "uniq", "rev", "tac", "fold", "nl", "paste", "comm", "join",
	// make, remove, move or modify files
	"touch", "mkdir", "rmdir", "rm", "mv", "cp", "ln", "chmod", "chown", "chgrp", "gofmt",
	// compress and decompress the files they name (no option runs a program)
	"gzip", "gunzip", "zcat",
}

// replScriptRe: a word that is a replacement string of parallel and find (`{}`,
// `{.}`, `{/}`, `{#}`, `{1}`), as opposed to program text that holds braces.
var replScriptRe = regexp.MustCompile(`^\{[0-9#%./]*\}$`)

// replWord refuses a word that holds a replacement string, or `{` (the default
// `{}` of parallel and find): where the runner substitutes the input, the word
// is whatever the input says, so it cannot stand where an option, a
// positional word or the program is expected.
func replWord(who, t string, repls []string) error {
	if strings.Contains(t, "{") {
		return fmt.Errorf("%s: the word %s holds a replacement string: where it stands (an option or the program) it is whatever the input says", who, t)
	}
	for _, r := range repls {
		if r != "" && strings.Contains(t, r) {
			return fmt.Errorf("%s: the word %s holds the replacement string %s: where it stands (an option or the program) it is whatever the input says", who, t, r)
		}
	}
	return nil
}

// watchRunsExec: the options of a watch call (the words wrapperSkip took)
// include -x/--exec; without it watch passes the rest to `sh -c`.
func watchRunsExec(opts []word) bool {
	for _, o := range opts {
		t := o.text
		if t == "--exec" {
			return true
		}
		if len(t) > 1 && t[0] == '-' && t[1] != '-' {
			for k := 1; k < len(t); k++ {
				if t[k] == 'x' {
					return true
				}
				if t[k] == 'n' { // a value letter: the rest is its value
					break
				}
			}
		}
	}
	return false
}

// wrapperSkip returns how many words of rest (the words after the wrapper p)
// are its options and its leading positional words; the program starts there.
func wrapperSkip(who, p string, spec wrapperSpec, rest []word) (int, error) {
	j := 0
opts:
	for j < len(rest) && rest[j].static {
		t := rest[j].text
		switch {
		case t == "--":
			j++
			break opts
		case spec.assigns && assignRe.MatchString(t), spec.arch && archRe.MatchString(t), spec.numeric && numericOptRe.MatchString(t):
			j++
		case t == "-" && strings.Contains(spec.flags, "-"):
			j++
		case strings.HasPrefix(t, "--"):
			name, _, has := strings.Cut(t[2:], "=")
			switch {
			case contains(spec.longValues, name):
				j++
				if !has {
					j++
				}
			case contains(spec.longFlags, name):
				j++
			default:
				return 0, fmt.Errorf("%s runs %s with the option %s, which is not modelled: its value cannot be told from the program", who, p, t)
			}
		case strings.HasPrefix(t, "-") && len(t) > 1:
			skip := 1
			for k := 1; k < len(t); k++ {
				if strings.IndexByte(spec.values, t[k]) >= 0 {
					if k == len(t)-1 {
						skip = 2
					}
					break
				}
				if strings.IndexByte(spec.flags, t[k]) < 0 {
					return 0, fmt.Errorf("%s runs %s with the option -%c, which is not modelled: its value cannot be told from the program", who, p, t[k])
				}
			}
			j += skip
		default:
			break opts
		}
	}
	// A computed word (`$Z`, a substitution) in the options or in the positional
	// words may expand to nothing, to an option or to several words: which word
	// is the program then depends on it. The scan stops at it, and counting the
	// positional words from there would take the wrong word for the program
	// (`xargs script $Z ls` with Z unset is `script ls`: ls is the typescript
	// file and the input line is the command). Refused.
	for k := j; k < len(rest) && k < j+max(spec.positional, 1); k++ {
		if !rest[k].static {
			return 0, fmt.Errorf("%s runs %s after the word %s: how many words it takes, and which is the program, cannot be known", who, p, rest[k].why)
		}
	}
	return j + spec.positional, nil
}

// xargsValueLetters and xargsLongValues are the xargs options (GNU and BSD)
// whose value is the next word when it is not glued.
const xargsValueLetters = "nILPsdEaJRS"

// `--max-lines`, `--eof` and `--replace` (GNU `-l`, `-e`, `-i`) take their value
// only glued, as `-iR`, `--replace=R`: the next word is the command.
var xargsLongValues = []string{"max-args", "max-procs", "max-chars", "delimiter", "arg-file", "process-slot-var"}

// xargsCommand returns the index in ws of the command of an xargs call, or -1
// when it names none (xargs then runs echo).
func xargsCommand(ws []word) int {
	at, _ := xargsScan(ws)
	return at
}

// xargsScan is xargsCommand that also returns the replacement strings the
// options define (`-I R`, `-J R`, `-iR`, `--replace=R`): a program word equal
// to one of them is an input line.
func xargsScan(ws []word) (int, []string) {
	var repls []string
	for i := 1; i < len(ws); i++ {
		if !ws[i].static {
			return i, repls
		}
		t := ws[i].text
		switch {
		case t == "--":
			if i+1 < len(ws) {
				return i + 1, repls
			}
			return -1, repls
		case strings.HasPrefix(t, "--"):
			name, v, hasValue := strings.Cut(t[2:], "=")
			if name == "replace" {
				repls = append(repls, v)
			}
			if !hasValue && contains(xargsLongValues, name) {
				i++
				if i < len(ws) && !ws[i].static {
					return i, repls // a computed value may be nothing: the next word is then the value
				}
			}
		case strings.HasPrefix(t, "-") && len(t) > 1:
			for k := 1; k < len(t); k++ {
				c := t[k]
				v := t[k+1:]
				if c == 'i' || c == 'e' || c == 'l' {
					if c == 'i' {
						repls = append(repls, v)
					}
					break
				}
				if strings.IndexByte(xargsValueLetters, c) >= 0 {
					if v == "" {
						i++
						if i < len(ws) && !ws[i].static {
							return i, repls // a computed value may be nothing: the next word is then the value
						}
						if i < len(ws) {
							v = ws[i].text
						}
					}
					if c == 'I' || c == 'J' {
						repls = append(repls, v)
					}
					break
				}
			}
		default:
			return i, repls
		}
	}
	return -1, repls
}

// runnerCommandErr judges the command that xargs, parallel and find -exec run
// on each input like a top-level program name: a wrapper (`env`, `timeout 60`,
// `arch -arm64`, `xargs`, `parallel`…) or an interpreter with no static program
// or script after it runs what it is fed, an input line (as the program) or the
// stream (as the program text); so does `make -f -`; and a replacement string
// (`{}`) in the program position is whatever the input says.
func runnerCommandErr(who string, cmd []word, repls []string) error {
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
		if err := replWord(who, t, repls); err != nil {
			return err
		}
		rest := cmd[at+1:]
		switch {
		case p == "xargs":
			i, more := xargsScan(cmd[at:])
			if i < 0 {
				return nil
			}
			// every word the nested xargs consumed (its options, their values)
			// is checked, not only the program: `xargs -I X xargs -n X ls`
			for _, w := range cmd[at+1 : at+i] {
				if err := replWord(who, w.text, repls); err != nil {
					return err
				}
			}
			repls = append(repls, more...)
			at += i
			continue
		case p == "parallel":
			i, more, err := parallelScan(cmd[at:])
			if err != nil {
				return err
			}
			// a scan that finds no command is i <= 0, never a position
			if i <= 0 {
				return nil
			}
			for _, w := range cmd[at+1 : at+i] {
				if err := replWord(who, w.text, repls); err != nil {
					return err
				}
			}
			repls = append(repls, more...)
			at += i
			continue
		case p == "su":
			return fmt.Errorf("%s runs su: a login shell or a -c text, which cannot be judged", who)
		case hasWrapperSpec(p):
			spec := wrapperSpecs[p]
			j, err := wrapperSkip(who, p, spec, rest)
			if err != nil {
				return err
			}
			if j >= len(rest) {
				return fmt.Errorf("%s runs %s with no program after it: the program is an input line, which cannot be judged", who, p)
			}
			// the options, their values and the positional words (the words
			// wrapperSkip took) are checked, not only the program word:
			// `xargs -I i env -i ls` makes the option whatever the input says
			for _, w := range rest[:j] {
				if err := replWord(who, w.text, repls); err != nil {
					return err
				}
			}
			// watch passes its words to `sh -c` unless it is given -x/--exec
			if p == "watch" && !watchRunsExec(rest[:j]) {
				return fmt.Errorf("%s runs watch without -x: its words are a shell text (sh -c), which cannot be judged", who)
			}
			at += 1 + j
			continue
		case contains(interpreters, p):
			// the script is the first word that is not a flag: when it is a
			// replacement string (`find -exec python {} ;`, `xargs -I X perl X`)
			// the program text is the file or the line the input names. A `{`
			// elsewhere in it is program text (`awk '{print $1}'`).
			for _, r := range rest {
				if r.static && !isFlag(r.text) {
					if replScriptRe.MatchString(r.text) {
						return fmt.Errorf("%s runs %s on the script %s: it is whatever the input says", who, t, r.text)
					}
					for _, rs := range repls {
						if rs != "" && strings.Contains(r.text, rs) {
							return fmt.Errorf("%s runs %s on the script %s, which holds the replacement string %s: it is whatever the input says", who, t, r.text, rs)
						}
					}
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
		// a shell or eval behind the runner (directly or behind a wrapper: `find
		// -exec env sh {} ;`, `-exec busybox sh -c {}`) runs the found file, the
		// input line or its name as program text
		if contains(shells, p) || p == "eval" {
			return fmt.Errorf("%s runs %s: a shell behind a runner runs a program that cannot be judged", who, t)
		}
		if contains(gatedTools, p) || contains(runnerPrograms, p) {
			return nil
		}
		return fmt.Errorf("%s runs %s, which is not known to be unable to run one of its arguments as a program: its arguments are what the input says", who, t)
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
	at, _, err := parallelScan(ws)
	return at, err
}

// floatRe and looseNumberRe: what Getopt::Long takes for a number (`:f`), and
// the words that look like one without being one, which cannot be told apart
// from a command word and are refused.
var (
	floatRe       = regexp.MustCompile(`^[-+]?([0-9]+\.?[0-9]*|\.[0-9]+)([eE][-+]?[0-9]+)?$`)
	looseNumberRe = regexp.MustCompile(`^[-+.]?[0-9][-+.0-9_eE]*$|^[-+]\.[-+.0-9_eE]*$`)
)

// optionalTakes models Getopt::Long (bundling, require_order) on an option with
// an OPTIONAL value, `replace|i:s`, `eof|e:s`, `max-lines|l:f` in src/parallel:
// the word after it, ws[i], is its value unless it looks like an option (string)
// or is not a number (numeric). A word that may be either way (a lone `-`, a
// `+x`, a number-like word that is none) is an error: it cannot be told from the
// command.
func optionalTakes(ws []word, i int, numeric bool) (bool, error) {
	if i >= len(ws) {
		return false, nil
	}
	if !ws[i].static {
		return false, fmt.Errorf("parallel: the word after an option with an optional value is %s: it may be its value or the command", ws[i].why)
	}
	t := ws[i].text
	switch {
	case numeric && floatRe.MatchString(t):
		return true, nil
	case numeric && looseNumberRe.MatchString(t):
		return false, fmt.Errorf("parallel: %q after an option with an optional number may or may not be its value", t)
	case numeric:
		return false, nil
	case t == "--":
		return false, nil
	case t == "-" || len(t) > 1 && t[0] == '+':
		return false, fmt.Errorf("parallel: %q after an option with an optional value may or may not be its value", t)
	}
	return len(t) < 2 || t[0] != '-', nil
}

// parallelScan is parallelCommand that also returns the replacement strings the
// options define: a program word equal to one of them is an input line.
func parallelScan(ws []word) (int, []string, error) {
	var repls []string
	readsInput := false // an option that makes it read a file or the standard input
	for i := 1; i < len(ws); i++ {
		w := ws[i]
		if !w.static {
			return 0, nil, fmt.Errorf("parallel: a word that is %s stands where its command or an option should: it cannot be judged", w.why)
		}
		t := w.text
		switch {
		case t == "--":
		case strings.HasPrefix(t, ":::"):
			// `parallel ::: 'cmd' …` runs the literal words of the command line
			// as commands: judged like any other literal, unless a file or the
			// standard input feeds it too.
			if readsInput || t != ":::" {
				return 0, nil, fmt.Errorf("parallel without a command runs each line it reads as a command: it cannot be judged")
			}
			for _, a := range ws[i+1:] {
				if !a.static || strings.HasPrefix(a.text, "::::") {
					return 0, nil, fmt.Errorf("parallel without a command runs each line it reads as a command: it cannot be judged")
				}
			}
			return -1, nil, nil
		case t == "--version" || t == "--help" || t == "-h" || t == "-V":
			return -1, nil, nil
		case strings.HasPrefix(t, "--"):
			name, _, hasValue := strings.Cut(t[2:], "=")
			switch {
			case name == "arg-sep" || name == "arg-file-sep":
				// they rename `:::` and `::::`: the word that stands for the
				// separator would be taken for the command
				return 0, nil, fmt.Errorf("parallel option %s renames the argument separator: the command cannot be told from its arguments", t)
			case contains(parallelInfoFlags, name):
				return -1, nil, nil
			case contains(parallelLongFlags, name):
				readsInput = readsInput || strings.HasPrefix(name, "pipe") || name == "spreadstdin"
			case contains(parallelLongOptional, name):
				v := ""
				if hasValue {
					_, v, _ = strings.Cut(t, "=")
				} else {
					take, err := optionalTakes(ws, i+1, name == "max-lines")
					if err != nil {
						return 0, nil, err
					}
					if take {
						i++
						v = ws[i].text
					}
				}
				if name == "replace" {
					repls = append(repls, v)
				}
			case contains(parallelLongValues, name):
				readsInput = readsInput || name == "arg-file"
				v := ""
				if hasValue {
					_, v, _ = strings.Cut(t, "=")
				} else if i++; i < len(ws) && !ws[i].static {
					// which word is the command then is not known
					return 0, nil, fmt.Errorf("parallel option %s takes %s: a computed word stands where its value should, and the command cannot be told from it", t, ws[i].why)
				} else if i < len(ws) {
					v = ws[i].text
				}
				if name == "parens" {
					// the value is cut in two halves, the opening and the closing
					// paren: `--parens cp` makes `c` and `p` the brackets of every
					// replacement string, so `{}` becomes `c}`
					h := len(v) / 2
					repls = append(repls, v, v[:h], v[h:])
				} else if f := strings.Fields(v); len(f) > 0 && contains(parallelReplNames, name) {
					repls = append(repls, f[0]) // `--rpl 'TAG perl'`: the tag
				}
			default:
				return 0, nil, fmt.Errorf("parallel option %s is not modelled: it cannot be told from a command", t)
			}
		case strings.HasPrefix(t, "-") && len(t) > 1:
			for k := 1; k < len(t); k++ {
				c := t[k]
				v := t[k+1:]
				switch {
				case c == 'i' || c == 'e' || c == 'l':
					// optional value: glued, else the next word if Getopt::Long takes it
					switch {
					case v == "":
						take, err := optionalTakes(ws, i+1, c == 'l')
						if err != nil {
							return 0, nil, err
						}
						if take {
							i++
							v = ws[i].text
						}
					case c == 'l' && !floatRe.MatchString(v):
						return 0, nil, fmt.Errorf("parallel option %s: %q after -l may be its value or more options", t, v)
					}
					if c == 'i' {
						repls = append(repls, v)
					}
					k = len(t)
				case strings.IndexByte(parallelValueLetters, c) >= 0:
					if v == "" {
						i++
						if i < len(ws) && !ws[i].static {
							return 0, nil, fmt.Errorf("parallel option -%c takes %s: a computed word stands where its value should, and the command cannot be told from it", c, ws[i].why)
						} else if i < len(ws) {
							v = ws[i].text
						}
					}
					readsInput = readsInput || c == 'a'
					if c == 'I' {
						repls = append(repls, v)
					}
					k = len(t)
				case strings.IndexByte(parallelFlagLetters, c) < 0:
					return 0, nil, fmt.Errorf("parallel option -%c is not modelled: it cannot be told from a command", c)
				}
			}
		default:
			if t == "" {
				return 0, nil, fmt.Errorf("parallel with an empty command word runs each line it reads as a command: it cannot be judged")
			}
			if t[0] == '+' {
				// `--plus` words: `+Ix/ls` defines the replacement string `x/ls` and
				// `+termseq=…` an option; the command is not that word
				return 0, nil, fmt.Errorf("parallel word %s starts with +: it may be an option that defines a replacement string, so the command cannot be told", t)
			}
			return i, repls, nil
		}
	}
	return 0, nil, fmt.Errorf("parallel without a command runs each line it reads as a command: it cannot be judged")
}

// GNU parallel options: the short letters that take a value (the rest of the
// word, or the next word), the ones that do not, and the long names of each.
//
// Audited as a WHOLE against the OPTIONS section of parallel.pod (the gitGNU
// mirror of GNU parallel's manual, fetched 2026-12-14, 195 option items read
// from line 373 to 2508): a letter or a name the manual does not list is
// refused, `-n` is a value letter, and `--arg-sep`/`--arg-file-sep` rename
// `:::`/`::::` so they are refused. That mirror is old: `--ctagstring`,
// `--limit` and `--results-format` are kept from the current releases, and are
// not in it.
//
// `-i`/`--replace`, `-e`/`--eof` and `-l`/`--max-lines` take an OPTIONAL value
// (`replace|i:s`, `eof|e:s`, `max-lines|l:f` in src/parallel of release
// 20261022, read in the reference clone, with Getopt::Long configured
// `bundling`, `require_order`): glued, or the next word, see optionalTakes.
const (
	parallelValueLetters = "aSjINLdEJCnPs"
	parallelFlagLetters  = "kqvtuxr0mXpM"
)

// parallelReplNames are the options whose value is a replacement string.
var parallelReplNames = []string{"rpl", "seqreplace", "slotreplace", "basenamereplace", "bnr", "basenameextensionreplace", "bner", "dirnamereplace", "dnr", "extensionreplace", "er"}

var parallelLongFlags = []string{"dry-run", "pipe", "pipepart", "spreadstdin", "keep-order", "quote", "verbose", "tag", "ungroup", "group", "line-buffer", "null", "xargs", "bar", "eta", "progress", "shuf", "link", "resume", "resume-failed", "plus", "cleanup", "interactive", "no-run-if-empty", "round-robin", "files", "output-as-files", "outputasfiles", "onall", "fg", "bg", "citation", "silent", "semaphore", "nonall", "tty", "will-cite", "use-cpus-instead-of-cores", "skip-first-line", "no-keep-order", "retry-failed", "shellquote", "bibtex", "filter-hosts", "controlmaster", "fifo", "cat", "tee", "transfer", "tmux", "tmuxpane", "wait", "noswap", "lb", "xapply", "gnu", "round", "compress", "plain", "hgrp", "hostgroups", "record-env", "regexp", "show-limits", "number-of-cores", "number-of-cpus", "max-line-length-allowed", "remove-rec-sep", "removerecsep", "rrs", "exit"}

// parallelInfoFlags print something and exit: no command is read or run.
// `--show-limits` is NOT one: it prints the limits and then reads and runs like
// any other run (measured by the review of bcd2b25).
var parallelInfoFlags = []string{"citation", "bibtex", "number-of-cores", "number-of-cpus", "max-line-length-allowed"}

// parallelLongOptional take an optional value: `=` glued, or see optionalTakes.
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
