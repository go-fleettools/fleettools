package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
	"golang.org/x/mod/modfile"
)

// The fixer for cover-total-rounded. A step that gates coverage on the rounded
// total of `go tool cover -func` (99.95% prints as 100.0%) is rewritten to
//
//	env "$(go -C "${{ github.workspace }}/tools/covblocks" tool -n github.com/go-fleettools/fleettools/cmd/covblocks)" --max 0 cover.out
//
// the form go-notebook/notebook ci.yml uses. The gate is what the original
// said and nothing else: the lines that print, pick and compare the total are
// replaced by that one command, which exits 1 on one uncovered block. The
// side module tools/covblocks is made by the machinery of the go run/install
// fixer (buildModules), so the version is frozen the same way.
//
// Every refusal leaves the file untouched and says why, because a gate that is
// deleted by mistake is a CI that passes with no coverage check at all.

const covblocksPkg = "github.com/go-fleettools/fleettools/cmd/covblocks"

// covblocksQuery is the version `go get -tool` is asked for. A query, not a
// number: the existing floating-version path freezes it at what it resolves to
// and prints `pinned pkg@latest → vX`, which is the latest release. Tests
// replace it.
var covblocksQuery = "latest"

// covblocksCommand is the line that replaces a gate.
func covblocksCommand(profile string) string {
	return `env "$(go -C "${{ github.workspace }}/tools/covblocks" tool -n ` + covblocksPkg + `)" --max 0 ` + profile + ` || exit 1`
}

var (
	profileRE   = regexp.MustCompile(`--?coverprofile(?:=|\s+)["']?([^\s"';|&)]+)`)
	funcFileRE  = regexp.MustCompile(`-func(?:=|\s+)["']?([^\s"';|&)]+)`)
	plainPathRE = regexp.MustCompile(`^[A-Za-z0-9_./-]+$`)

	cmpNumRE = regexp.MustCompile(`(-lt|-le|-ge|-gt|-eq|-ne|<=|>=|<|>|!=|==)\s*\(?["']?\s*(-?[0-9]+(?:\.[0-9]+)?)`)
	bcRE     = regexp.MustCompile(`\|\s*bc\b`)
	eqNumRE  = regexp.MustCompile(`(?:^|[^=!<>-])=\s*["']?\s*([0-9]+(?:\.[0-9]+)?)`)
	cmpVarRE = regexp.MustCompile(`(-lt|-le|-ge|-gt|-eq|-ne|<=|>=|<|>|!=|==)\s*\(?["']?\s*\$`)

	displayRE  = regexp.MustCompile(`(?i)GITHUB_(STEP_SUMMARY|OUTPUT|ENV|PATH)|badge`)
	redirectRE = regexp.MustCompile(`\d*>>?\s*([^=\s]\S*)`)
	// fdDupRE is a file-descriptor copy (2>&1), which writes to no file. &>file
	// is not one: it writes file, and redirectRE must see it.
	fdDupRE    = regexp.MustCompile(`\d*>&\d+`)
	assignRE   = regexp.MustCompile(`(?:^|[;&|\s({])([A-Za-z_]\w*)=`)
	sepRE      = regexp.MustCompile(`([;&|\s{()}])`)
	ifRE       = regexp.MustCompile(`(?:^|[;&|\s{(])if\s`)
	fiRE       = regexp.MustCompile(`(?:^|[;&|\s{(])fi(?:$|[;&|\s})])`)
	segSplitRE = regexp.MustCompile(`[;|&\n]+`)
	assignWord = regexp.MustCompile(`^[A-Za-z_]\w*=`)

	// failRE: an exit that can be non-zero (exit 1, exit !(...), exit $x), in the
	// text of an awk program, where exit is a statement.
	failRE = regexp.MustCompile(`\bexit\s*(?:[1-9]|!|\(|\$)`)
	// failArgRE: the argument of a shell command word exit that can be non-zero;
	// a quoted argument reads as Q.
	failArgRE = regexp.MustCompile(`^(?:[1-9]|!|\(|\$|Q)`)
)

var (
	// loopRE: a loop or a case, read on the skeleton (quoted text is gone)
	loopRE = regexp.MustCompile(`(?:^|[;&|\s{(])(?:for|while|until|case|select)\s`)
	// funcDefRE: a function definition, name() or function name
	funcDefRE = regexp.MustCompile(`(?:^|[;&|\s{(])(?:function\s+[A-Za-z_]|[A-Za-z_][\w.:+-]*\s*\(\s*\))`)
	// exprRE: a GitHub expression, replaced by the runner before the shell reads it
	exprRE = regexp.MustCompile(`\$\{\{.*?\}\}`)
	// braceOKRE: the only ${ } forms the segment reader can see through: a plain
	// name or a positional number. Any other ${ } hides text it does not parse.
	braceOKRE = regexp.MustCompile("^\\$\\{(?:#?[A-Za-z_][A-Za-z0-9_]*|[0-9]+)(?:[#%:/^,@+=?-][^}$`(){'\"\\\\]*)?\\}")
	// pathCmdRE: a script of the repository run by a relative path
	pathCmdRE = regexp.MustCompile(`^\./[A-Za-z0-9_./-]+$`)
)

// allowedCmds is the allow-list of command words a step may hold: what the rewrite
// can reason about. Every other command word, a name nobody thought of included,
// is refused by default.
var allowedCmds = map[string]bool{
	"go": true, "echo": true, "printf": true, "test": true, "[": true, "[[": true,
	"true": true, "false": true, ":": true, "exit": true, "set": true,
	"tail": true, "head": true, "grep": true, "awk": true, "cut": true, "tr": true,
	"sort": true, "wc": true, "cat": true, "covblocks": true,
	// the text tools and shell words the analyses above read and judge by name
	"sed": true, "gawk": true, "bc": true, "expr": true, "read": true, "tee": true,
}

// assignNameOK: the names a step may set are lowercase identifiers and a short
// list of capitalised ones that carry a coverage figure. Every other name (PATH,
// GO*, BASH_ENV, ENV, IFS, CDPATH ...) is one the shell or a tool reads.
func assignNameOK(n string) bool {
	switch n {
	case "TOTAL", "COVERAGE", "COV", "PCT", "THRESHOLD", "MIN", "TARGET":
		return true
	}
	if n == "" || n[0] < 'a' || n[0] > 'z' {
		return false
	}
	for i := 0; i < len(n); i++ {
		c := n[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_') {
			return false
		}
	}
	return true
}

// readTargets: the words that name the variables a read or a printf -v sets
// (options and their quoted arguments read as Q are kept as names to judge: a
// false refusal is accepted).
func readTargets(words []string) []string {
	var out []string
	switch words[0] {
	case "read":
		for _, w := range words[1:] {
			if !strings.HasPrefix(w, "-") {
				out = append(out, w)
			}
		}
	case "printf":
		for i := 1; i+1 < len(words); i++ {
			if words[i] == "-v" {
				out = append(out, words[i+1])
			}
		}
	}
	return out
}

// stepHazard refuses a step by what it holds anywhere, not only in the gate: the
// check is an allow-list of what the rewrite can reason about, a false refusal is
// accepted and a false acceptance is the defect. A function definition can shadow
// a command of the gate (awk() { ./check.sh || exit 1; command awk "$@"; }); cd,
// pushd, popd, CDPATH, source and . move the step to another directory; eval,
// builtin, command and exec call another command by a spelling the reader does not
// see; and a command inside ${ } is invisible to it (POSIX XCU 2.6.2).
func stepHazard(code []string) string {
	text := strings.Join(code, "\n")
	if funcDefRE.MatchString(text) {
		return "the step defines a function, which can shadow a command of the gate"
	}
	text = exprRE.ReplaceAllString(text, "X")
	for i := strings.Index(text, "${"); i >= 0; {
		if !braceOKRE.MatchString(text[i:]) {
			return "the step holds a ${ } form the rewrite does not read, where a command can hide"
		}
		next := strings.Index(text[i+2:], "${")
		if next < 0 {
			break
		}
		i += 2 + next
	}
	// the constructs that read more text as code or run a command in a way the
	// segment reader does not see: here-documents, here-strings, process
	// substitution
	for _, c := range []string{"<<", "<(", ">("} {
		if strings.Contains(text, c) {
			return "the step holds " + c + ", which is not on the allow-list of constructs the rewrite reads"
		}
	}
	segs, deep, unbalanced := rawSegmentsChecked(text)
	if deep || unbalanced {
		return "the step is too deep or does not balance, past what the rewrite reads"
	}
	for _, s := range segs {
		// an assignment, alone or as the prefix of a command, is judged by the name it
		// sets: a name the shell or a tool reads (the command search path, GO*, ENV,
		// IFS ...) can send a gate command to another program
		for _, n := range s.sets {
			if !assignNameOK(n) {
				return "the step sets " + n + ", a name the shell or a tool reads, which is not on the allow-list of names the rewrite reads"
			}
		}
		if len(s.words) == 0 {
			continue // a group, or only assignments (judged above)
		}
		for _, n := range readTargets(s.words) {
			if !assignNameOK(n) {
				return "the step sets " + n + " with read or printf -v, a name not on the allow-list of names the rewrite reads"
			}
		}
		if w := s.words[0]; !allowedCmds[w] && !pathCmdRE.MatchString(w) {
			return "the step runs " + strconv.Quote(w) + ", which is not on the allow-list of commands the rewrite reads (a command that changes directory, re-reads text as code, or shadows a command of the gate is refused by default), so what the gate reads or runs may differ from what the rewrite assumes"
		}
	}
	return ""
}

// stepFails reports whether a gate stops the step when it fails, and the first
// command that lets a failure through: what only warns, and what a || list
// swallows, would become blocking under covblocks --max 0. A command is judged
// by what it is, not by the words it prints: `echo "CI will exit 1"` is an echo.
func stepFails(segs []rawSeg, errexit bool) (fails bool, swallowed string) {
	for _, s := range segs {
		if len(s.words) == 0 {
			continue
		}
		w := s.words[0]
		// the status of the step is the status of the LAST command of a pipeline,
		// and what runs inside $( ) or backticks answers to the substitution: an
		// exit or a test there (or before a |) does not stop the step
		stops := !s.subst && s.after != "|"
		switch {
		case stops && w == "exit" && len(s.words) > 1 && failArgRE.MatchString(s.words[1]):
			fails = true
		case stops && errexit && (w == "test" || w == "[" || w == "[[") && !s.cond && s.after != "&&" && s.after != "||":
			// a test that ends its list fails the step by its status; one that
			// has an && or || after it does not (the shell's errexit ignores the
			// failure of a command in an AND-OR list other than its last)
			fails = true
		}
		// the status of a pipeline is its last command's (the default bash has no
		// pipefail): an awk that a | follows cannot fail the step
		if s.after != "|" {
			for _, p := range awkPrograms(s.raw) {
				if failRE.MatchString(p) {
					fails = true
				}
			}
		}
		if s.before == "||" && !s.group && w != "exit" && !awkExits(s.raw) && swallowed == "" {
			swallowed = strings.Join(s.words, " ")
		}
	}
	return fails, swallowed
}

func awkExits(raw string) bool {
	for _, p := range awkPrograms(raw) {
		if failRE.MatchString(p) {
			return true
		}
	}
	return false
}

// displayOnly reports whether a unit only prints the cover table: go tool
// cover -func, alone or piped to tail/head, setting nothing and testing nothing.
func displayOnly(u unit) bool {
	if len(assignedVars(u.skel)) > 0 || ifDepth(u.skel) != 0 || coverTotalRE.MatchString(u.text) || coverCmpRE.MatchString(u.text) {
		return false
	}
	segs := segments(u.skel)
	for _, w := range segs {
		isCover := w[0] == "go" && len(w) >= 3 && w[1] == "tool" && w[2] == "cover"
		if !isCover && w[0] != "tail" && w[0] != "head" {
			return false
		}
	}
	return len(segs) > 0
}

// coverVocabulary is every command a gate may hold: the ones that print, pick
// and compare the total. A gate with another command in it shares its line
// with unrelated work, and deleting it would delete that work.
var coverVocabulary = map[string]bool{
	"tail": true, "head": true, "grep": true, "egrep": true, "awk": true, "gawk": true,
	"sed": true, "cut": true, "tr": true, "read": true, "[": true, "[[": true, "test": true,
	"exit": true, "echo": true, "printf": true, "true": true, ":": true, "bc": true, "expr": true,
}

var shellKeywords = map[string]bool{
	"if": true, "then": true, "else": true, "elif": true, "fi": true, "!": true,
	"while": true, "until": true, "do": true, "done": true, "{": true, "}": true,
}

// skeleton is a script line with its quoted text replaced by Q and the
// commands inside $( ) kept, each opening a new segment: what is left is the
// commands and their unquoted words, which is all the vocabulary check reads.
func skeleton(s string) string {
	var sc skelScanner
	sc.feed(s)
	return sc.b.String()
}

// skelScanner is skeleton as a state machine that can be fed a script one line
// at a time: the quote, the $( ) nesting and the skipped ${ } it is in carry
// from one feed to the next, so the cost of a unit of N lines is N feeds, not
// N prefixes.
type skelScanner struct {
	b     strings.Builder
	stack []byte // 'c' command, 'd' inside "...", 'p' inside ( ) or $( )
	mode  byte   // 0 normal; '\'' inside '...'; '$' inside $'...'; '}' skipping to }; '{' skipping to }}
	// a backslash at the end of a feed escapes the character of the next feed
	esc bool
}

func (sc *skelScanner) feed(s string) {
	if sc.stack == nil {
		sc.stack = []byte{'c'}
	}
	b := &sc.b
	// quoted spans and skipped expansions are consumed here, wherever the
	// feed ends inside them
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch sc.mode {
		case '\'':
			if c == '\'' {
				sc.mode = 0
			}
			continue
		case '$':
			// $'...': a backslash escape never ends it (POSIX XCU 2.2.4)
			switch {
			case sc.esc:
				sc.esc = false
			case c == '\\':
				sc.esc = true
			case c == '\'':
				sc.mode = 0
			}
			continue
		case '}':
			if c == '}' {
				sc.mode = 0
			}
			continue
		case '{':
			if strings.HasPrefix(s[i:], "}}") {
				sc.mode = 0
				i++
			}
			continue
		}
		if sc.esc {
			sc.esc = false
			continue
		}
		top := sc.stack[len(sc.stack)-1]
		if top == 'd' {
			switch {
			case c == '\\':
				sc.esc = true
			case c == '"':
				sc.stack = sc.stack[:len(sc.stack)-1]
			case c == '`':
				b.WriteString(" BACKTICK ")
			case strings.HasPrefix(s[i:], "$("):
				sc.stack = append(sc.stack, 'p')
				b.WriteString(" ; ")
				i++
			case strings.HasPrefix(s[i:], "${{"):
				sc.mode = '{'
				i += 2
			case strings.HasPrefix(s[i:], "${"):
				sc.mode = '}'
				i++
			}
			continue
		}
		switch {
		case c == '\\':
			b.WriteByte(' ')
			sc.esc = true
		case c == '\'':
			sc.mode = '\''
			if i > 0 && s[i-1] == '$' {
				sc.mode = '$'
			}
			b.WriteByte('Q')
		case c == '"':
			sc.stack = append(sc.stack, 'd')
			b.WriteByte('Q')
		case c == '`':
			b.WriteString(" BACKTICK ")
		case strings.HasPrefix(s[i:], "$("):
			sc.stack = append(sc.stack, 'p')
			b.WriteString(" ; ")
			i++
		case strings.HasPrefix(s[i:], "${{"):
			sc.mode = '{'
			i += 2
			b.WriteByte('Q')
		case strings.HasPrefix(s[i:], "${"):
			sc.mode = '}'
			i++
			b.WriteByte('Q')
		case c == '(':
			sc.stack = append(sc.stack, 'p')
			b.WriteString(" ; ")
		case c == ')':
			if top == 'p' && len(sc.stack) > 1 {
				sc.stack = sc.stack[:len(sc.stack)-1]
			}
			b.WriteByte(' ')
		default:
			b.WriteByte(c)
		}
	}
}

// segments splits a skeleton into simple commands, each as its words with the
// leading keywords and assignments removed.
func segments(skel string) [][]string {
	skel = fdDupRE.ReplaceAllString(skel, "")
	var out [][]string
	for _, seg := range segSplitRE.Split(skel, -1) {
		w := strings.Fields(seg)
		for len(w) > 0 && (shellKeywords[w[0]] || assignWord.MatchString(w[0])) {
			w = w[1:]
		}
		if len(w) > 0 {
			out = append(out, w)
		}
	}
	return out
}

// unit is one shell command as written over one or more physical lines.
type unit struct {
	start, end int // script lines, inclusive
	text       string
	skel       string
}

// logicalUnits joins the lines of code that one command spans: a trailing
// backslash, a trailing | or && or ||, an open quote, or an open brace.
func logicalUnits(code []string) []unit {
	var us []unit
	for i := 0; i < len(code); {
		var cs contScan
		j := i
		for {
			cs.feed(code[j], j > i)
			if j+1 >= len(code) || !cs.wantsMore(code[j]) {
				break
			}
			j++
		}
		us = append(us, unit{i, j, strings.Join(code[i:j+1], "\n"), cs.sk.b.String()})
		i = j + 1
	}
	return us
}

// continues reports whether the command read so far wants another line.
func continues(s string) bool {
	var cs contScan
	cs.feed(s, false)
	last := s
	if k := strings.LastIndexByte(s, '\n'); k >= 0 {
		last = s[k+1:]
	}
	return cs.wantsMore(last)
}

// contScan decides, line by line, whether a command goes on: it keeps what it
// has read of the unit (its skeleton, its open quote, its brace balance), so
// feeding a line costs the length of that line.
type contScan struct {
	sk       skelScanner
	q        byte // open quote of the raw text: 0, '\'', '"' or '$' for $'...'
	esc      bool
	opens    int
	closes   int
	skelDone int // how much of sk's output the brace counts have seen
}

// feed reads one more line; newline says it is joined to the previous one.
func (c *contScan) feed(line string, newline bool) {
	if newline {
		c.sk.feed("\n")
		c.scanQuote("\n")
	}
	c.sk.feed(line)
	c.scanQuote(line)
	// count the braces of what the skeleton gained, from two bytes back so a
	// token that straddles the two feeds is seen once
	out := c.sk.b.String()
	from := max(c.skelDone-2, 0)
	seen, now := out[from:c.skelDone], out[from:]
	c.skelDone = len(out)
	count := func(pat string) int { return strings.Count(now, pat) - strings.Count(seen, pat) }
	c.opens += count(" { ") + count("{ ")
	c.closes += count("}") + count(" }") + count("; }")
}

func (c *contScan) scanQuote(s string) {
	for i := 0; i < len(s); i++ {
		switch {
		case c.esc:
			c.esc = false
		case c.q == '\'':
			if s[i] == '\'' {
				c.q = 0
			}
		case c.q == '$':
			if s[i] == '\\' {
				c.esc = true
			} else if s[i] == '\'' {
				c.q = 0
			}
		case c.q == '"':
			if s[i] == '\\' {
				c.esc = true
			} else if s[i] == '"' {
				c.q = 0
			}
		case s[i] == '\\':
			c.esc = true
		case s[i] == '\'':
			c.q = '\''
			if i > 0 && s[i-1] == '$' {
				c.q = '$'
			}
		case s[i] == '"':
			c.q = '"'
		}
	}
}

// wantsMore: the last line ended in a backslash, | or &&, a quote is open, or a
// { group is.
func (c *contScan) wantsMore(last string) bool {
	t := strings.TrimRight(last, " \t")
	if strings.HasSuffix(t, "\\") || strings.HasSuffix(t, "|") || strings.HasSuffix(t, "&&") {
		return true
	}
	return c.q != 0 || c.opens > c.closes
}

func ifDepth(skel string) int {
	// a separator shared by two words (`fi\nfi`, `fi;fi`) is consumed by the
	// first match and would hide the second: double each one so both are read
	skel = sepRE.ReplaceAllString(skel, "$1$1")
	return len(ifRE.FindAllString(skel, -1)) - len(fiRE.FindAllString(skel, -1))
}

// assignedVars is the shell variables a unit sets: name=..., or read's words.
func assignedVars(skel string) []string {
	var vars []string
	for _, m := range assignRE.FindAllStringSubmatch(skel, -1) {
		vars = append(vars, m[1])
	}
	for _, w := range segments(skel) {
		if w[0] == "read" {
			for _, a := range w[1:] {
				if !strings.HasPrefix(a, "-") && a != "Q" {
					vars = append(vars, a)
				}
			}
		}
	}
	return vars
}

// writesVar names a variable of vars that the unit sets: name=..., read, or a
// builtin that names it (declare, typeset, local, export, readonly, unset,
// mapfile, readarray, let, getopts, printf -v), or "".
func writesVar(skel string, vars map[string]bool) string {
	for _, v := range assignedVars(skel) {
		if vars[v] {
			return v
		}
	}
	for _, w := range segments(skel) {
		switch w[0] {
		case "declare", "typeset", "local", "export", "readonly", "unset", "mapfile", "readarray", "let", "getopts", "printf":
			for _, a := range w[1:] {
				name, _, _ := strings.Cut(a, "=")
				if vars[name] {
					return name
				}
			}
		}
	}
	return ""
}

// refsVar reports whether text reads one of vars: $name or ${name...}.
func refsVar(text string, vars map[string]bool) bool {
	for _, n := range refNames(text) {
		if vars[n] {
			return true
		}
	}
	return false
}

var varRefRE = regexp.MustCompile(`\$\{?([A-Za-z_]\w*)`)

// refNames is the variable names text reads ($name, ${name...}), found in one
// pass: the cost of a lookup is the length of the text, not the number of
// variables.
func refNames(text string) []string {
	var out []string
	for _, m := range varRefRE.FindAllStringSubmatch(withoutSingles(text), -1) {
		out = append(out, m[1])
	}
	return out
}

// withoutSingles blanks the single-quoted text of s (and $'...'), outside double
// quotes: nothing in it is expanded (POSIX XCU 2.2.2), so the $NF of an awk
// program is not a variable of the shell.
func withoutSingles(s string) string {
	if !strings.Contains(s, "'") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			b.WriteString(s[i:min(i+2, len(s))])
			i++
		case '"':
			// a $( ) inside double quotes is a command of its own: its single
			// quotes are quotes there, so read it the same way
			b.WriteByte('"')
			j := i + 1
			for j < len(s) && s[j] != '"' {
				switch {
				case s[j] == '\\':
					b.WriteString(s[j:min(j+2, len(s))])
					j += 2
				case s[j] == '$' && j+1 < len(s) && s[j+1] == '(' && skipParen(s, j+1) > 0:
					k := skipParen(s, j+1)
					b.WriteString("$(" + withoutSingles(s[j+2:k-1]) + ")")
					j = k
				default:
					b.WriteByte(s[j])
					j++
				}
			}
			if j < len(s) {
				b.WriteByte('"')
			}
			i = j
		case '\'':
			j := closeSingle(s, i)
			if j < 0 {
				return b.String()
			}
			b.WriteByte(' ')
			i = max(j, i) // j is past i when found; never step back, so a wrong j cannot loop
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

// awkPrograms returns the programs of the awk commands of s: the first
// single-quoted word after an unquoted awk/gawk. A program is code, so an exit
// in it is a real exit; every other quoted string is data (POSIX XCU 2.2: text
// inside quotes is not a command).
func awkPrograms(s string) []string {
	var progs []string
	inAwk := false
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == '\'':
			j := closeSingle(s, i)
			if j < 0 {
				return progs
			}
			if inAwk && (i == 0 || s[i-1] == ' ' || s[i-1] == '\t' || s[i-1] == '\n') {
				progs = append(progs, s[i+1:j])
				inAwk = false
			}
			i = j + 1
		case c == '"':
			for i++; i < len(s) && s[i] != '"'; i++ {
				if s[i] == '\\' {
					i++
				}
			}
			i++
		case c == '\\':
			i += 2
		case c == ';' || c == '|' || c == '&' || c == '\n':
			inAwk = false
			i++
		case isWordByte(c) && (i == 0 || !isWordByte(s[i-1])):
			j := i
			for j < len(s) && isWordByte(s[j]) {
				j++
			}
			if w := s[i:j]; w == "awk" || w == "gawk" {
				inAwk = true
			}
			i = j
		default:
			i++
		}
	}
	return progs
}

func isWordByte(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

var (
	// sed commands that write (w, W) or run (e, and the e flag of s///) something
	sedWriteRE = regexp.MustCompile(`(?:^|[\s;{}'"0-9$/])[weWE]\s+[\w./]|/[gpe0-9]*[weWE](?:\s|$|;|}|'|")|(?:^|[;{'"])\s*e\s*(?:$|[;}'"])`)
	sedFlagRE  = regexp.MustCompile(`^-[A-Za-z]*i|^--in-place`)
)

// sideEffect names what a sed or awk command of a gate does besides printing:
// edit a file in place, write to a file or run a command. A gate that does it
// cannot be replaced, because the replacement would drop that work.
func sideEffect(segs []rawSeg) string {
	for _, s := range segs {
		if len(s.words) == 0 {
			continue
		}
		switch s.words[0] {
		case "sed":
			for _, a := range s.words[1:] {
				if sedFlagRE.MatchString(a) {
					return "sed " + a + " edits a file"
				}
			}
			if sedWriteRE.MatchString(s.raw) {
				return "a sed command writes or runs something"
			}
		case "awk", "gawk":
			for _, a := range s.words[1:] {
				if a == "-i" || a == "-l" || a == "-f" || strings.HasPrefix(a, "-f") && !strings.HasPrefix(a, "-F") ||
					strings.HasPrefix(a, "--include") || strings.HasPrefix(a, "--load") || strings.HasPrefix(a, "--file") {
					return "awk " + a + " loads a program or an extension"
				}
			}
		}
		// the checks above name what is known to be wrong; this one reads the
		// command in full and refuses whatever it does not understand
		if s.words[0] == "sed" || s.words[0] == "awk" || s.words[0] == "gawk" {
			cw, why := cmdWords(s)
			if why != "" {
				return "a " + s.words[0] + " the check cannot read: " + why
			}
			if _, _, _, why := filterShape(cw); why != "" {
				return why
			}
		}
	}
	return ""
}

// filters are the commands that only read their input and print: with nothing
// piped into them they read a file or the terminal, a check of its own.
var filters = map[string]bool{
	"grep": true, "egrep": true, "sed": true, "awk": true, "gawk": true,
	"cut": true, "tail": true, "head": true, "bc": true, "tr": true,
}

// foreignCheck refuses what covblocks --max 0 would drop with the gate: a test
// that reads no variable of the gate (an independent check, a bypass such as
// `|| [ -f .allow-low-coverage ]`), and a filter with no pipe in front of it
// (it reads a file, so it is a check of the file, e.g. `grep -q FAIL test.log`).
func foreignCheck(segs []rawSeg, vars map[string]bool) string {
	for _, s := range segs {
		if len(s.words) == 0 {
			continue
		}
		w := s.words[0]
		// no command of a gate may read a file through a redirection (`read s <f`,
		// `tr -d x <"f"`, `0<'f'`): the dependency would be dropped with the gate
		lws, lwhy := lwords(s.raw)
		if lwhy != "" {
			return "the gate holds a " + w + " the check cannot read (" + lwhy + "): " + strings.TrimSpace(s.raw)
		}
		for _, lw := range lws {
			if in, _ := wordRedirs(lw.src); in && !hereStrRE.MatchString(lw.src) {
				return "the gate holds a " + w + " that reads a file through a < redirection (" + lw.src + "): an independent dependency that covblocks --max 0 would drop"
			}
		}
		if w != "[[" && slices.Contains(s.words, "]]") {
			return "the gate holds a [[ ]] test cut by && or ||, so a primary of it is not checked (" + strings.TrimSpace(s.raw) + ")"
		}
		switch {
		case w == "[" || w == "[[" || w == "test":
			cw, why := cmdWords(s)
			if why != "" {
				return "the gate holds a " + w + " test the check cannot read (" + why + ")"
			}
			if why := cmpShape(cw); why != "" {
				return why
			}
			if !refsVar(s.raw, vars) && !strings.Contains(s.raw, "go tool cover") {
				return "the gate holds a test that does not read the total (" + strings.TrimSpace(s.raw) + "): an independent check or a bypass that covblocks --max 0 would drop"
			}
		case filters[w]:
			cw, why := cmdWords(s)
			if why != "" {
				return "the gate holds a " + w + " the check cannot read (" + why + "): " + strings.TrimSpace(s.raw)
			}
			files, begin, herestr, why := filterShape(cw)
			if why != "" {
				return "the gate holds a " + w + " that is not a filter the check fully understands: " + why + " (" + strings.TrimSpace(s.raw) + ")"
			}
			// a file operand wins over the pipe: `echo | grep -q FAIL test.log`
			// checks test.log
			if files > 0 {
				return "the gate holds a " + w + " that reads a file, not the total (" + strings.TrimSpace(s.raw) + "): an independent check that covblocks --max 0 would drop"
			}
			if begin {
				continue // BEGIN blocks only: reads no input at all
			}
			if !s.piped && !herestr && !strings.Contains(s.raw, "go tool cover") {
				return "the gate holds a " + w + " that reads a file, not the total (" + strings.TrimSpace(s.raw) + "): an independent check that covblocks --max 0 would drop"
			}
		}
	}
	return ""
}

// gatePlan is where a gate sits in its script and what replaces it.
type gatePlan struct {
	first   int   // script line that takes the covblocks command
	lines   []int // every script line of the gate, first included, ascending
	profile string
}

// planGate decides whether the gate of script (the lines flagged by
// coverTotalLines) can be replaced, and with what. earlier is the text of the
// steps before it in its job. A non-empty reason refuses.
func planGate(script string, flagged []int, earlier string) (gatePlan, string) {
	code := codeLines(script)
	stepSegs, deep := rawSegmentsBounded(strings.Join(code, "\n"))
	if deep {
		return gatePlan{}, "the step nests commands more than " + strconv.Itoa(maxNest) + " levels deep, past what the rewrite reads"
	}
	// cd (or pushd) moves the step like a working-directory: the profile the
	// gate reads may then be another file than the one go test wrote (named for
	// its message; the allow-list at the end refuses every other spelling)
	for _, s := range stepSegs {
		if len(s.words) > 0 && (s.words[0] == "cd" || s.words[0] == "pushd") {
			return gatePlan{}, "the step changes directory (" + s.words[0] + "), so the profile may be read from another directory than the gate's"
		}
	}
	units := logicalUnits(code)
	for _, u := range units {
		if loopRE.MatchString(u.skel) {
			return gatePlan{}, "the step holds a loop or a case (for, while, until, case, select): a gate inside one cannot be cut out by lines"
		}
	}
	unitOf := make([]int, len(code))
	for ui, u := range units {
		for l := u.start; l <= u.end; l++ {
			unitOf[l] = ui
		}
	}
	gate := map[int]bool{}
	vars := map[string]bool{}
	join := func(ui int) {
		gate[ui] = true
		for _, v := range assignedVars(units[ui].skel) {
			vars[v] = true
		}
	}
	for _, l := range flagged {
		// a bare `go tool cover -func=PROFILE` that only prints the table is not
		// part of the gate: it stays, as it was
		if !displayOnly(units[unitOf[l]]) {
			join(unitOf[l])
		}
	}
	if len(gate) == 0 {
		return gatePlan{}, "its go tool cover -func lines only print the table, and what reads the total is not tied to them"
	}
	// the units that read what the gate computed are the gate's: the pick of the
	// total and the comparison with 100
	// the candidates and the names they read are computed once; each pass then
	// costs a map lookup per name, so a long script is not scanned per variable
	readers := map[string][]int{} // variable -> candidate units that read it
	for ui, u := range units {
		if !gate[ui] && (coverTotalRE.MatchString(u.text) || (coverCmpRE.MatchString(u.text) && !strings.Contains(u.text, "covblocks"))) {
			for _, n := range refNames(u.text) {
				readers[n] = append(readers[n], ui)
			}
		}
	}
	// a worklist over the variables: each variable is expanded once, so the
	// work is linear in the size of the script
	var queue []string
	for v := range vars {
		queue = append(queue, v)
	}
	for len(queue) > 0 {
		v := queue[0]
		queue = queue[1:]
		for _, ui := range readers[v] {
			if gate[ui] {
				continue
			}
			join(ui)
			queue = append(queue, assignedVars(units[ui].skel)...)
		}
	}
	// an if whose condition is in the gate takes its body, up to its fi
	// one pass: depth is the number of ifs still open that a gate unit began, so
	// each unit is read once (an if nested in the body ends inside its parent's
	// fi and adds nothing, where re-scanning from every gate unit was quadratic)
	depth := 0
	for ui := range units {
		d := ifDepth(units[ui].skel)
		if depth > 0 {
			gate[ui] = true
			for _, v := range assignedVars(units[ui].skel) {
				vars[v] = true
			}
			depth += d
		} else if gate[ui] && d > 0 {
			depth = d
		}
	}
	if depth > 0 {
		return gatePlan{}, "an if of the gate has no fi"
	}
	var uis []int
	for ui := range gate {
		uis = append(uis, ui)
	}
	sort.Ints(uis)
	inGate := make([]bool, len(code))
	var lines []int
	var gtext, gskel strings.Builder
	for _, ui := range uis {
		for l := units[ui].start; l <= units[ui].end; l++ {
			inGate[l] = true
			lines = append(lines, l)
		}
		gtext.WriteString(units[ui].text + "\n")
		gskel.WriteString(units[ui].skel + "\n")
	}
	first := len(code)
	for _, l := range lines {
		first = min(first, l)
	}
	gt, gs := gtext.String(), gskel.String()

	// 1, 2: the profile
	prior := earlier + "\n" + strings.Join(code[:first], "\n")
	var profiles []string
	for _, m := range profileRE.FindAllStringSubmatch(prior, -1) {
		if !slices.Contains(profiles, m[1]) {
			profiles = append(profiles, m[1])
		}
	}
	switch len(profiles) {
	case 0:
		return gatePlan{}, "no go test -coverprofile before the gate in its job, so the profile it reads is unknown"
	case 1:
	default:
		return gatePlan{}, "more than one coverprofile is written before the gate (" + strings.Join(profiles, ", ") + "), so which one it reads is unknown"
	}
	profile := profiles[0]
	if !plainPathRE.MatchString(profile) {
		return gatePlan{}, "the coverprofile " + profile + " is not a plain path"
	}
	for _, l := range flagged {
		if m := funcFileRE.FindStringSubmatch(code[l]); m != nil && m[1] != profile {
			return gatePlan{}, "go tool cover -func reads " + m[1] + ", not the profile " + profile
		}
	}

	// 3: the threshold
	hundred := false
	bcBool := bcRE.MatchString(gt)
	for _, m := range cmpNumRE.FindAllStringSubmatch(gt, -1) {
		v, err := strconv.ParseFloat(m[2], 64)
		if bcBool && (v == 0 || v == 1) && err == nil {
			// `[ "$(echo "$t < 100" | bc)" -eq 1 ]`: bc answers 0 or 1
			continue
		}
		if err != nil || v != 100 {
			return gatePlan{}, "its threshold is " + m[2] + ", not 100: covblocks --max 0 would be stricter"
		}
		hundred = true
	}
	if strings.ContainsAny(gt, "[") || strings.Contains(gt, "test ") {
		for _, m := range eqNumRE.FindAllStringSubmatch(gt, -1) {
			v, err := strconv.ParseFloat(m[1], 64)
			if err != nil || v != 100 {
				return gatePlan{}, "its threshold is " + m[1] + ", not 100: covblocks --max 0 would be stricter"
			}
			hundred = true
		}
	}
	if !hundred && coverCmpRE.MatchString(gt) {
		hundred = true
	}
	if !hundred {
		if cmpVarRE.MatchString(gt) {
			return gatePlan{}, "its threshold is a variable, not 100"
		}
		return gatePlan{}, "it compares nothing with 100, so it is not a 100% gate"
	}

	// 6: a ${{ }} expression
	if strings.Contains(gt, "${{") {
		return gatePlan{}, "its lines hold a ${{ }} expression, which the rewrite cannot keep in step"
	}

	// 5: the total is displayed or written elsewhere
	if displayRE.MatchString(gt) {
		return gatePlan{}, "the total is also written to GITHUB_STEP_SUMMARY/OUTPUT/ENV or a badge"
	}
	for _, w := range segments(gs) {
		if w[0] == "tee" {
			return gatePlan{}, "the total is also displayed (tee), and the rewrite would drop that"
		}
	}
	// only a descriptor copy (2>&1) is no write: &>file is one
	for _, m := range redirectRE.FindAllStringSubmatch(fdDupRE.ReplaceAllString(gs, ""), -1) {
		if m[1] != "/dev/null" {
			return gatePlan{}, "the total is also written to " + m[1]
		}
	}

	// 4: the lines hold only the gate
	for _, w := range segments(gs) {
		if w[0] == "go" && len(w) >= 3 && w[1] == "tool" && w[2] == "cover" {
			funcSeen := false
			for _, a := range w[3:] {
				switch {
				case a == "-func" || strings.HasPrefix(a, "-func="):
					funcSeen = true
				case strings.HasPrefix(a, "-"):
					return gatePlan{}, "the gate shares its lines with unrelated work (go tool cover " + a + ")"
				}
			}
			if !funcSeen {
				return gatePlan{}, "the gate shares its lines with unrelated work (go tool cover without -func)"
			}
			continue
		}
		if !coverVocabulary[w[0]] {
			return gatePlan{}, "the gate shares its lines with unrelated work (" + w[0] + ")"
		}
	}
	if heredocRE.MatchString(gt) {
		return gatePlan{}, "the gate holds a heredoc"
	}
	// the gate lines alone can nest deeper than the whole step: the bound holds
	// for them as well, and a parse cut short must not be judged
	rawSegs, gateDeep, unbalanced := rawSegmentsChecked(gt)
	if gateDeep {
		return gatePlan{}, "the gate lines nest more than " + strconv.Itoa(maxNest) + " levels deep, past what the rewrite reads"
	}
	// a group opened by the gate and closed outside it (or the reverse) would
	// leave a lone ) or } behind once the gate lines are replaced (XCU 2.9.4:
	// a ( ) or { } group is one compound command)
	if unbalanced {
		return gatePlan{}, "the gate opens or closes a ( ) or { } group that the rest of the step closes or opens, and replacing its lines would leave a stray bracket"
	}
	if why := sideEffect(rawSegs); why != "" {
		if strings.HasPrefix(why, "an awk ") {
			return gatePlan{}, why // names the program and the accepted shapes alone
		}
		return gatePlan{}, "the gate shares its lines with unrelated work (" + why + ")"
	}
	if why := foreignCheck(rawSegs, vars); why != "" {
		return gatePlan{}, why
	}
	// a variable the gate reads but does not set is a switch from outside (a
	// bypass such as ALLOW_LOW_COVERAGE): covblocks --max 0 has none, and
	// dropping it silently would change who can merge
	for _, n := range refNames(gt) {
		if !vars[n] {
			return gatePlan{}, "the gate reads $" + n + ", which it does not set: a bypass or switch that covblocks --max 0 would drop"
		}
	}

	// 7: the gate must fail the step. covblocks --max 0 always does, so a check
	// that only warns (no non-zero exit, `|| true`, `|| echo`) would become a
	// blocking one, which is a change of the repository's policy
	// read from the skeleton, where quoted text is gone: an `exit 1` inside a
	// message is not an exit (quoting is XCU 2.2; a reserved word is recognised only unquoted, XCU 2.4)
	// (an awk program is code in quotes: its exit counts)
	// each command is judged as a command (rawSegments), not by the words in the
	// text: an `exit 1` in an echo is not an exit
	// stepFails assumes the step runs with errexit and in the foreground: a step
	// that turns errexit off, or a gate command sent to the background, does not
	// stop on the gate's failure now, and covblocks --max 0 would
	// (a gate that exits explicitly still stops it: only a bare test relies on errexit)
	errexit := true
	for _, s := range stepSegs {
		if len(s.words) > 1 && s.words[0] == "set" && (slices.ContainsFunc(s.words[1:], setPlusE.MatchString) || slices.Contains(s.words[1:], "errexit") && slices.Contains(s.words[1:], "+o")) {
			errexit = false
		}
	}
	for _, s := range rawSegs {
		if s.after == "&" {
			return gatePlan{}, "the gate runs a command in the background, so its failure does not stop the step and covblocks --max 0 would make it blocking"
		}
	}
	fails, swallowed := stepFails(rawSegs, errexit)
	if !fails && !errexit {
		return gatePlan{}, "the step runs set +e, so a failure of the gate does not stop it and covblocks --max 0 would make it blocking"
	}
	if !fails {
		return gatePlan{}, "nothing in it exits non-zero, so it only warns and covblocks --max 0 would make it blocking"
	}
	if swallowed != "" {
		return gatePlan{}, "its failure is swallowed (|| " + swallowed + "), so it only warns and covblocks --max 0 would make it blocking"
	}

	// 5, again: a line outside the gate that reads what the gate computed
	for l, c := range code {
		if !inGate[l] && refsVar(c, vars) {
			return gatePlan{}, "line " + strconv.Itoa(l+1) + " of the step reads a variable the gate sets, so the total is used elsewhere"
		}
	}
	// a write to a variable the gate sets, from outside it (`|| t=100.0%`, read t,
	// declare t=...), overrides the total the gate judges: covblocks --max 0 has no
	// such switch, and the old gate would pass where the new one fails
	for _, u := range units {
		if gate[unitOf[u.start]] {
			continue
		}
		if v := writesVar(u.skel, vars); v != "" {
			return gatePlan{}, "line " + strconv.Itoa(u.start+1) + " of the step assigns $" + v + ", a variable the gate sets, so the total can be overridden from outside"
		}
	}
	// the result must still be one well-formed script: the gate's lines may not
	// open or close an if, and what stays may not be left unbalanced (the
	// rewrite cuts by lines and nothing parses the result with bash -n)
	if ifDepth(gs) != 0 {
		return gatePlan{}, "the gate opens or closes an if that the rest of the step closes or opens, and replacing its lines would leave the step unparseable"
	}
	var rest strings.Builder
	depthIf := 0
	for _, u := range units {
		if gate[unitOf[u.start]] {
			continue
		}
		if depthIf += ifDepth(u.skel); depthIf < 0 {
			return gatePlan{}, "an fi of the step closes an if that the gate's lines open, and replacing them would leave the step unparseable"
		}
		rest.WriteString(u.text + "\n")
	}
	if _, restDeep, restUnbalanced := rawSegmentsChecked(rest.String()); depthIf != 0 || restDeep || restUnbalanced {
		return gatePlan{}, "what stays of the step after the gate's lines are cut out is not balanced (if/fi, ( ) or { }), so the rewrite would leave it unparseable"
	}
	// an awk exit counts only where its status is the step's, and only on the total
	if why := gateWholeStep(stepSegs); why != "" {
		return gatePlan{}, why
	}
	// last, and by default: every command word and construct of the WHOLE step
	// must be on the allow-list, so a command nobody thought of is refused here
	// even when no analysis above named it
	if why := stepHazard(code); why != "" {
		return gatePlan{}, why
	}
	return gatePlan{first: first, lines: lines, profile: profile}, ""
}

// coverEdit is one rewritten step: file lines to delete and the line that takes
// the first gate line's place.
type coverEdit struct {
	file    string
	flines  []int // 0-based file lines of the gate
	first   int   // 0-based file line that is replaced
	repl    string
	inline  bool   // the command is the value of `run: cmd` on one line
	path    [2]int // job index, step index in the job (for the check after)
	want    string // the script the step must hold afterwards
	oneLine int    // 1-based line, for messages
}

// fixCoverGates rewrites the cover-total gates of the workflows under dir and
// makes tools/covblocks. It returns the paths it wrote, the "pinned" lines of
// the side module, and the number of gates rewritten.
func fixCoverGates(out io.Writer, dir, module string, goRun goRunner) (changed, pinned []string, n int, err error) {
	wfs, _ := filepath.Glob(filepath.Join(dir, ".github", "workflows", "*.y*ml"))
	sort.Strings(wfs)
	srcs := map[string][]byte{}
	edits := map[string][]coverEdit{}
	for _, f := range wfs {
		src, err := readBounded(f)
		if err != nil {
			return nil, nil, 0, err
		}
		srcs[f] = src
		es, err := findCoverEdits(out, f, src)
		if err != nil {
			return nil, nil, 0, err
		}
		if len(es) > 0 {
			edits[f] = es
		}
	}
	if len(edits) == 0 {
		return nil, nil, 0, nil
	}
	exists, why, err := covblocksModule(dir)
	if err != nil {
		return nil, nil, 0, err
	}
	if why != "" {
		for _, f := range wfs {
			for _, e := range edits[f] {
				fmt.Fprintf(out, "%s:%d not rewritten: %s\n", filepath.Base(f), e.oneLine, why)
			}
		}
		return nil, nil, 0, nil
	}
	// the rewritten files first, in memory: one that does not parse as the
	// expected workflow is left alone and gets no module
	nexts := map[string][]byte{}
	for _, f := range wfs {
		es := edits[f]
		if len(es) == 0 {
			continue
		}
		next, why := applyCover(srcs[f], es)
		if why != "" {
			fmt.Fprintf(out, "%s:%d not rewritten: %s\n", filepath.Base(f), es[0].oneLine, why)
			continue
		}
		nexts[f] = next
	}
	if len(nexts) == 0 {
		return nil, nil, 0, nil
	}
	if !exists {
		mods := []sideModule{{name: "covblocks", ver: covblocksQuery, pkgs: []string{covblocksPkg}}}
		changed, pinned, err = buildModules(out, dir, module, goRun, mods)
		if err != nil {
			return nil, nil, 0, err
		}
	}
	for _, f := range wfs {
		if _, ok := nexts[f]; !ok {
			continue
		}
		if err := plainFile(f); err != nil {
			return nil, nil, 0, err
		}
		if err := insideRepo(dir, f); err != nil {
			return nil, nil, 0, err
		}
		cur, err := os.ReadFile(f)
		if err != nil {
			return nil, nil, 0, err
		}
		if !bytes.Equal(cur, srcs[f]) {
			return nil, nil, 0, fmt.Errorf("refusing to write %s: it changed while the side module was built; run wfaudit --fix again", f)
		}
	}
	for _, f := range wfs {
		next, ok := nexts[f]
		if !ok {
			continue
		}
		if err := writeAtomic(f, next); err != nil {
			return nil, nil, 0, err
		}
		rel, _ := filepath.Rel(dir, f)
		changed = append(changed, filepath.ToSlash(rel))
		n += len(edits[f])
		fmt.Fprintf(out, "rewrote %d cover-total gate(s) in %s\n", len(edits[f]), rel)
	}
	return changed, pinned, n, nil
}

// covblocksModule says whether tools/covblocks already holds a go.mod with the
// covblocks tool (exists), or why it cannot be used.
func covblocksModule(dir string) (exists bool, why string, err error) {
	mdir := filepath.Join(dir, "tools", "covblocks")
	gm := filepath.Join(mdir, "go.mod")
	if _, serr := os.Lstat(gm); serr != nil {
		if _, derr := os.Lstat(mdir); derr == nil {
			if err := sideModuleFiles(mdir); err != nil {
				return false, "", err
			}
		}
		return false, "", nil
	}
	if err := insideRepo(dir, mdir); err != nil {
		return false, "", err
	}
	if err := plainFile(gm); err != nil {
		return false, "", err
	}
	data, err := readBounded(gm)
	if err != nil {
		return false, "", err
	}
	f, perr := modfile.Parse("go.mod", data, nil) // ParseLax drops tool directives
	if perr != nil || f == nil {
		return false, "tools/covblocks/go.mod does not parse", nil
	}
	for _, t := range f.Tool {
		if t.Path == covblocksPkg {
			return true, "", nil
		}
	}
	return false, "tools/covblocks exists and has no tool directive for " + covblocksPkg, nil
}

// findCoverEdits plans the rewrite of every cover-total gate of one workflow
// and prints a refusal for each one it leaves.
func findCoverEdits(out io.Writer, f string, src []byte) ([]coverEdit, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(src, &doc); err != nil {
		return nil, fmt.Errorf("%s: %w", f, err)
	}
	if len(doc.Content) == 0 {
		return nil, nil
	}
	flines := strings.Split(string(src), "\n")
	base := filepath.Base(f)
	_, jobs := get(doc.Content[0], "jobs")
	if jobs == nil || jobs.Kind != yaml.MappingNode {
		return nil, nil
	}
	var edits []coverEdit
	for ji := 1; ji < len(jobs.Content); ji += 2 {
		job := jobs.Content[ji]
		_, steps := get(job, "steps")
		if steps == nil || steps.Kind != yaml.SequenceNode {
			continue
		}
		jobWhy := jobRefusal(doc.Content[0], job)
		if jobWhy == "" && hasWorkingDirectory(doc.Content[0], job) {
			jobWhy = "its job sets a working-directory, so the profile may be read from another directory than the gate's: where it is missing the old gate exits 0 (go tool cover fails, awk reads nothing) and covblocks --max 0 would turn the step red"
		}
		var ts *treeScan
		for si, st := range steps.Content {
			_, run := get(st, "run")
			if run == nil || run.Kind != yaml.ScalarNode {
				continue
			}
			flagged := coverTotalLines(run.Value)
			if len(flagged) == 0 {
				continue
			}
			rb := runBase(run) - 1
			line := rb + flagged[0] + 1
			refuse := func(why string) {
				fmt.Fprintf(out, "%s:%d not rewritten: %s\n", base, line, why)
			}
			if jobWhy != "" {
				refuse(jobWhy)
				continue
			}
			if ts == nil {
				ts = newTreeScan(steps.Content)
			}
			if why := ts.refusal(si, run.Value, flagged[0]); why != "" {
				refuse(why)
				continue
			}
			if run.Style&yaml.FoldedStyle != 0 || run.Style&(yaml.DoubleQuotedStyle|yaml.SingleQuotedStyle) != 0 {
				refuse("its run: is a folded or quoted scalar, whose lines are not the file's lines")
				continue
			}
			if job.Anchor != "" || steps.Anchor != "" || st.Anchor != "" || run.Anchor != "" {
				refuse("its step is a YAML anchor, shared with another place")
				continue
			}
			var earlier []string
			for _, p := range steps.Content[:si] {
				if _, r := get(p, "run"); r != nil && r.Kind == yaml.ScalarNode {
					earlier = append(earlier, r.Value)
				}
			}
			plan, why := planGate(run.Value, flagged, strings.Join(earlier, "\n"))
			if why != "" {
				refuse(why)
				continue
			}
			e, why := placeGate(f, flines, run, plan)
			if why != "" {
				refuse(why)
				continue
			}
			e.path = [2]int{ji, si}
			e.oneLine = line
			edits = append(edits, e)
		}
	}
	return edits, nil
}

// placeGate maps the plan's script lines onto the file's and checks that they
// are the same text.
func placeGate(f string, flines []string, run *yaml.Node, plan gatePlan) (coverEdit, string) {
	rb := runBase(run) - 1
	script := strings.Split(run.Value, "\n")
	e := coverEdit{file: f}
	for _, l := range plan.lines {
		at := rb + l
		fl, sl := strings.TrimSpace(flines[min(max(at, 0), len(flines)-1)]), strings.TrimSpace(script[l])
		same := fl == sl
		if run.Style&yaml.LiteralStyle == 0 {
			same = strings.HasSuffix(fl, sl)
		}
		if at < 0 || at >= len(flines) || !same {
			return coverEdit{}, "its run: lines are not the file's lines (an indentation or scalar style it cannot map)"
		}
		e.flines = append(e.flines, at)
	}
	e.first = rb + plan.first
	cmd := covblocksCommand(plan.profile)
	fl := flines[e.first]
	if run.Style&yaml.LiteralStyle == 0 {
		// `run: cmd` on one line: the gate is the whole value
		if len(script) != 1 || len(plan.lines) != 1 {
			return coverEdit{}, "its run: is a multi-line plain scalar"
		}
		i := strings.LastIndex(fl, run.Value)
		if i < 0 {
			return coverEdit{}, "its run: value is not on one line of the file"
		}
		e.inline = true
		e.repl = fl[:i] + cmd
	} else {
		ind := fl[:len(fl)-len(strings.TrimLeft(fl, " \t"))]
		e.repl = ind + cmd
	}
	if strings.HasSuffix(fl, "\r") {
		e.repl += "\r"
	}
	// the script the step must hold once written
	var want []string
	del := map[int]bool{}
	for _, l := range plan.lines {
		del[l] = true
	}
	for l, s := range script {
		switch {
		case l == plan.first:
			want = append(want, cmd)
		case del[l]:
		default:
			want = append(want, s)
		}
	}
	e.want = strings.TrimRight(strings.Join(want, "\n"), "\n")
	return e, ""
}

// applyCover is applyCoverEdits, a seam: its refusals come from states a
// real workflow cannot reach, so a test replaces it to make every gate refused.
var applyCover = applyCoverEdits

// applyCoverEdits writes the edits into src and checks the result: it parses,
// and every rewritten step holds exactly the script that was planned.
func applyCoverEdits(src []byte, es []coverEdit) ([]byte, string) {
	lines := strings.Split(string(src), "\n")
	drop := map[int]bool{}
	repl := map[int]string{}
	for _, e := range es {
		for _, l := range e.flines {
			if drop[l] {
				return nil, "two gates share a line"
			}
			drop[l] = true
		}
		repl[e.first] = e.repl
	}
	var outl []string
	for i, l := range lines {
		if r, ok := repl[i]; ok {
			outl = append(outl, r)
			continue
		}
		if drop[i] {
			continue
		}
		outl = append(outl, l)
	}
	next := []byte(strings.Join(outl, "\n"))
	var doc yaml.Node
	if err := yaml.Unmarshal(next, &doc); err != nil {
		return nil, "the rewrite does not parse as YAML (" + err.Error() + ")"
	}
	_, jobs := get(doc.Content[0], "jobs")
	for _, e := range es {
		if jobs == nil || e.path[0] >= len(jobs.Content) {
			return nil, "the rewrite changed the shape of the workflow"
		}
		_, steps := get(jobs.Content[e.path[0]], "steps")
		if steps == nil || e.path[1] >= len(steps.Content) {
			return nil, "the rewrite changed the shape of the workflow"
		}
		_, run := get(steps.Content[e.path[1]], "run")
		if run == nil || strings.TrimRight(run.Value, "\n") != e.want {
			return nil, "the rewritten step does not read back as planned"
		}
	}
	return next, ""
}
