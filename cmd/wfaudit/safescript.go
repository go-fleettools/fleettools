package main

import (
	"regexp"
	"strings"
)

// safeScript is the fail-closed half of the variable scan. A script is safe
// only when it parses with the small lexer below and every command word in it
// (bash(1) SHELL GRAMMAR, simple commands) is one of a short allowlist of
// commands that neither assign a variable behind the scan's back nor run
// dynamic code. Anything else is unsafe: any other command word, a backslash
// or a quote inside a command word (`e\val`, `\.`), an indirect expansion
// `${!x}`, a nameref (`declare -n`), arithmetic (`((`, `$((`, an `-eq` in
// `[[`), a here-document, or a word the lexer cannot read.
var safeCommands = map[string]bool{
	"echo": true, "printf": true, "cd": true, "pwd": true, "true": true, "false": true, ":": true,
	"test": true, "[": true, "[[": true, "exit": true, "return": true, "shift": true, "set": true,
	"mkdir": true, "rm": true, "cp": true, "mv": true, "ls": true, "cat": true, "touch": true,
	"chmod": true, "grep": true, "head": true, "tail": true, "sort": true, "wc": true, "diff": true,
	"date": true, "uname": true, "sleep": true, "basename": true, "dirname": true,
	"go": true, "git": true, "make": true, "curl": true, "wget": true, "tar": true, "unzip": true,
	// assigning builtins: dynamicTarget reads their targets, safeArgs their flags
	"export": true, "declare": true, "typeset": true, "readonly": true, "local": true, "read": true,
}

const (
	tWord = iota
	tOp
	tRedir
)

type tok struct {
	kind int
	raw  string
}

var assignWordRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*\+?=`)

const maxLexDepth = 8

// verdict collects what a script does beyond being safe: dyn is an assigning
// builtin whose target is not a plain name; impure is a command that runs a
// program that could write the runner's env file ($GITHUB_ENV) unseen.
type verdict struct{ dyn, impure bool }

type lexer struct {
	s     string
	i     int
	depth int
	v     *verdict
}

func safeScript(script string) bool {
	ok, _ := scanVerdict(script)
	return ok
}

// dynamicTarget reports an assigning builtin whose target is not a literal name.
func dynamicTarget(script string) bool {
	_, v := scanVerdict(script)
	return v.dyn
}

// runsProgram reports whether a script may run anything beyond the pure
// allowlist (or cannot be read): an unreadable script is assumed to.
func runsProgram(script string) bool {
	ok, v := scanVerdict(script)
	return !ok || v.impure
}

func scanVerdict(script string) (bool, *verdict) {
	v := &verdict{}
	return safeAt(script, 0, v), v
}

func safeAt(script string, depth int, v *verdict) bool {
	if depth > maxLexDepth {
		return false
	}
	l := &lexer{s: script, depth: depth, v: v}
	toks, ok := l.lex(false)
	return ok && analyze(toks, v)
}

func isBlank(c byte) bool { return c == ' ' || c == '\t' }

// lex reads tokens. In a command substitution (sub) it stops after the
// unmatched `)`, and each nested substitution is checked on its own.
func (l *lexer) lex(sub bool) ([]tok, bool) {
	var toks []tok
	parens := 0
	lastEnd := -1 // end offset of the previous word, to bind `2>` to its digit
	s := l.s
	for l.i < len(s) {
		c := s[l.i]
		switch {
		case isBlank(c):
			l.i++
		case c == '\\' && l.i+1 < len(s) && s[l.i+1] == '\n':
			l.i += 2
		case c == '\n':
			toks = append(toks, tok{tOp, ";"})
			l.i++
		case c == '#':
			for l.i < len(s) && s[l.i] != '\n' {
				l.i++
			}
		case c == ';':
			j := l.i + 1
			for j < len(s) && j < l.i+3 && (s[j] == ';' || s[j] == '&') {
				j++
			}
			toks = append(toks, tok{tOp, ";"})
			l.i = j
		case c == '&' && l.i+1 < len(s) && s[l.i+1] == '>':
			j := l.i + 2
			if j < len(s) && s[j] == '>' {
				j++
			}
			toks = append(toks, tok{tRedir, s[l.i:j]})
			l.i = j
		case c == '&' || c == '|':
			j := l.i + 1
			if j < len(s) && (s[j] == c || (c == '|' && s[j] == '&')) {
				j++
			}
			toks = append(toks, tok{tOp, ";"})
			l.i = j
		case c == '(':
			if l.i+1 < len(s) && s[l.i+1] == '(' {
				return nil, false // arithmetic command
			}
			parens++
			toks = append(toks, tok{tOp, ";"})
			l.i++
		case c == ')':
			l.i++
			if sub && parens == 0 {
				return toks, true
			}
			parens--
			toks = append(toks, tok{tOp, ";"})
		case c == '<' || c == '>':
			if l.i+1 < len(s) && s[l.i+1] == '(' {
				l.i += 2
				if !l.subst() {
					return nil, false
				}
				toks = append(toks, tok{tWord, "<()"})
				break
			}
			if strings.HasPrefix(s[l.i:], "<<") && !strings.HasPrefix(s[l.i:], "<<<") {
				return nil, false // here-document: its body is not commands
			}
			j := l.i + 1
			for j < len(s) && j < l.i+3 && strings.IndexByte("<>&|", s[j]) >= 0 {
				j++
			}
			if lastEnd == l.i && len(toks) > 0 && toks[len(toks)-1].kind == tWord && isDigits(toks[len(toks)-1].raw) {
				toks = toks[:len(toks)-1] // the fd number of `2>`
			}
			toks = append(toks, tok{tRedir, s[l.i:j]})
			l.i = j
		default:
			start := l.i
			if ok := l.word(); !ok {
				return nil, false
			}
			toks = append(toks, tok{tWord, s[start:l.i]})
			lastEnd = l.i
		}
	}
	return toks, !sub // a substitution never closed is unreadable
}

func isDigits(w string) bool {
	if w == "" {
		return false
	}
	for i := 0; i < len(w); i++ {
		if w[i] < '0' || w[i] > '9' {
			return false
		}
	}
	return true
}

// at is s[i], or 0 beyond the end (a script never holds a NUL byte that
// matters here: the cases it selects fall to the plain `$` or are refused).
func (l *lexer) at(i int) byte {
	lo := min(max(i, 0), len(l.s))
	hi := min(lo+1, len(l.s))
	return append([]byte(l.s[lo:hi]), 0)[0] // no branch to delete: i is always in range
}

// subst reads a `$(`...`)` body (l.i is just after the `(`) and checks it.
func (l *lexer) subst() bool {
	if l.depth >= maxLexDepth {
		return false
	}
	in := &lexer{s: l.s, i: l.i, depth: l.depth + 1, v: l.v}
	toks, ok := in.lex(true)
	if !ok || !analyze(toks, l.v) {
		return false
	}
	l.i = in.i
	return true
}

// backtick checks a backquoted body (l.i is on the opening backtick).
func (l *lexer) backtick() bool {
	body, rest, closed := strings.Cut(l.s[l.i+1:], "`")
	if !closed || strings.ContainsRune(body, '\\') || !safeAt(body, l.depth+1, l.v) {
		l.i++ // a refusal always moves on
		return false
	}
	l.i = len(l.s) - len(rest)
	return true
}

var braceBodyRE = regexp.MustCompile(`^[#]?[A-Za-z_][A-Za-z0-9_]*([:]?[-+?=%#/^,@][^$` + "`" + `"'\\{}()\[\]!]*)?$|^[0-9@*#?$!-]$`)

// expansion reads what follows a `$` (l.i is on it).
func (l *lexer) expansion() bool {
	start := l.i
	ok := l.expansion0()
	if !ok && l.i == start {
		l.i++ // a refusal always moves on: a caller that ignored it would still end
	}
	return ok
}

func (l *lexer) expansion0() bool {
	s := l.s
	switch l.at(l.i + 1) {
	case '(':
		if l.at(l.i+2) == '(' {
			return false // $(( arithmetic assigns
		}
		l.i += 2
		return l.subst()
	case '{':
		body, rest, closed := strings.Cut(s[l.i+2:], "}")
		if !closed || !braceBodyRE.MatchString(body) {
			return false // ${!x}, ${x[..]}, ${{ }} and anything nested
		}
		l.i = len(s) - len(rest)
		return true
	case '\'':
		return false // $'..' hides escapes in a command word
	case '"':
		return false
	}
	l.i++
	return true
}

// word reads one word: quotes, escapes and expansions up to an unquoted
// blank or operator.
//
// A failure leaves the position at the end of the script, so that a caller
// which ignored it could neither loop nor index past the end: it would read
// a verdict, and the tests assert that verdict.
func (l *lexer) word() bool {
	ok := l.word0()
	if !ok {
		l.i = len(l.s)
		return false
	}
	return true
}

func (l *lexer) word0() bool {
	s := l.s
	for l.i < len(s) {
		c := s[l.i]
		switch {
		case isBlank(c) || strings.IndexByte("\n;&|()<>", c) >= 0:
			return true
		case c == '\\':
			last := l.i+1 >= len(s)
			l.i = min(l.i+2, len(s))
			if last {
				return false // an escape with nothing to escape
			}
		case c == '\'':
			_, rest, ok := strings.Cut(s[l.i+1:], "'")
			l.i = len(s) - len(rest) // the end when the quote never closes
			if !ok {
				return false
			}
		case c == '"':
			l.i++
			closed := false
			for l.i < len(s) && !closed {
				switch s[l.i] {
				case '"':
					l.i++
					closed = true
				case '\\':
					l.i = min(l.i+2, len(s)) // the loop then ends unclosed
				case '$':
					if ok := l.expansion(); !ok {
						return false
					}
				case '`':
					if ok := l.backtick(); !ok {
						return false
					}
				default:
					l.i++
				}
			}
			if !closed {
				return false
			}
		case c == '$':
			if ok := l.expansion(); !ok {
				return false
			}
		case c == '`':
			if ok := l.backtick(); !ok {
				return false
			}
		default:
			l.i++
		}
	}
	return true
}

var bannedTestArgs = map[string]bool{"-eq": true, "-ne": true, "-lt": true, "-le": true, "-gt": true, "-ge": true, "-v": true, "-R": true}

var declFlagRE = regexp.MustCompile(`^[-+]([A-Za-z]*)$`)

// declArgOK: an argument of declare/typeset/local is a flag without `n`, a
// `--`, or begins with a letter or underscore (a name, possibly `=value`).
func declArgOK(a string) bool {
	if a == "--" {
		return true
	}
	if m := declFlagRE.FindStringSubmatch(a); m != nil {
		return !strings.Contains(m[1], "n")
	}
	return a != "" && (a[0] == '_' || (a[0] >= 'A' && a[0] <= 'Z') || (a[0] >= 'a' && a[0] <= 'z'))
}

// pureCommands neither run a program that could write the env file nor
// assign: a step made only of them cannot change what a later step reads.
var pureCommands = map[string]bool{
	"echo": true, "printf": true, "cd": true, "pwd": true, "true": true, "false": true, ":": true,
	"test": true, "[": true, "[[": true, "exit": true, "return": true, "shift": true, "set": true,
	"mkdir": true, "rm": true, "cp": true, "mv": true, "ls": true, "cat": true, "touch": true,
	"chmod": true, "grep": true, "head": true, "tail": true, "sort": true, "wc": true, "diff": true,
	"date": true, "uname": true, "sleep": true, "basename": true, "dirname": true,
	"curl": true, "wget": true, "tar": true, "unzip": true,
	"export": true, "declare": true, "typeset": true, "readonly": true, "local": true, "read": true,
}

// pureSub are the subcommands of go and git that run no program of the
// repository (no run, test, generate, hooks).
var pureSub = map[string]map[string]bool{
	"go":  {"install": true, "get": true, "version": true, "mod": true, "env": true},
	"git": {"rev-parse": true, "describe": true, "log": true, "diff": true, "status": true, "tag": true},
}

var (
	targetNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(=|$)`)
	plainNameRE  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	unquoteRE    = regexp.MustCompile(`['"\\]`)
)

func deq(raw string) string { return unquoteRE.ReplaceAllString(raw, "") }

func analyze(toks []tok, v *verdict) bool {
	cmd := true
	name := ""
	nargs := 0
	inDbl, forList, printfName := false, false, false
	for _, t := range toks {
		if inDbl {
			if t.kind == tWord {
				if t.raw == "]]" {
					inDbl, cmd = false, false
				} else if bannedTestArgs[deq(t.raw)] {
					return false
				}
			}
			continue
		}
		switch t.kind {
		case tOp:
			cmd, name, nargs, forList, printfName = true, "", 0, false, false
			continue
		case tRedir:
			continue
		}
		if forList {
			continue
		}
		if !cmd {
			switch name {
			case "[", "test":
				if bannedTestArgs[deq(t.raw)] {
					return false
				}
			case "declare", "typeset", "local":
				if !declArgOK(t.raw) {
					v.dyn = true
					return false
				}
			case "export", "readonly", "read":
				if t.raw != "" && (t.raw[0] == '-' || t.raw[0] == '+') {
					break
				}
				if !targetNameRE.MatchString(t.raw) {
					v.dyn = true
					return false
				}
			case "printf":
				switch {
				case printfName:
					printfName = false
					if !plainNameRE.MatchString(t.raw) {
						v.dyn = true
						return false
					}
				case nargs == 0 && t.raw == "-v":
					printfName = true
				case nargs == 0 && (deq(t.raw) == "-v" || strings.HasPrefix(deq(t.raw), "$")):
					v.dyn = true // an option or format built from a variable
					return false
				}
			case "go", "git":
				if nargs == 0 && !pureSub[name][t.raw] {
					v.impure = true
				}
			}
			nargs++
			continue
		}
		switch t.raw {
		case "if", "then", "else", "elif", "while", "until", "do", "!", "{":
			continue
		case "fi", "done", "}":
			cmd = false
			name = ""
			continue
		case "for":
			cmd, forList = false, true
			continue
		}
		if assignWordRE.MatchString(t.raw) {
			continue
		}
		if !safeCommands[t.raw] {
			return false
		}
		cmd, name, nargs = false, t.raw, 0
		if !pureCommands[name] && pureSub[name] == nil {
			v.impure = true
		}
		if name == "[[" {
			inDbl = true
		}
	}
	return true
}
