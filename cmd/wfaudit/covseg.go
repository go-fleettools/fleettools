package main

import "strings"

// rawSeg is one simple command of a script, with what surrounds it. The checks
// of the cover-gate rewrite need more than the skeleton gives: whether a command
// is on the right of a pipe (it then reads the pipe, not a file), whether it is
// the condition of an if, and what follows it (a failure inside an && or ||
// list does not stop a step that runs with errexit).
type rawSeg struct {
	words  []string // the command's words, quoted and nested text read as Q, leading keywords and assignments dropped
	raw    string   // the text as written, nested commands included
	piped  bool     // it reads the output of the command before it (a single |)
	before string   // what joined it to the previous command: "", ";", "&&", "||" or "|"
	after  string   // what joins it to the next: "", ";", "&&", "||", "|" or "&"
	cond   bool     // the condition of an if, elif, while or until, or negated with !
	group  bool     // it opens a { } or ( ) group, which the caller reads as a whole
}

// rawSegments splits s into its simple commands, the commands nested in $( ),
// backticks and ( ) included, in one pass.
func rawSegments(s string) []rawSeg {
	p := &segParser{s: s}
	p.parse(0, "", false)
	return p.out
}

type segParser struct {
	s   string
	i   int
	out []rawSeg
}

// closeSingle is the index of the quote that closes the single quote opened at
// s[i], or -1. After a $ it is $'...', where a backslash escape (\') never
// closes it (POSIX XCU 2.2.4).
func closeSingle(s string, i int) int {
	if i > 0 && s[i-1] == '$' {
		for j := i + 1; j < len(s); j++ {
			switch s[j] {
			case '\\':
				j++
			case '\'':
				return j
			}
		}
		return -1
	}
	if j := strings.IndexByte(s[i+1:], '\''); j >= 0 {
		return i + 1 + j
	}
	return -1
}

// parse reads commands until the closer (0: the end of the text) and returns the
// text it read, closer excluded. before is what joins its first command to the
// one before; group marks that command as opening a group.
func (p *segParser) parse(closer byte, before string, group bool) string {
	start := p.i
	var raw, wb strings.Builder
	emit := func(after string) {
		text := strings.TrimSpace(raw.String())
		if text != "" {
			w := strings.Fields(wb.String())
			cond, grp := false, group
			for len(w) > 0 && (shellKeywords[w[0]] || assignWord.MatchString(w[0])) {
				switch w[0] {
				case "if", "elif", "while", "until", "!":
					cond = true
				case "{":
					grp = true
				}
				w = w[1:]
			}
			p.out = append(p.out, rawSeg{words: w, raw: text, piped: before == "|", before: before, after: after, cond: cond, group: grp})
			group = false
		}
		raw.Reset()
		wb.Reset()
		if text != "" || after != ";" {
			before = after
		}
		if before == "&" || before == "" {
			before = ";"
		}
	}
	for p.i < len(p.s) {
		c := p.s[p.i]
		switch {
		case c == '\\':
			n := min(p.i+2, len(p.s))
			raw.WriteString(p.s[p.i:n])
			wb.WriteByte(' ')
			p.i = n
		case c == '\'':
			j := closeSingle(p.s, p.i)
			if j < 0 {
				j = len(p.s) - 1
			}
			raw.WriteString(p.s[p.i : j+1])
			wb.WriteByte('Q')
			p.i = j + 1
		case c == '"':
			raw.WriteByte('"')
			p.i++
			p.dquote(&raw)
			wb.WriteByte('Q')
		case p.nested(&raw):
			wb.WriteByte('Q')
		case c == '(':
			emit(";")
			p.i++
			p.parse(')', before, true)
		case c == ')':
			p.i++
			if closer == ')' {
				emit("")
				return p.s[start : p.i-1]
			}
			emit(";")
		case c == ';' || c == '\n':
			p.i++
			emit(";")
		case c == '&' && strings.HasPrefix(p.s[p.i:], "&&"):
			p.i += 2
			emit("&&")
		case c == '&' && (p.i > 0 && (p.s[p.i-1] == '>' || p.s[p.i-1] == '<') || strings.HasPrefix(p.s[p.i:], "&>")):
			// >&2, <&3 and &>file are redirections, not a command ending
			raw.WriteByte(c)
			wb.WriteByte(c)
			p.i++
		case c == '&':
			p.i++
			emit("&")
		case c == '|' && strings.HasPrefix(p.s[p.i:], "||"):
			p.i += 2
			emit("||")
		case c == '|':
			p.i++
			emit("|")
		default:
			raw.WriteByte(c)
			wb.WriteByte(c)
			p.i++
		}
	}
	emit("")
	return p.s[start:]
}

// nested reads a $( ), a backtick pair or a ${ } at the cursor, adds its text to
// raw and its commands to the output, and reports whether there was one.
func (p *segParser) nested(raw *strings.Builder) bool {
	rest := p.s[p.i:]
	switch {
	case strings.HasPrefix(rest, "$("):
		p.i += 2
		raw.WriteString("$(")
		raw.WriteString(p.parse(')', "", false))
		raw.WriteByte(')')
	case strings.HasPrefix(rest, "`"):
		end := len(p.s)
		if j := strings.IndexByte(rest[1:], '`'); j >= 0 {
			end = p.i + 1 + j
		}
		inner := p.s[p.i+1 : end]
		raw.WriteString(p.s[p.i:min(end+1, len(p.s))])
		sub := &segParser{s: inner}
		sub.parse(0, "", false)
		p.out = append(p.out, sub.out...)
		p.i = min(end+1, len(p.s))
	case strings.HasPrefix(rest, "${{"), strings.HasPrefix(rest, "${"):
		term := "}"
		if strings.HasPrefix(rest, "${{") {
			term = "}}"
		}
		end := len(p.s)
		if j := strings.Index(rest, term); j >= 0 {
			end = p.i + j + len(term)
		}
		raw.WriteString(p.s[p.i:end])
		p.i = end
	default:
		return false
	}
	return true
}

// dquote reads the inside of a double quote, up to and including the closing
// quote, keeping the commands of the expansions in it.
func (p *segParser) dquote(raw *strings.Builder) {
	for p.i < len(p.s) {
		c := p.s[p.i]
		switch {
		case c == '\\':
			n := min(p.i+2, len(p.s))
			raw.WriteString(p.s[p.i:n])
			p.i = n
		case c == '"':
			raw.WriteByte('"')
			p.i++
			return
		case p.nested(raw):
		default:
			raw.WriteByte(c)
			p.i++
		}
	}
}
