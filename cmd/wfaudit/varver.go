package main

import (
	"fmt"
	"regexp"
	"strings"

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
	dangerRE = regexp.MustCompile(`\b(eval|source)\b|\bexport\s+\$|(^|[\s;&|({])\.\s|\bGITHUB_ENV\b|\bBASH_ENV\b`)
)

const never = int(^uint(0) >> 1)

// scanScript returns the names a script mentions other than as a plain read,
// and whether it can write variables behind the scan's back.
func scanScript(script string) (map[string]bool, bool) {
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
	return names, dangerRE.MatchString(script) || strings.Contains(script, "${{") || dynamicTarget(script)
}

// A command that assigns variables (export, declare, typeset, readonly, local,
// read, printf -v) is read only when every target is a plain literal name. A
// name built from a variable, a quote or a substitution can be any variable,
// so the script blocks every name.
var (
	assignCmdRE = regexp.MustCompile(`\b(export|declare|typeset|readonly|local|read|printf\s+-v)\b`)
	flagsRE     = regexp.MustCompile(`^(\s*-[A-Za-z]+)*`)
	targetRE    = regexp.MustCompile(`^\s*[A-Za-z_][A-Za-z0-9_]*(=("[^"]*"|'[^']*'|[^\s;&|"'])*)?`)
	stopRE      = regexp.MustCompile(`^\s*($|[;&|)\n])`)
)

func dynamicTarget(script string) bool {
	for _, m := range assignCmdRE.FindAllStringIndex(script, -1) {
		rest := script[m[1]:]
		rest = rest[len(flagsRE.FindString(rest)):]
		// every pass consumes at least one byte, so len(rest)+1 passes are the bound
		for n := len(rest) + 1; n > 0; n-- {
			if stopRE.MatchString(rest) {
				break
			}
			t := targetRE.FindString(rest)
			if t == "" {
				return true
			}
			rest = rest[len(t):]
			// the name must end at the literal: `GO''VER=` or `A$b` is not one
			if rest != "" && rest[0] != ' ' && rest[0] != '\t' && rest[0] != '\n' && rest[0] != ';' && rest[0] != '&' && rest[0] != '|' && rest[0] != ')' {
				return true
			}
			if script[m[0]] == 'p' {
				break // printf -v NAME: the rest is the format and its arguments
			}
		}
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
	mention map[string]int // name -> first step whose script mentions it other than as a read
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

// envStartup reports whether a node's env: sets a start-up variable, or is not
// a mapping that can be read.
func envStartup(n *yaml.Node) bool {
	_, env := get(deref(n), "env")
	if env == nil {
		return false
	}
	env = deref(env)
	if env == nil || env.Kind != yaml.MappingNode {
		return true // not nil here: the guard above returned; a nil is only a refusal, never a crash
	}
	for i := 0; i+1 < len(env.Content); i += 2 {
		if startupVar(env.Content[i].Value) {
			return true
		}
	}
	return false
}

// deref follows aliases, so `- *step` is read as the step it names.
func deref(n *yaml.Node) *yaml.Node {
	for i := 0; n != nil && n.Kind == yaml.AliasNode && i < 64; i++ {
		n = n.Alias
	}
	return n
}

func newJobScan(root, job *yaml.Node, steps []*yaml.Node) *jobScan {
	js := &jobScan{uses: never, danger: never, mention: map[string]int{}}
	for _, scope := range []*yaml.Node{root, job} {
		_, d := get(scope, "defaults")
		_, r := get(d, "run")
		if _, sh := get(r, "shell"); sh != nil && !plainShell(sh.Value) {
			js.danger = 0
		}
		if envStartup(scope) {
			js.danger = 0
		}
	}
	for i, st := range steps {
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
		names, danger := scanScript(run.Value)
		if danger && i < js.danger {
			js.danger = i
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
	if js.uses <= si || js.danger <= si {
		return true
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
