package main

import (
	"regexp"
	"strings"
)

// safeScript is the fail-closed half of the variable scan. A script is safe
// only when every token sits in a state the lexer below models exactly as bash
// reads it (bash(1) SHELL GRAMMAR), and every simple command is one of a short
// allowlist whose arguments have a known shape. Anything else is unsafe:
//
//   - a command word outside the allowlist (so no declare, typeset, local,
//     export, readonly, read, mapfile, let, eval, source, `.`, trap, exec: none
//     can be named, whatever is quoted, escaped or built from an expansion);
//   - an assignment prefix (`VAR=x cmd`), arithmetic (`((`, `$((`, `$[`, an
//     arithmetic operator of `[[`, `test`), a transformation `${x@..}`, an
//     indirect or subscripted expansion, a here-document, a function;
//   - `printf` whose first word can be an option (`-v` in any spelling);
//   - a redirection other than to /dev/null, a literal path under the workspace,
//     $GITHUB_OUTPUT or $GITHUB_STEP_SUMMARY, or to a file descriptor;
//   - a `for` or `[[` the lexer cannot segment as bash does.
//
// What is safe may still start a program that appends to the runner's env file
// unseen (verdict.impure): a command outside the pure allowlist, a flag or
// operand of a pure one that is not known, a standalone assignment to a name
// that is not lower case (PATH, GOFLAGS, GIT_*, CC), or any write (a redirect
// other than to /dev/null or the runner's output files, cp, mv, touch, mkdir,
// curl, wget, tar, unzip): a path is judged by its spelling, and a committed
// symlink can lead it to the files git and go read.
var pureCommands = map[string]bool{
	"echo": true, "printf": true, "cd": true, "pwd": true, "true": true, "false": true, ":": true,
	"test": true, "[": true, "exit": true, "return": true, "shift": true, "set": true,
	"ls": true, "cat": true, "chmod": true, "rm": true, "grep": true, "head": true, "tail": true, "wc": true,
	"diff": true, "date": true, "uname": true, "sleep": true, "basename": true, "dirname": true,
	"mkdir": true, "touch": true, "cp": true, "mv": true, "sort": true,
	"curl": true, "wget": true, "tar": true, "unzip": true, "go": true, "git": true,
}

// inertCommands read their words as data whatever the words are: no flag of
// theirs starts a program or writes a file the scan cares about.
var inertCommands = map[string]bool{
	"echo": true, "pwd": true, "true": true, "false": true, ":": true, "exit": true, "return": true,
	"shift": true, "ls": true, "cat": true, "chmod": true, "rm": true, "grep": true, "head": true, "tail": true,
	"wc": true, "diff": true, "date": true, "uname": true, "sleep": true, "basename": true, "dirname": true,
}

// otherCommands are safe to name but run whatever they are given: impure.
var otherCommands = map[string]bool{"make": true}

// pureSub are the subcommands of go and git that run no program of the
// repository (no run, test, generate, hooks).
var pureSub = map[string]map[string]bool{
	"go":  {"install": true, "get": true, "version": true, "mod": true, "env": true},
	"git": {"rev-parse": true, "describe": true, "log": true, "diff": true, "status": true, "tag": true},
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

// verdict collects what a script does beyond being safe: impure is a command
// that may run a program able to write the runner's env file unseen.
type verdict struct{ impure bool }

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

// openers are the reserved words after which a `(` opens a subshell.
var openers = map[string]bool{"if": true, "then": true, "else": true, "elif": true, "while": true, "until": true, "do": true, "!": true, "{": true}

func isBlank(c byte) bool { return c == ' ' || c == '\t' }

var fdWordRE = regexp.MustCompile(`^\{[A-Za-z_][A-Za-z0-9_]*\}$`)

// redirOps, longest first.
var redirOps = []string{"<<<", ">>", ">|", ">&", "<&", "<>", ">", "<"}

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
			// bash joins the lines before it reads `((`: a continuation next to
			// `(`, `)` or `$` can turn a subshell into arithmetic. Not modelled.
			if (l.i > 0 && strings.IndexByte("()$", s[l.i-1]) >= 0) || (l.i+2 < len(s) && strings.IndexByte("()$", s[l.i+2]) >= 0) {
				return nil, false
			}
			l.i += 2
		case c == '\n':
			toks = append(toks, tok{tOp, "\n"})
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
			toks = append(toks, tok{tOp, s[l.i:j]})
			l.i = j
		case c == '(':
			if l.i+1 < len(s) && s[l.i+1] == '(' {
				return nil, false // arithmetic command
			}
			// `f()`, `f ()` and `a=(`: a function or an array. A word directly
			// before `(` is refused unless it is a keyword that starts a command.
			if n := len(toks); n > 0 && toks[n-1].kind == tWord && !openers[toks[n-1].raw] {
				return nil, false
			}
			parens++
			toks = append(toks, tok{tOp, "("})
			l.i++
		case c == ')':
			l.i++
			if sub && parens == 0 {
				return toks, true
			}
			parens--
			toks = append(toks, tok{tOp, ")"})
		case c == '<' || c == '>':
			if l.i+1 < len(s) && s[l.i+1] == '(' {
				l.i += 2
				if !l.subst() {
					return nil, false
				}
				toks = append(toks, tok{tWord, "<()"})
				break
			}
			// A here-document (`<<`, `<<-`) lexes as `<` then `<`: the second
			// is a redirection where the first needs a word, so the parser
			// refuses it. The default is the one-byte operator, so the loop
			// always advances.
			o := string(c)
			for _, cand := range redirOps {
				if strings.HasPrefix(s[l.i:], cand) {
					o = cand
					break
				}
			}
			toks = append(toks, tok{tRedir, o})
			l.i += len(o)
		default:
			start := l.i
			if ok := l.word(); !ok {
				return nil, false
			}
			toks = append(toks, tok{tWord, s[start:l.i]})
			lastEnd = l.i
		}
		if n := len(toks); n >= 2 && toks[n-1].kind == tRedir && toks[n-2].kind == tWord && lastEnd == l.i-len(toks[n-1].raw) {
			// a word glued to the redirection: only a file descriptor number is
			// the redirection's own; `{fd}>` opens a descriptor behind the scan
			if fdWordRE.MatchString(toks[n-2].raw) {
				return nil, false
			}
			if isDigits(toks[n-2].raw) {
				toks = append(toks[:n-2], toks[n-1])
			}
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

// braceBodyRE is the body of a `${...}` the scan reads: a name with an
// optional operator and a literal word, or a special parameter. The `@`
// transformations (`${x@P}` expands the value as a prompt string, which runs
// command substitutions) are not among the operators.
var braceBodyRE = regexp.MustCompile(`^[#]?[A-Za-z_][A-Za-z0-9_]*([:]?[-+?=%#/^,][^$` + "`" + `"'\\{}()\[\]!]*)?$|^[0-9@*#?$!-]$`)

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
			return false // ${!x}, ${x[..]}, ${x@P}, ${{ }} and anything nested
		}
		l.i = len(s) - len(rest)
		return true
	case '[':
		return false // $[ ] is the old arithmetic expansion: it assigns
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
			// bash deletes a backslash-newline before it splits words, so
			// `ev\<newline>al` is `eval`: the lexer would read two.
			if last || s[l.i+1] == '\n' {
				l.i = min(l.i+2, len(s))
				return false // an escape with nothing to escape, or a continuation
			}
			l.i += 2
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
					if l.at(l.i+1) == '\n' {
						return false // a continuation inside the quotes is deleted by bash
					}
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

var (
	plainNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	lowerNameRE = regexp.MustCompile(`^[a-z_][a-z0-9_]*$`)
	unquoteRE   = regexp.MustCompile(`['"\\]`)
	// pathRE is a literal workspace-relative path: no quote, expansion, glob,
	// tilde or brace, not absolute, not an option.
	pathRE    = regexp.MustCompile(`^[A-Za-z0-9_.,+@=%][A-Za-z0-9_.,+@=%/-]*$`)
	pathRawRE = regexp.MustCompile(`^(?:'([^']*)'|"([^"]*)"|([^'"]*))$`)
)

func deq(raw string) string { return unquoteRE.ReplaceAllString(raw, "") }

// firstLit is the first byte of a word once its quotes and escapes are
// removed: the byte bash sees first, 0 for an empty word.
func firstLit(raw string) byte {
	d := deq(raw)
	if d == "" {
		return 0
	}
	return d[0]
}

// okPath is a literal path under the workspace, bare or in one pair of quotes.
func okPath(raw string) bool {
	m := pathRawRE.FindStringSubmatch(raw)
	if m == nil {
		return false
	}
	p := m[1] + m[2] + m[3]
	if !pathRE.MatchString(p) || dangerRE.MatchString(p) {
		return false
	}
	for _, c := range strings.Split(p, "/") {
		// `..` leaves the workspace; any other dot-name (.git/config,
		// .gitconfig, .config/go/env) is configuration that git or go read and
		// that can name a program to run.
		if strings.HasPrefix(c, ".") && c != "." {
			return false
		}
	}
	return true
}

func devNull(raw string) bool { return raw == "/dev/null" }

// outputFile is a file the runner reads after the step and that cannot hold a
// variable: $GITHUB_OUTPUT and $GITHUB_STEP_SUMMARY.
func outputFile(raw string) bool {
	switch strings.ReplaceAll(raw, `"`, "") {
	case "$GITHUB_OUTPUT", "${GITHUB_OUTPUT}", "$GITHUB_STEP_SUMMARY", "${GITHUB_STEP_SUMMARY}":
		return true
	}
	return false
}

func redirOK(op, target string) bool {
	switch op {
	case ">", ">>", ">|", "&>", "&>>":
		return devNull(target) || outputFile(target) || okPath(target)
	case "<":
		return devNull(target) || okPath(target)
	case "<<<":
		return true
	case ">&", "<&":
		return isDigits(target) || target == "-"
	}
	return false // <> and anything the lexer did not name
}

type parser struct {
	toks []tok
	i    int
	v    *verdict
}

func analyze(toks []tok, v *verdict) bool {
	p := &parser{toks: toks, v: v}
	for p.i < len(toks) {
		if toks[p.i].kind == tOp {
			p.i++
			continue
		}
		if ok := p.command(); !ok {
			return false
		}
	}
	return true
}

// redirect consumes a redirection and its target word.
func (p *parser) redirect() bool {
	op := p.toks[p.i].raw
	p.i++
	if p.i >= len(p.toks) || p.toks[p.i].kind != tWord {
		return false
	}
	target := p.toks[p.i].raw
	p.i++
	if !redirOK(op, target) {
		return false
	}
	// A redirect writes a file: only /dev/null and the runner's output files
	// are known not to lead to configuration (see writers).
	switch op {
	case ">", ">>", ">|", "&>", "&>>":
		if !devNull(target) && !outputFile(target) {
			p.v.impure = true
		}
	}
	return true
}

// command reads one simple (or reserved-word) command from p.i, which is on a
// word or a redirection.
func (p *parser) command() bool {
	var assigns []string
	first := true // no word and no redirection yet: a reserved word is recognised
	for p.i < len(p.toks) {
		t := p.toks[p.i]
		switch {
		case t.kind == tOp:
			return p.standalone(assigns)
		case t.kind == tRedir:
			first = false
			if ok := p.redirect(); !ok {
				return false
			}
		case assignWordRE.MatchString(t.raw):
			first = false
			assigns = append(assigns, t.raw)
			p.i++
		default:
			return p.word(assigns, first)
		}
	}
	return p.standalone(assigns)
}

// standalone: assignments with no command. A lower-case name is a variable the
// scan reads; any other (PATH, GOFLAGS, GIT_*, CC...) changes what a program
// started later does.
func (p *parser) standalone(assigns []string) bool {
	for _, a := range assigns {
		name, _, _ := strings.Cut(a, "=")
		if !lowerNameRE.MatchString(strings.TrimSuffix(name, "+")) {
			p.v.impure = true
		}
	}
	return true
}

func (p *parser) word(assigns []string, first bool) bool {
	t := p.toks[p.i]
	if first {
		switch t.raw {
		case "if", "then", "else", "elif", "while", "until", "do", "!", "{":
			p.i++
			return true
		case "fi", "done", "}":
			p.i++
			return p.closed()
		case "for":
			return p.forLoop()
		case "[[":
			return p.dbl()
		}
	}
	if len(assigns) > 0 {
		return false // `VAR=x cmd`: the prefix is in cmd's environment
	}
	p.i++
	var args []tok
	for p.i < len(p.toks) && p.toks[p.i].kind != tOp {
		if p.toks[p.i].kind == tRedir {
			if ok := p.redirect(); !ok {
				return false
			}
			continue
		}
		args = append(args, p.toks[p.i])
		p.i++
	}
	return p.check(t.raw, args)
}

// closed: after fi, done or } only redirections may follow before a separator.
func (p *parser) closed() bool {
	for p.i < len(p.toks) && p.toks[p.i].kind == tRedir {
		if ok := p.redirect(); !ok {
			return false
		}
	}
	return p.i >= len(p.toks) || p.toks[p.i].kind == tOp
}

// forLoop reads `for NAME in WORD... ;|newline` and nothing else: bash also
// reads `for NAME do` and `for NAME;`, which take their words from the command
// line, and a loop it cannot segment is a loop it cannot check.
func (p *parser) forLoop() bool {
	p.i++
	if p.i+1 >= len(p.toks) || p.toks[p.i].kind != tWord || p.toks[p.i+1].raw != "in" || p.toks[p.i+1].kind != tWord {
		return false
	}
	if !plainNameRE.MatchString(p.toks[p.i].raw) {
		return false
	}
	if !lowerNameRE.MatchString(p.toks[p.i].raw) {
		p.v.impure = true
	}
	p.i += 2
	for p.i < len(p.toks) && p.toks[p.i].kind == tWord {
		p.i++
	}
	if p.i >= len(p.toks) {
		return false
	}
	t := p.toks[p.i]
	return t.kind == tOp && (t.raw == ";" || t.raw == "\n")
}

var bannedTestArgs = map[string]bool{"-eq": true, "-ne": true, "-lt": true, "-le": true, "-gt": true, "-ge": true, "-v": true, "-R": true}

// dbl reads `[[ ... ]]`: words, `&&`, `||`, parentheses, and a newline only
// after one of those. A `;`, `&`, `|` or redirection inside is not a
// conditional expression, and the operators that evaluate arithmetic are out.
func (p *parser) dbl() bool {
	p.i++
	prev := "[["
	for p.i < len(p.toks) {
		t := p.toks[p.i]
		p.i++
		switch t.kind {
		case tRedir:
			return false
		case tOp:
			if t.raw == "\n" && prev != "&&" && prev != "||" && prev != "(" {
				return false
			}
			if t.raw != "\n" && t.raw != "&&" && t.raw != "||" && t.raw != "(" && t.raw != ")" {
				return false
			}
		default:
			if t.raw == "]]" {
				return p.closed()
			}
			if bannedTestArgs[deq(t.raw)] {
				return false
			}
		}
		prev = t.raw
	}
	return false // never closed
}

var (
	unaryTest = map[string]bool{"-n": true, "-z": true, "-f": true, "-d": true, "-e": true, "-s": true, "-r": true, "-w": true, "-x": true, "-L": true, "-h": true}
	binaryOps = map[string]bool{"=": true, "==": true, "!=": true}
	setOpts   = map[string]bool{"pipefail": true, "errexit": true, "nounset": true, "xtrace": true, "noglob": true, "noclobber": true, "allexport": true, "verbose": true, "posix": true, "errtrace": true}
	setFlagRE = regexp.MustCompile(`^[-+][euxvCfaBE]*$`)
	setOptRE  = regexp.MustCompile(`^[-+][euxvCfaBE]*o$`)
)

// testShape accepts the argument shapes of test and `[` whose operators are
// literal and cannot evaluate arithmetic: one word, a unary file or string
// test, a binary string comparison, each with an optional leading `!`.
func testShape(a []tok) bool {
	if len(a) > 0 && a[0].raw == "!" {
		a = a[1:]
	}
	switch len(a) {
	case 0, 1:
		return true
	case 2:
		return unaryTest[a[0].raw]
	case 3:
		return binaryOps[a[1].raw]
	}
	return false
}

func setShape(a []tok) bool {
	for k := 0; k < len(a); k++ {
		w := a[k].raw
		switch {
		case w == "--":
			return true // the rest are positional parameters
		case setOptRE.MatchString(w):
			k++
			if k >= len(a) || !setOpts[a[k].raw] {
				return false
			}
		case setFlagRE.MatchString(w):
		case strings.ContainsAny(w, "-+") && (w[0] == '-' || w[0] == '+'):
			return false // -k (keywords), -m, an option built from quotes...
		}
	}
	return true
}

// spec is the shape of the arguments of a command that can start a program or
// write a file: a literal flag matching flags, the flags that take a value, and
// where its files go. A shape it does not recognise is impure, not unsafe.
type spec struct {
	flags *regexp.Regexp
	val   map[string]bool // flag -> its value must be a literal path (false: any word)
	dest  int             // 1: the last word is a literal path; 2: every word is
	dash  bool            // a path value may be `-`
}

var specs = map[string]spec{
	"sort":  {flags: regexp.MustCompile(`^-[unrVfbdiMhgcs]+$|^--(unique|numeric-sort|reverse|version-sort|ignore-case|stable|check)$`)},
	"cp":    {flags: regexp.MustCompile(`^-[rRfpavnu]+$`), dest: 1},
	"mv":    {flags: regexp.MustCompile(`^-[fvnu]+$`), dest: 1},
	"touch": {dest: 2},
	"mkdir": {flags: regexp.MustCompile(`^-[pv]+$`), dest: 2},
	"tar": {
		flags: regexp.MustCompile(`^-[xtzvjJfpC]+$|^--(strip-components=[0-9]+|gzip|bzip2|xz|extract|list|verbose|no-same-owner)$`),
		val:   map[string]bool{"-C": true, "-f": false},
	},
	"unzip": {flags: regexp.MustCompile(`^-[qojnd]+$`), val: map[string]bool{"-d": true}},
	"curl": {
		flags: regexp.MustCompile(`^-[sSfLOvkIoH]+$|^--(fail|silent|show-error|location|remote-name|output)$`),
		val:   map[string]bool{"-o": true, "--output": true, "-H": false},
		dash:  true,
	},
	"wget": {flags: regexp.MustCompile(`^-[qcvnO]+$`), val: map[string]bool{"-O": true}, dash: true},
	"go": {
		flags: regexp.MustCompile(`^-(v|x|n|u|d|t|m|a|race|trimpath|work|json|tool|modcacherw|mod=(mod|readonly|vendor)|buildvcs=(true|false)|tags=[A-Za-z0-9_,.]+)$`),
	},
	"git": {
		flags: regexp.MustCompile(`^-([0-9]+|n[0-9]+|[qsl])$|^--(short|abbrev(=[0-9]+)?|tags|always|dirty|long|exact-match|porcelain|oneline|name-only|name-status|quiet|exit-code|no-ext-diff|no-textconv|show-toplevel|abbrev-ref|git-dir|is-inside-work-tree|verify|stat|no-color|first-parent|(format|pretty)=[A-Za-z0-9%._:/,-]*)$`),
	},
}

// writers are the commands that write files: tar and unzip also because an
// archive can hold .git/config or any file git and go read.
var writers = map[string]bool{
	"cp": true, "mv": true, "touch": true, "mkdir": true, "curl": true, "wget": true, "tar": true, "unzip": true,
}

var (
	tarModeRE = regexp.MustCompile(`^[xtzvjJfp]+$`)
	globRE    = regexp.MustCompile(`[*?\[{~]`)
	// ${NAME} is a plain read, not a brace expansion
	plainBraceRE = regexp.MustCompile(`\$\{[A-Za-z_][A-Za-z0-9_]*\}`)
)

// valKey is the key of a flag that takes a value: `-o`, `--output`, or the last
// letter of a bundle (`-sSLo`). A value letter inside a bundle, not last, would
// take the rest of the bundle as its value: that shape is not known.
func valKey(sp spec, flag string) (string, bool) {
	if len(flag) > 2 && flag[1] != '-' {
		for _, c := range flag[1 : len(flag)-1] {
			if _, ok := sp.val["-"+string(c)]; ok {
				return "", false
			}
		}
		return "-" + flag[len(flag)-1:], true
	}
	return flag, true
}

// shapeOK reports whether args fit sp: a flag is literal and listed, a word
// before `--` cannot expand into a flag, and the files written are literal.
func shapeOK(sp spec, args []tok) bool {
	dd := false
	last := -1
	for k := 0; k < len(args); k++ {
		w := args[k].raw
		switch {
		case dd:
			// free after `--`
		case w == "--":
			dd = true
			continue
		case len(w) > 1 && (w[0] == '-' || w[0] == '+'):
			if sp.flags == nil || !sp.flags.MatchString(w) {
				return false
			}
			key, ok := valKey(sp, w)
			if !ok {
				return false
			}
			if path, takes := sp.val[key]; takes {
				k++
				if k >= len(args) {
					return false
				}
				if path && !(sp.dash && args[k].raw == "-") && !okPath(args[k].raw) {
					return false
				}
			}
			continue
		default:
			c := firstLit(w)
			if c == '-' || c == '+' || c == '$' || c == '`' || c == '<' || globRE.MatchString(plainBraceRE.ReplaceAllString(w, "")) {
				return false // an option or a name built by the shell
			}
		}
		if sp.dest == 2 && !okPath(w) {
			return false
		}
		last = k
	}
	return sp.dest != 1 || last < 0 || okPath(args[last].raw)
}

func (p *parser) check(name string, args []tok) bool {
	switch {
	case inertCommands[name]:
		return true
	case name == "printf":
		// the first word is an option when it starts with `-` once its quotes
		// and escapes are gone, or when the shell builds it: `-v NAME` assigns
		if len(args) > 0 && args[0].raw != "--" {
			if c := firstLit(args[0].raw); c == '-' || c == '$' || c == '`' || c == '<' || c == 0 {
				return false
			}
		}
		return true
	case name == "set":
		return setShape(args)
	case name == "test":
		return testShape(args)
	case name == "[":
		if len(args) == 0 || args[len(args)-1].raw != "]" {
			return false
		}
		return testShape(args[:len(args)-1])
	case name == "cd":
		// cd with no argument, `-`, or a path outside the workspace reaches
		// $HOME or the config directories git and go read; a directory inside
		// it may be a copy of .git or a tree whose config the auditor never
		// saw. Only the checkout root itself is pure.
		if len(args) != 1 || args[0].raw != "." {
			p.v.impure = true
		}
		return true
	case name == "go" || name == "git":
		p.subcommand(name, args)
		return true
	case otherCommands[name]:
		p.v.impure = true
		return true
	}
	sp, ok := specs[name]
	if !ok {
		return false
	}
	if name == "tar" && len(args) > 0 && tarModeRE.MatchString(args[0].raw) {
		args = append([]tok{{tWord, "-" + args[0].raw}}, args[1:]...)
	}
	// An archive can hold .git/config or any file git and go read: extraction
	// is never pure.
	// A write is never pure: okPath judges how a path is spelled, not where it
	// leads, and a committed symlink (gocfg -> ~/.config/go) reaches the files
	// git and go read. The auditor cannot see the tree, so it fails closed.
	if !shapeOK(sp, args) || writers[name] {
		p.v.impure = true
	}
	return true
}

var goModSub = map[string]bool{"download": true, "verify": true, "tidy": true, "graph": true, "why": true}

// subcommand: go and git are pure only for a literal subcommand of pureSub with
// known flags (no -toolexec, -ldflags, -ext-diff, -c, -C).
func (p *parser) subcommand(name string, args []tok) {
	if len(args) == 0 || !pureSub[name][args[0].raw] {
		p.v.impure = true
		return
	}
	sp := specs[name]
	rest := args[1:]
	if name == "go" && args[0].raw == "env" {
		sp = spec{flags: regexp.MustCompile(`^-json$`)}
		for _, a := range rest {
			if a.raw != "-json" && !plainNameRE.MatchString(a.raw) {
				p.v.impure = true
			}
		}
	}
	if name == "go" && args[0].raw == "mod" && (len(rest) == 0 || !goModSub[rest[0].raw]) {
		p.v.impure = true
	}
	if !shapeOK(sp, rest) {
		p.v.impure = true
	}
}
