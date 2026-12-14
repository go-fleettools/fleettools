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
// The default is REFUSAL. A command that names a gated tool anywhere (case
// folded, quotes and backslashes removed) is judged only when every word that
// names it is a PLAIN DIRECT INVOCATION: the program word of a call, alone or
// behind one of `wrappers`, or the text of `sh -c` / `eval` as the first word
// of a call, which is itself judged the same way. Any other word that names a
// gated tool (a find -exec argument, a trap or alias string, a heredoc or
// here-string body, a pipe into a shell, `sh -c` behind a wrapper, a function
// argument, zsh `=cmd`, `noglob`…) is refused: the walk does not model what
// such a program does with it, and an unknown program is NOT "not the tool".
//
// What cannot be resolved without running the shell is refused too, WHEN the
// command mentions a gated tool or flag (a command that does not is not the
// gated call): a program name, at top level or behind a wrapper, made of a
// parameter expansion, a command or process substitution, an arithmetic
// expansion, an ANSI-C `$'…'` or locale `$"…"` string, a glob or a brace
// expansion. Dynamic EXECUTION is refused outright (dynexec.go). What stays
// outside is a payload built inside an unmodelled interpreter: this is a seal
// against the honest shortest path, not a boundary against construction.

const (
	// maxShellDepth bounds `sh -c '…'` and `eval` nesting.
	maxShellDepth = 4
	// maxJudgedBytes bounds the size of one command that is parsed: a larger one
	// that names a gated tool or flag is refused, a larger one that does not is
	// not judged (it cannot be the gated call). MaxHook (4 MiB) is only the read
	// bound; parsing 4 MiB of nested `sh -c` allocated 2484 MiB.
	maxJudgedBytes = 128 << 10
	// maxParsedBytes bounds the text parsed over a whole command, nested texts
	// included.
	maxParsedBytes = 512 << 10
)

// word is one shell word: its text when every part of it is literal, and
// static=false when the shell would compute it.
type word struct {
	text   string
	static bool
	why    string // what made it dynamic
}

// benignPathDirs are the directories a PATH assignment may name without
// letting a planted program stand in for git or go.
var benignPathDirs = []string{"$PATH", "$HOME/.local/bin", "$HOME/go/bin", "~/.local/bin", "/usr/local/bin", "/opt/homebrew/bin", "/usr/bin", "/bin", "/usr/sbin", "/sbin"}

// benignAssign: `PAGER=cat` (the one pager value that runs nothing but cat)
// and a PATH made only of $PATH and the standard directories change nothing a
// data call can run; every other variable stays under assignmentErr.
func benignAssign(a *syntax.Assign) bool {
	if a.Append || a.Array != nil || a.Index != nil {
		return false
	}
	// no name and no value are the empty ones, which are neither cat nor a path
	name, val := "", &syntax.Word{}
	if a.Name != nil {
		name = a.Name.Value
	}
	if a.Value != nil {
		val = a.Value
	}
	switch name {
	case "PAGER":
		w := resolve(val)
		return w.static && w.text == "cat"
	case "PATH":
		var sb strings.Builder
		if !pathText(&sb, val.Parts) {
			return false
		}
		for _, d := range strings.Split(sb.String(), ":") {
			if !contains(benignPathDirs, d) {
				return false
			}
		}
		return true
	}
	return false
}

// pathText writes the parts of a PATH value into sb, `$HOME` and `$PATH` as
// such, and reports false for anything else; a double-quoted run (the usual
// `"$HOME/.local/bin:$PATH"`) is read part by part.
func pathText(sb *strings.Builder, parts []syntax.WordPart) bool {
	for _, p := range parts {
		switch p := p.(type) {
		case *syntax.Lit:
			sb.WriteString(p.Value)
		case *syntax.DblQuoted:
			if p.Dollar || !pathText(sb, p.Parts) {
				return false
			}
		case *syntax.ParamExp:
			if p.Param == nil || (p.Param.Value != "HOME" && p.Param.Value != "PATH") || p.Exp != nil || p.Length || p.Excl || p.Slice != nil || p.Repl != nil || p.Index != nil {
				return false
			}
			sb.WriteString("$" + p.Param.Value)
		default:
			return false
		}
	}
	return true
}

// call is one simple command found anywhere in the tree.
type call struct {
	words   []word
	assigns []string // names assigned in front of the call (`NAME=v cmd`)
}

// wrappers run the next command as their own argument: the gated tool behind
// them is still invoked. The first argument whose basename is a gated tool is
// where the wrapped command starts (`env X=1 ghmerge …`, `brief -n 5 -- …`).
// A wrapper in front of a shell or `eval` is NOT followed: it is refused.
var wrappers = []string{"env", "command", "exec", "nohup", "time", "nice", "sudo", "brief", "xargs", "parallel", "timeout", "builtin", "setsid", "stdbuf", "ionice", "caffeinate"}

// shells take their program as the argument of -c.
var shells = []string{"sh", "bash", "zsh", "dash", "ksh", "ash"}

// gatedTools are the programs reviewledger judges (compared case-folded: the
// file system of the machine is case-insensitive).
var gatedTools = []string{"ghmerge", "ghrelease", "ghissue"}

// quoteStripper removes what splicing uses to split a name: `gh”merge`, and a
// backslash-newline continuation (which comes first so it wins over the lone
// backslash).
var quoteStripper = strings.NewReplacer("\\\n", "", "'", "", `"`, "", `\`, "")

// budget is the text left to parse for one command.
type budget struct{ left int }

// parseShell parses as Bash, then as zsh (the Bash tool of this machine runs
// zsh): the first that accepts the text.
func parseShell(command string) (*syntax.File, error) {
	f, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(command), "")
	if err == nil {
		return f, nil
	}
	if f, zerr := syntax.NewParser(syntax.Variant(syntax.LangZsh)).Parse(strings.NewReader(command), ""); zerr == nil {
		return f, nil
	}
	return nil, err
}

// calls parses command and returns every simple command in it, including the
// ones inside `&&`, `||`, `;`, pipelines, subshells, groups, loops, functions
// and command substitutions. A command that does not parse, or is too large or
// too deeply nested, is an error only when it mentions a gated word (see
// mentionsGate): the shell would refuse it too, but a hook must not call
// "unreadable" a command it was asked to judge.
func calls(command string, depth int, b *budget) ([]call, error) {
	if depth > maxShellDepth {
		if mentionsGate(command) {
			return nil, fmt.Errorf("shell nesting deeper than %d (sh -c / eval): cannot be resolved statically", maxShellDepth)
		}
		return nil, nil
	}
	if len(command) > b.left {
		if mentionsGate(command) {
			return nil, fmt.Errorf("the command (with its nested sh -c / eval texts) is larger than the %d bytes that are judged: it cannot be resolved", maxParsedBytes)
		}
		return nil, nil
	}
	b.left -= len(command)
	f, err := parseShell(command)
	if err != nil {
		if mentionsGate(command) {
			return nil, fmt.Errorf("the command does not parse as shell (%v), so no word of it can be judged", err)
		}
		return nil, nil
	}
	var out []call
	var ces []*syntax.CallExpr
	var words []*syntax.Word
	owner := map[*syntax.Word]*syntax.CallExpr{} // here-doc and here-string bodies: the call they feed
	written := map[string]bool{}                 // file names this command creates
	mg := mentionsGate(command)                  // the command names a gated tool or flag: the text may build the call
	syntax.Walk(f, func(n syntax.Node) bool {
		switch n := n.(type) {
		case *syntax.CallExpr:
			ces = append(ces, n)
		case *syntax.DeclClause:
			// `export NAME=v`, `declare`, `readonly`… set a variable for every
			// later call, like `NAME=v` alone
			d := call{}
			for _, a := range n.Args {
				if a.Name != nil && !benignAssign(a) {
					d.assigns = append(d.assigns, a.Name.Value)
				}
			}
			out = append(out, d)
		case *syntax.Stmt:
			ce, _ := n.Cmd.(*syntax.CallExpr)
			for _, r := range n.Redirs {
				if r.Hdoc != nil {
					owner[r.Hdoc] = ce
				}
				if r.Op == syntax.WordHdoc && r.Word != nil {
					owner[r.Word] = ce
				}
				switch r.Op {
				case syntax.RdrOut, syntax.AppOut, syntax.RdrClob, syntax.AppClob, syntax.RdrAll, syntax.AppAll, syntax.RdrInOut:
					if w := resolve(r.Word); w.static && !strings.HasPrefix(w.text, "/dev/") {
						written[lowerBase(w.text)] = true
					}
				}
			}
		case *syntax.Word:
			words = append(words, n)
		}
		return true
	})
	var nested []string
	ok := map[*syntax.Word]bool{}   // a word the walk judges: not a stray mention
	emit := map[*syntax.Word]bool{} // a data word of a program that writes its arguments out (echo, printf, cat)
	data := map[*syntax.Word]bool{} // a word that is an argument of a program that never runs it
	var cs []call
	for _, ce := range ces {
		c := call{}
		for _, a := range ce.Assigns {
			if !benignAssign(a) {
				c.assigns = append(c.assigns, a.Name.Value)
			}
		}
		for _, w := range ce.Args {
			c.words = append(c.words, resolve(w))
		}
		if len(ce.Args) == 0 {
			// `NAME=v` alone sets a variable for every later call of the shell: it
			// is kept (no words) so that dataEvidence sees it, and judged nowhere else
			out = append(out, c)
			continue
		}
		out = append(out, c)
		cs = append(cs, c)
		if dataCall(c.words) {
			for _, w := range ce.Args[1:] {
				data[w] = true
				if emitsText(c.words) {
					emit[w] = true
				}
			}
		} else if from, to := runnerData(c.words); from >= 0 {
			// `xargs grep -n ghmerge`, `find -exec grep ghmerge {} +`: the words
			// after the data program's name are its arguments
			for k := from + 1; k < to; k++ {
				data[ce.Args[k]] = true
				if emitsText(c.words[from:to]) {
					emit[ce.Args[k]] = true
				}
			}
		}
		// The program-position refusals apply to a command that mentions a gated
		// tool or flag, not only to one that carries LITERAL evidence: the
		// evidence may come from a variable at run time while the name is spelled
		// by a glob. A command that mentions nothing is not the gated call.
		if mg {
			if err := wrapperProgramErr(command, ce, c.words); err != nil {
				return nil, err
			}
			if err := unlistedProgramErr(ce, c.words); err != nil {
				return nil, err
			}
		}
		if start, _ := entry(c.words); start >= 0 {
			for _, w := range ce.Args {
				ok[w] = true
			}
			continue
		}
		if !c.words[0].static {
			continue
		}
		// What dynamicCall refuses outright (a shell fed by xargs, `source` of a
		// device or a computed path) is refused whether or not a gated name
		// appears: it is the way a payload decoded at run time is run.
		if err := dynamicCall(command, c, written); err != nil {
			return nil, err
		}
		if mg {
			flagValues(c.words, written)
		}
		// A shell or eval behind a wrapper runs text too: one path with the
		// unwrapped case below.
		texts, err := runTexts(command, c)
		if err != nil {
			return nil, err
		}
		for _, t := range texts {
			parts := make([]string, 0, t.to-t.from)
			for k := t.from; k < t.to; k++ {
				ok[ce.Args[k]] = true
				parts = append(parts, c.words[k].text)
			}
			nested = append(nested, strings.Join(parts, " "))
		}
		// `sh -c STRING` and `eval STRING…` as the first word run text: judge it
		// as a command too.
		prog := lowerBase(c.words[0].text)
		switch {
		case contains(shells, prog):
			j, err := shellTextIndex(prog, c.words, 0)
			if err != nil {
				return nil, err
			}
			if j < 0 {
				continue
			}
			ok[ce.Args[j]] = true
			nested = append(nested, c.words[j].text)
		case prog == "eval":
			var parts []string
			for i, w := range c.words[1:] {
				if !w.static {
					return nil, fmt.Errorf("eval of %s: it cannot be resolved statically", w.why)
				}
				ok[ce.Args[i+1]] = true
				parts = append(parts, w.text)
			}
			if len(parts) > 0 {
				nested = append(nested, strings.Join(parts, " "))
			}
		}
	}
	for _, c := range cs {
		if !mg {
			break
		}
		if err := runsWritten(c, written); err != nil {
			return nil, err
		}
	}
	for w, ce := range owner {
		if ce == nil {
			continue
		}
		if ws := resolveAll(ce); dataCall(ws) {
			data[w] = true
			if emitsText(ws) {
				emit[w] = true
			}
		}
	}
	// Every other word that names a gated tool is a mention nothing here models.
	for _, w := range words {
		if ok[w] {
			continue
		}
		lo, hi := w.Pos().Offset(), w.End().Offset()
		src := outsideSubst(w, command, lo, hi)
		if !mentionsTool(src) || harmlessMention(src, data[w], emit[w]) {
			continue
		}
		return nil, fmt.Errorf("the word %q names a gated tool outside a plain invocation (find -exec, trap, alias, heredoc, here-string, pipe into a shell, a shell behind a wrapper, function argument, zsh =cmd/noglob…): it is not modelled, so it is refused", clip(src))
	}
	for _, s := range nested {
		more, err := calls(s, depth+1, b)
		if err != nil {
			return nil, err
		}
		out = append(out, more...)
	}
	return out, nil
}

// outsideSubst is the source of w without its command and process
// substitutions: the words inside them are walked, and judged, on their own.
func outsideSubst(w *syntax.Word, command string, lo, hi uint) string {
	var spans [][2]uint
	syntax.Walk(w, func(n syntax.Node) bool {
		switch n.(type) {
		case *syntax.CmdSubst, *syntax.ProcSubst:
			spans = append(spans, [2]uint{n.Pos().Offset(), n.End().Offset()})
			return false
		}
		return true
	})
	var b strings.Builder
	at := lo
	for _, s := range spans {
		if s[0] >= at && s[1] <= hi {
			b.WriteString(command[at:s[0]])
			at = s[1]
		}
	}
	b.WriteString(command[at:hi])
	return b.String()
}

func clip(s string) string {
	if len(s) > 60 {
		return s[:60] + "…"
	}
	return s
}

// harmlessMention reports whether a word that names a gated tool only names a
// FILE: a single token (no blank, no shell metacharacter) whose last path
// element is not exactly a gated tool (`ghmerge@latest`, `ghissue-body.md`), or
// is exactly one but is the argument of a program that only reads it.
func harmlessMention(src string, data, emits bool) bool {
	if data && !emits {
		return true // a program that neither runs nor writes out its arguments
	}
	t := quoteStripper.Replace(src)
	if strings.ContainsAny(t, " \t\r\n$`;&|<>(){}") {
		return false // a multi-word text written out may be fed to an executor nothing here models
	}
	if data {
		return true
	}
	name := strings.ToLower(base(t))
	if i := strings.LastIndexByte(name, '='); i >= 0 {
		name = name[i+1:]
	}
	if !contains(gatedTools, name) {
		return true
	}
	return false
}

// emitsText reports whether the call writes its arguments (or its here-document
// or here-string) to standard output, where a pipe, a process substitution or a
// file can hand them to an executor nothing here models. A multi-word mention
// in such a call is never harmless.
func emitsText(ws []word) bool {
	if len(ws) == 0 {
		return true
	}
	if lowerBase(ws[0].text) == "brief" {
		for i, w := range ws {
			if w.static && w.text == "--" {
				return emitsText(ws[i+1:])
			}
		}
		return true
	}
	return contains([]string{"echo", "printf", "cat"}, lowerBase(ws[0].text))
}

// resolveAll resolves every word of a call.
func resolveAll(ce *syntax.CallExpr) []word {
	ws := make([]word, 0, len(ce.Args))
	for _, w := range ce.Args {
		ws = append(ws, resolve(w))
	}
	return ws
}

// normalise removes what splicing hides a name with, and folds case.
func normalise(s string) string { return strings.ToLower(quoteStripper.Replace(s)) }

// mentionsTool is the cheap text test for a gated tool name.
func mentionsTool(s string) bool {
	s = normalise(s)
	for _, t := range gatedTools {
		if strings.Contains(s, t) {
			return true
		}
	}
	return false
}

// mentionsGate is the cheap text test that decides whether a command that
// cannot be resolved matters: it names a gated tool or a --review flag, after
// quote removal (`gh”merge`, `--rev""iew`).
func mentionsGate(command string) bool {
	s := normalise(command)
	return strings.Contains(s, "--review") || strings.Contains(s, "--body-file") || mentionsTool(s)
}

// lowerBase is the case-folded last path element of a program word.
func lowerBase(text string) string { return strings.ToLower(base(text)) }

// entry returns the index of the word where a gated tool starts: 0 for a tool
// at the head of the call, or the first tool behind a listed wrapper. It is -1
// for anything else, a shell or `eval` behind a wrapper included. viaXargs
// reports that the tool's arguments may come from standard input.
func entry(ws []word) (start int, viaXargs bool) {
	// a dynamic word has no text, so it is neither a gated tool nor a wrapper
	if dataCall(ws) {
		return -1, false
	}
	name := lowerBase(ws[0].text)
	if contains(gatedTools, name) {
		return 0, false
	}
	if !contains(wrappers, name) {
		return -1, false
	}
	xargs := name == "xargs"
	// the program xargs runs is a data call (`xargs grep -n ghmerge`): the
	// gated name is a pattern, not a program
	if xargs && xargsRunsData(ws) {
		return -1, false
	}
	for i := 1; i < len(ws); i++ {
		if !ws[i].static {
			continue
		}
		switch n := lowerBase(ws[i].text); {
		case contains(gatedTools, n):
			return i, xargs
		case contains(shells, n), n == "eval":
			return -1, false
		case n == "xargs":
			xargs = true
			if xargsRunsData(ws[i:]) {
				return -1, false
			}
		}
	}
	return -1, false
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
	_, out, err := parseCommand(command)
	return out, err
}

// parseCommand is the ONE parse of a command: its calls and the gated
// invocations among them. The calls go on to evidenceErr, which must not parse
// the command again.
func parseCommand(command string) ([]call, []invocation, error) {
	if len(command) > maxJudgedBytes {
		if mentionsGate(command) {
			return nil, nil, fmt.Errorf("the command is %d bytes, more than the %d that are judged: it names a gated tool or flag, so it is refused", len(command), maxJudgedBytes)
		}
		return nil, nil, nil
	}
	cs, err := calls(command, 0, &budget{maxParsedBytes})
	if err != nil {
		return nil, nil, err
	}
	var out []invocation
	for _, c := range cs {
		if len(c.words) == 0 {
			continue // an assignment alone: judged by dataEvidence
		}
		p := c.words[0]
		if !p.static {
			if mentionsGate(command) {
				return nil, nil, fmt.Errorf("the program name is %s: it cannot be resolved statically, so it cannot be told from %s", p.why, strings.Join(gatedTools, "/"))
			}
			continue
		}
		start, viaXargs := entry(c.words)
		if start < 0 {
			continue
		}
		if viaXargs {
			return nil, nil, fmt.Errorf("%s runs under xargs: its arguments may come from standard input, so they cannot be judged", lowerBase(c.words[start].text))
		}
		out = append(out, invocation{tool: lowerBase(c.words[start].text), args: c.words[start+1:]})
	}
	return cs, out, nil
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
	// `{}` is no brace expansion (a comma or `..` inside braces makes one): it
	// is xargs' and find's replacement string. `{},a}` keeps its refusal.
	if strings.Contains(v, "{}") {
		v = strings.ReplaceAll(v, "{}", "")
		if strings.Contains(v, ",") {
			return "a brace expansion"
		}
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
