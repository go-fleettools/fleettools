package main

import (
	"fmt"
	"regexp"
	"strings"
	"sync/atomic"

	"go.yaml.in/yaml/v3"
)

// A version named through a shell variable (`pkg@${VAR}`, `pkg@$VAR`) is read
// from the env: maps that apply to the step. GitHub's env context: workflow,
// job and step `env`, the innermost definition wins. The shell syntax is
// POSIX 2.6.2: `$name` takes the longest name [A-Za-z_][A-Za-z0-9_]*, and
// `${name}` is the plain form; a modifier (`${V:-x}`) is not resolved.

const varLeftAlone = "version is a variable"

var (
	braceVarRE = regexp.MustCompile(`^\$\{([A-Za-z_][A-Za-z0-9_]*)\}$`)
	bareVarRE  = regexp.MustCompile(`^\$([A-Za-z_][A-Za-z0-9_]*)$`)
	// literalVerRE is what an env value must look like to be pinned: no
	// expression, no expansion, no quoting, no whitespace.
	literalVerRE = regexp.MustCompile(`^[A-Za-z0-9._+-]+$`)
)

// versionVar returns the variable name when ver is exactly `$NAME` or `${NAME}`.
func versionVar(ver string) (string, bool) {
	if m := braceVarRE.FindStringSubmatch(ver); m != nil {
		return m[1], true
	}
	if m := bareVarRE.FindStringSubmatch(ver); m != nil {
		return m[1], true
	}
	return "", false
}

// dynamicVersion reports whether a version is not a literal: it holds a
// shell expansion, a command substitution or a GitHub expression.
func dynamicVersion(ver string) bool {
	return strings.ContainsAny(ver, "$`{}")
}

// The rule is fail-closed: a variable is pinned only when the job provably
// cannot change it between the env: map and the use site. A script is read
// once; any mention of the name other than the plain reads `$NAME` and
// `${NAME}` (assignment, read, printf -v, unset, export, declare, a bare word)
// blocks the name from that step on, and a script that can write variables
// behind our back (eval, source, `.`, `export $(`, GITHUB_ENV, BASH_ENV) blocks
// every name. So does an earlier `uses:` other than actions/checkout (an
// action can write GITHUB_ENV), a run: that is not a plain scalar (an alias
// hides the script), and a shell that is not bash or sh.
var (
	identRE  = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]*`)
	dangerRE = regexp.MustCompile(`\b(eval|source)\b|\bexport\s+\$|(^|[\s;&|({])\.\s|\bGITHUB_ENV\b|\bBASH_ENV\b|\bGITHUB_PATH\b|RUNNER_TEMP|_runner_file|set_env|file_commands|/proc/|\benviron\b`)
)

const never = int(^uint(0) >> 1)

// scriptScans counts the scripts scanScript has read: the tests bound the cost
// of the variable path by this count, which unlike a clock is exact.
var scriptScans atomic.Int64

// scanSteps counts the units of work inside safeScript (lexer characters,
// command tokens, arguments checked): a test bounds the cost of one script by
// this count, which unlike a clock does not move with the load.
var scanSteps atomic.Int64

// scanScript returns the names a script mentions other than as a plain read,
// and whether it can write variables behind the scan's back.
func scanScript(script string) (map[string]bool, bool) {
	scriptScans.Add(1)
	scanSteps.Add(int64(len(script))) // the identifier and danger passes read every byte
	var names map[string]bool
	for _, m := range identRE.FindAllStringIndex(script, -1) {
		s, e := m[0], m[1]
		if s >= 1 && script[s-1] == '$' {
			continue // $NAME
		}
		if s >= 2 && script[s-2:s] == "${" && e < len(script) && script[e] == '}' {
			continue // ${NAME}
		}
		if names == nil {
			names = map[string]bool{}
		}
		names[script[s:e]] = true
	}
	// safeScript is the allowlist (safescript.go): any command word outside it,
	// an indirect expansion, a nameref or a word it cannot read is danger.
	// deq removes quotes and backslashes, so GO''VER-style splits of a danger
	// word are read as the word.
	safe, verdict := scanVerdict(script)
	unsafe := !safe || verdict.writes
	// A name bash expands as code (PS4 under set -x: parameter, command and
	// arithmetic expansion, bash manual "Bash Variables") or reads before a
	// command runs is not a plain variable: writing it in the script can assign
	// any name through a composed expansion, so a non-read mention is danger.
	for n := range names {
		if startupVar(n) || promptVar(n) {
			unsafe = true
		}
	}
	return names, dangerRE.MatchString(script) || dangerRE.MatchString(deq(script)) || strings.Contains(script, "${{") || unsafe
}

// promptVar is a variable bash expands like PS1 (bash manual, "Controlling the
// Prompt"; PS4 is expanded before each xtrace line).
func promptVar(name string) bool {
	switch name {
	case "PS0", "PS1", "PS2", "PS3", "PS4":
		return true
	}
	return false
}

// scriptSets reports whether a run: script may change name: it mentions it
// other than as a read, or it can write variables the scan cannot see.
func scriptSets(script, name string) bool {
	names, danger := scanScript(script)
	return danger || names[name]
}

// jobScan is what one job's steps can do to a variable, built once per job:
// the index of the first step from which each hazard applies.
type jobScan struct {
	uses    int            // first non-checkout uses: step
	danger  int            // first step that can write any variable
	exec    int            // first step that runs a program outside the pure allowlist
	mention map[string]int // name -> first step whose script mentions it other than as a read
	envs    map[string]int // env: name that is not lower-case -> first step it applies to
}

// noteEnv records the env: names of a scope that applies from step at.
func (js *jobScan) noteEnv(n *yaml.Node, at int) {
	names, bad := envNames(n)
	if bad && at < js.danger {
		js.danger = at
	}
	vals := map[string]*yaml.Node{}
	if !bad {
		if _, env := get(deref(n), "env"); env != nil {
			env = deref(env)
			for i := 0; i+1 < len(env.Content); i += 2 {
				vals[deref(env.Content[i]).Value] = deref(env.Content[i+1])
			}
		}
	}
	for _, name := range names {
		if versionPair(name, vals[name]) {
			continue
		}
		if envHazard(name) {
			if prev, ok := js.envs[name]; !ok || at < prev {
				js.envs[name] = at
			}
		}
	}
}

// plainShell is a shell command line that runs the script as it is: bash or sh
// with only the options the runner itself passes. A -c, a login shell (-l) or
// an --rcfile runs other code first.
func plainShell(s string) bool {
	w := strings.Fields(s)
	if len(w) == 0 || (w[0] != "bash" && w[0] != "sh") {
		return false
	}
	for _, a := range w[1:] {
		switch a {
		case "{0}", "-e", "-eo", "-o", "pipefail", "--noprofile", "--norc", "-u", "-x":
		default:
			return false
		}
	}
	return true
}

// startupVar is an env: name that makes a shell run other code or change how it
// reads its script before the first command.
func startupVar(name string) bool {
	switch name {
	case "BASH_ENV", "ENV", "PROMPT_COMMAND", "SHELLOPTS", "BASHOPTS", "PS4", "IFS", "PATH",
		"LD_PRELOAD", "LD_LIBRARY_PATH", "DYLD_INSERT_LIBRARIES", "DYLD_LIBRARY_PATH":
		return true
	}
	return strings.HasPrefix(name, "BASH_FUNC_")
}

// envNames lists the names a node's env: sets, the way an alias is read (a key
// that is an alias is the scalar it names). It reports bad when the env: is not
// a mapping that can be read or a key is not a plain scalar.
func envNames(n *yaml.Node) (names []string, bad bool) {
	_, env := get(deref(n), "env")
	if env == nil {
		return nil, false
	}
	env = deref(env)
	if env == nil || env.Kind != yaml.MappingNode {
		return nil, true // not nil here: the guard above returned; a nil is only a refusal, never a crash
	}
	for i := 0; i+1 < len(env.Content); i += 2 {
		k := deref(env.Content[i])
		if k == nil || k.Kind != yaml.ScalarNode {
			return nil, true
		}
		names = append(names, k.Value)
	}
	return names, false
}

// envStartup reports whether a node's env: sets a start-up variable, or is not
// a mapping that can be read.
func envStartup(n *yaml.Node) bool {
	names, bad := envNames(n)
	if bad {
		return true
	}
	for _, name := range names {
		if startupVar(name) {
			return true
		}
	}
	return false
}

// envHazard is an env: name that is not lower-case: git, go, a shell or the
// loader reads it and may run a program (GIT_EXTERNAL_DIFF, GOFLAGS=-toolexec,
// GOENV, XDG_CONFIG_HOME...), and that program can append to $GITHUB_ENV. It is
// the rule standalone() applies to a script's own assignments: no deny list.
func envHazard(name string) bool {
	return !lowerNameRE.MatchString(name)
}

var (
	versionNameRE  = regexp.MustCompile(`^[A-Z][A-Z0-9]*(_[A-Z0-9]+)*_VERSION$`)
	versionValueRE = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?(\+[0-9A-Za-z.]+)?$`)
)

// versionPair is an env: entry no program reads as a setting: a name ending in
// _VERSION holding a plain semver literal. It is the shape the fixer pins, so
// it must not make every upper-case version variable a hazard.
func versionPair(name string, v *yaml.Node) bool {
	return v != nil && v.Kind == yaml.ScalarNode && v.ShortTag() == "!!str" &&
		versionNameRE.MatchString(name) && versionValueRE.MatchString(v.Value)
}

// deref follows aliases, so `- *step` is read as the step it names.
func deref(n *yaml.Node) *yaml.Node {
	for i := 0; n != nil && n.Kind == yaml.AliasNode && i < 64; i++ {
		n = n.Alias
	}
	return n
}

func newJobScan(root, job *yaml.Node, steps []*yaml.Node) *jobScan {
	js := &jobScan{uses: never, danger: never, exec: never, mention: map[string]int{}, envs: map[string]int{}}
	type scanned struct {
		names  map[string]bool
		danger bool
		runs   bool
	}
	memo := map[*yaml.Node]scanned{}
	for _, scope := range []*yaml.Node{root, job} {
		_, d := get(scope, "defaults")
		_, r := get(d, "run")
		if _, sh := get(r, "shell"); sh != nil && !plainShell(sh.Value) {
			js.danger = 0
		}
		if envStartup(scope) {
			js.danger = 0
		}
		js.noteEnv(scope, 0)
	}
	for i, st := range steps {
		scanSteps.Add(1)
		st = deref(st)
		if st == nil || st.Kind != yaml.MappingNode {
			if i < js.danger {
				js.danger = i
			}
			continue
		}
		if _, u := get(st, "uses"); u != nil && !strings.HasPrefix(u.Value, "actions/checkout@") && i < js.uses {
			js.uses = i
		}
		if _, sh := get(st, "shell"); sh != nil && !plainShell(sh.Value) && i < js.danger {
			js.danger = i
		}
		if envStartup(st) && i < js.danger {
			js.danger = i
		}
		js.noteEnv(st, i)
		_, run := get(st, "run")
		if run == nil {
			continue
		}
		if run.Kind != yaml.ScalarNode {
			if i < js.danger {
				js.danger = i // an alias or a non-scalar hides the script
			}
			continue
		}
		// An aliased step is the same node: scan it once, so N aliases of one
		// long script cost one scan, not N.
		r, ok := memo[run]
		if !ok {
			r.names, r.danger = scanScript(run.Value)
			r.runs = runsProgram(run.Value)
			memo[run] = r
		}
		names, danger := r.names, r.danger
		if danger && i < js.danger {
			js.danger = i
		}
		if r.runs && i < js.exec {
			js.exec = i // a program can append to $GITHUB_ENV without the word appearing
		}
		for n := range names {
			if _, seen := js.mention[n]; !seen {
				js.mention[n] = i
			}
		}
	}
	return js
}

// changes reports whether name may differ from its env: value at step si.
func (js *jobScan) changes(name string, si int) bool {
	if js.uses <= si || js.danger <= si || js.exec < si {
		return true
	}
	// Any env: name that is not lower-case may make a command the allowlist calls
	// pure run a program; the name being pinned is the one exception.
	for n, at := range js.envs {
		if at <= si && (n != name || startupVar(n)) {
			return true
		}
	}
	i, ok := js.mention[name]
	return ok && i <= si
}

// reservedVar is a name the workflow's env: cannot set: the runner owns
// GITHUB_*, RUNNER_* and CI (GitHub "Variables reference": default variables
// cannot be overwritten), and bash sets or computes the others itself.
func reservedVar(name string) bool {
	for _, p := range []string{"GITHUB_", "RUNNER_", "BASH_", "COMP_"} {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	switch name {
	case "CI", "_", "BASH", "SECONDS", "RANDOM", "SRANDOM", "LINENO", "BASHPID", "PPID", "UID", "EUID", "GROUPS",
		"FUNCNAME", "PIPESTATUS", "DIRSTACK", "HISTCMD", "EPOCHSECONDS", "EPOCHREALTIME", "SHLVL", "PWD", "OLDPWD",
		"IFS", "OPTIND", "OPTARG", "REPLY", "SHELLOPTS", "HOSTNAME", "HOSTTYPE", "OSTYPE", "MACHTYPE", "COLUMNS", "LINES":
		return true
	}
	return false
}

// resolveVar looks name up in step, job and workflow env, innermost first. It
// returns the literal value, or why the variable cannot be pinned. js and si
// say what the job can do to the name before step si; a nil js is unchecked.
func resolveVar(name string, root, job, step *yaml.Node, js *jobScan, si int) (string, string) {
	if reservedVar(name) || (js != nil && js.changes(name, si)) {
		return "", varLeftAlone
	}
	for _, scope := range []*yaml.Node{step, job, root} {
		_, env := get(scope, "env")
		if env == nil {
			continue
		}
		if env.Kind != yaml.MappingNode {
			return "", varLeftAlone // an expression or alias: not readable
		}
		if _, v := get(env, name); v != nil {
			// !!str only: YAML types 1.20, 0x10, 1e3, null and true as
			// something else, and the runner exports another string.
			if v.Kind != yaml.ScalarNode || v.ShortTag() != "!!str" || !literalVerRE.MatchString(v.Value) {
				return "", varLeftAlone
			}
			return v.Value, ""
		}
	}
	return "", varLeftAlone
}

// goGetArg builds the pkg@version argument of `go get -tool`. It is the one
// place that does, so a version that is still a variable, an expression or
// anything the shell would expand never reaches go get.
func goGetArg(pkg, ver string) (string, error) {
	if ver == "" || strings.ContainsAny(ver, "$`{}\"'\\ \t\r\n;&|<>()*?!") {
		return "", fmt.Errorf("refusing go get %s@%s: the version is not a literal", pkg, ver)
	}
	return pkg + "@" + ver, nil
}
