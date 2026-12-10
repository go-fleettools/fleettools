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

// scriptSets reports whether a run: script assigns, exports, reads into or
// loops over name, or writes it to GITHUB_ENV: then the env: map is not what
// the shell sees, and the variable is not a literal.
func scriptSets(script, name string) bool {
	q := regexp.QuoteMeta(name)
	assign := regexp.MustCompile(`(^|[\s;&|({"'])(export\s+|declare\s+(-\w+\s+)?|local\s+|readonly\s+|typeset\s+)?` + q + `\+?=`)
	read := regexp.MustCompile(`(^|[\s;&|({])(read\s+(-\w+\s+)*([A-Za-z_][A-Za-z0-9_]*\s+)*|for\s+)` + q + `(\s|$)`)
	return assign.MatchString(script) || read.MatchString(script)
}

// resolveVar looks name up in step, job and workflow env, innermost first. It
// returns the literal value, or why the variable cannot be pinned.
func resolveVar(name string, root, job, step *yaml.Node, scripts []string) (string, string) {
	for _, s := range scripts {
		if scriptSets(s, name) {
			return "", varLeftAlone
		}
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
			if v.Kind != yaml.ScalarNode || !literalVerRE.MatchString(v.Value) {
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
