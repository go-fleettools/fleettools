// Copyright (c) the go-fleettools authors.
// SPDX-License-Identifier: BSD-3-Clause

package reviewledger

import (
	"errors"
	"fmt"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// A Bash command is judged from its SYNTAX TREE, never from whitespace. The
// parser is mvdan.cc/sh/v3/syntax (BSD-3-Clause), whose word model follows
// POSIX Shell Command Language §2.3 (token recognition) and §2.2 (quoting): a
// quoted piece, an escaped character and an adjacent quoted piece all belong
// to ONE word, which is what strings.Fields got wrong.
//
// What cannot be resolved without running the shell is REFUSED, not guessed:
// a parameter expansion, a command or process substitution, an arithmetic
// expansion, an ANSI-C `$'…'` or locale `$"…"` string, a glob or brace
// expansion, and a program name made of any of them.

// maxShellDepth bounds `sh -c '…'` and `eval` nesting.
const maxShellDepth = 4

// word is one shell word: its text when every part of it is literal, and
// static=false when the shell would compute it.
type word struct {
	text   string
	static bool
	why    string // what made it dynamic
}

// call is one simple command found anywhere in the tree.
type call struct{ words []word }

// wrappers run the next command as their own argument: the gated tool behind
// them is still invoked. The first argument whose basename is a gated tool is
// where the wrapped command starts (`env X=1 ghmerge …`, `brief -n 5 -- …`).
var wrappers = []string{"env", "command", "exec", "nohup", "time", "nice", "sudo", "brief", "xargs", "timeout", "builtin", "setsid", "stdbuf", "ionice", "caffeinate"}

// shells take their program as the argument of -c.
var shells = []string{"sh", "bash", "zsh", "dash", "ksh", "ash"}

// gatedTools are the programs reviewledger judges.
var gatedTools = []string{"ghmerge", "ghrelease", "ghissue"}

// calls parses command and returns every simple command in it, including the
// ones inside `&&`, `||`, `;`, pipelines, subshells, groups, loops, functions
// and command substitutions. A command that does not parse is an error only
// when it mentions a gated word (see mentionsGate): the shell would refuse it
// too, but a hook must not call "unreadable" a command it was asked to judge.
func calls(command string, depth int) ([]call, error) {
	if depth > maxShellDepth {
		return nil, fmt.Errorf("shell nesting deeper than %d (sh -c / eval): cannot be resolved statically", maxShellDepth)
	}
	f, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(command), "")
	if err != nil {
		if mentionsGate(command) {
			return nil, fmt.Errorf("the command does not parse as shell (%v), so no word of it can be judged", err)
		}
		return nil, nil
	}
	var out []call
	var nested []string
	syntax.Walk(f, func(n syntax.Node) bool {
		ce, ok := n.(*syntax.CallExpr)
		if !ok || len(ce.Args) == 0 {
			return true
		}
		c := call{}
		for _, w := range ce.Args {
			c.words = append(c.words, resolve(w))
		}
		out = append(out, c)
		return true
	})
	// `sh -c STRING` and `eval STRING…` run text: judge it as a command too.
	for _, c := range out {
		if len(c.words) == 0 || !c.words[0].static {
			continue
		}
		prog := base(c.words[0].text)
		switch {
		case contains(shells, prog):
			for i := 1; i+1 < len(c.words); i++ {
				if t := c.words[i].text; c.words[i].static && strings.HasPrefix(t, "-") && !strings.HasPrefix(t, "--") && strings.Contains(t, "c") {
					if !c.words[i+1].static {
						if mentionsGate(command) {
							return nil, fmt.Errorf("the text given to %s -c is %s: it cannot be resolved statically", prog, c.words[i+1].why)
						}
						break
					}
					nested = append(nested, c.words[i+1].text)
					break
				}
			}
		case prog == "eval":
			var parts []string
			for _, w := range c.words[1:] {
				if !w.static {
					if mentionsGate(command) {
						return nil, fmt.Errorf("eval of %s: it cannot be resolved statically", w.why)
					}
					parts = nil
					break
				}
				parts = append(parts, w.text)
			}
			if len(parts) > 0 {
				nested = append(nested, strings.Join(parts, " "))
			}
		}
	}
	for _, s := range nested {
		more, err := calls(s, depth+1)
		if err != nil {
			return nil, err
		}
		out = append(out, more...)
	}
	return out, nil
}

// mentionsGate is the cheap text test that decides whether a command that
// cannot be resolved matters: it names a gated tool or a --review flag.
func mentionsGate(command string) bool {
	return strings.Contains(command, "--review") || strings.Contains(command, "--body-file") ||
		strings.Contains(command, "ghmerge") || strings.Contains(command, "ghrelease") || strings.Contains(command, "ghissue")
}

// invocation is a call of a gated tool.
type invocation struct {
	tool string
	args []word // the words after the tool name
}

// invocations lists the gated-tool calls of command. A call whose program name
// is not static while the command mentions a gated flag is an error: it may be
// the gated tool.
func invocations(command string) ([]invocation, error) {
	cs, err := calls(command, 0)
	if err != nil {
		return nil, err
	}
	var out []invocation
	for _, c := range cs {
		p := c.words[0]
		if !p.static {
			if mentionsGate(command) {
				return nil, fmt.Errorf("the program name is %s: it cannot be resolved statically, so it cannot be told from %s", p.why, strings.Join(gatedTools, "/"))
			}
			continue
		}
		start := -1
		if contains(gatedTools, base(p.text)) {
			start = 0
		} else if contains(wrappers, base(p.text)) {
			for i := 1; i < len(c.words); i++ {
				if c.words[i].static && contains(gatedTools, base(c.words[i].text)) {
					start = i
					break
				}
			}
		}
		if start < 0 {
			continue
		}
		out = append(out, invocation{tool: base(c.words[start].text), args: c.words[start+1:]})
	}
	return out, nil
}

// resolve turns a Word into its literal text, or marks it dynamic.
func resolve(w *syntax.Word) word {
	var b strings.Builder
	for _, p := range w.Parts {
		s, why := part(p, false)
		if why != "" {
			return word{why: why}
		}
		b.WriteString(s)
	}
	return word{text: b.String(), static: true}
}

func part(p syntax.WordPart, inDouble bool) (text, why string) {
	switch p := p.(type) {
	case *syntax.Lit:
		return unescape(p.Value, inDouble), litWhy(p.Value, inDouble)
	case *syntax.SglQuoted:
		if p.Dollar {
			return "", "an ANSI-C $'…' string"
		}
		return p.Value, ""
	case *syntax.DblQuoted:
		if p.Dollar {
			return "", "a locale $\"…\" string"
		}
		var b strings.Builder
		for _, q := range p.Parts {
			s, why := part(q, true)
			if why != "" {
				return "", why
			}
			b.WriteString(s)
		}
		return b.String(), ""
	case *syntax.ParamExp:
		return "", "a parameter expansion"
	case *syntax.CmdSubst:
		return "", "a command substitution"
	case *syntax.ProcSubst:
		return "", "a process substitution"
	case *syntax.ArithmExp:
		return "", "an arithmetic expansion"
	case *syntax.ExtGlob:
		return "", "a glob"
	case *syntax.BraceExp:
		return "", "a brace expansion"
	}
	return "", fmt.Sprintf("a %T", p)
}

// litWhy reports why an unquoted literal is not its own text: it holds a glob
// character or a brace expansion (§2.6.4 pathname expansion). A leading tilde
// only lengthens a path, which no judgement here depends on. Inside double
// quotes none of them is special.
func litWhy(v string, inDouble bool) string {
	if inDouble {
		return ""
	}
	esc := false
	for i := 0; i < len(v); i++ {
		c := v[i]
		if esc {
			esc = false
			continue
		}
		switch c {
		case '\\':
			esc = true
		case '*', '?', '[':
			return "a glob"
		case '{':
			return "a brace expansion"
		}
	}
	return ""
}

// unescape removes the quoting backslashes of a literal: unquoted, a backslash
// quotes the next character and `\<newline>` vanishes; in double quotes only
// `$`, backquote, `"`, `\` and newline are escapable.
func unescape(v string, inDouble bool) string {
	if !strings.Contains(v, `\`) {
		return v
	}
	var b strings.Builder
	for i := 0; i < len(v); i++ {
		if v[i] != '\\' || i+1 == len(v) {
			b.WriteByte(v[i])
			continue
		}
		n := v[i+1]
		switch {
		case n == '\n':
			i++
		case !inDouble || strings.IndexByte("$`\"\\", n) >= 0:
			b.WriteByte(n)
			i++
		default:
			b.WriteByte('\\')
		}
	}
	return b.String()
}

// errNotStatic names the word that could not be resolved.
func errNotStatic(tool, what string, w word) error {
	return errors.New(what + " of " + tool + " is " + w.why + ": it cannot be resolved statically, so the pull request cannot be told")
}
