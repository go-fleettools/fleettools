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
	subst  bool     // it runs inside a $( ) or backticks: its exit status is the substitution's, not the step's
	sets   []string // the names its leading assignments set (NAME=value before the command word)
}

// rawSegments splits s into its simple commands, the commands nested in $( ),
// backticks and ( ) included, in one pass.
func rawSegments(s string) []rawSeg {
	segs, _ := rawSegmentsBounded(s)
	return segs
}

// maxNest bounds how deep $( ), backticks and ( ) may nest. Every level keeps
// its own copy of the text it holds, so the cost of a nest of depth d over n
// bytes is d*n: a hand-written script nests a few levels, and 64 costs 64 times
// the text, where unbounded it was quadratic (10 KB of "$(" allocated 27 MB,
// 40 KB 419 MB).
const maxNest = 64

// rawSegmentsBounded is rawSegments with the nesting bound: deep reports that s
// nests past maxNest, and then the segments are incomplete and must not be
// judged: the caller refuses.
func rawSegmentsBounded(s string) (segs []rawSeg, deep bool) {
	segs, deep, _ = rawSegmentsChecked(s)
	return segs, deep
}

// rawSegmentsChecked is rawSegmentsBounded that also reports unbalanced: s
// closes a ( ) or { } group it did not open, or leaves one open (XCU 2.9.4: a
// group is one compound command, so text that splits one cannot be cut out
// line by line). It is only meaningful when deep is false.
func rawSegmentsChecked(s string) (segs []rawSeg, deep, unbalanced bool) {
	p := &segParser{s: s}
	p.parse(0, "", false)
	return p.out, p.deep, p.unbalanced || p.brace != 0
}

type segParser struct {
	s          string
	i          int
	out        []rawSeg
	depth      int
	deep       bool // the nesting passed maxNest: the parse stopped
	sub        int  // $( ) and backtick levels the cursor is inside
	brace      int  // { opened and not yet closed
	unbalanced bool // a ) or } without its opener, or a ( or $( never closed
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
	if p.depth >= maxNest {
		p.deep = true
		p.i = len(p.s)
		return ""
	}
	p.depth++
	defer func() { p.depth-- }()
	start := p.i
	var raw, wb strings.Builder
	emit := func(after string) {
		text := strings.TrimSpace(raw.String())
		if text != "" {
			w := strings.Fields(wb.String())
			cond, grp := false, group
			var sets []string
			for len(w) > 0 && (shellKeywords[w[0]] || assignWord.MatchString(w[0])) {
				if k := strings.IndexByte(w[0], '='); k > 0 && !shellKeywords[w[0]] {
					sets = append(sets, w[0][:k])
				}
				switch w[0] {
				case "if", "elif", "while", "until", "!":
					cond = true
				case "{":
					grp = true
					p.brace++
				case "}":
					if p.brace--; p.brace < 0 {
						p.brace = 0
						p.unbalanced = true
					}
				}
				w = w[1:]
			}
			p.out = append(p.out, rawSeg{words: w, raw: text, piped: before == "|", before: before, after: after, cond: cond, group: grp, subst: p.sub > 0, sets: sets})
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
			p.unbalanced = true // a ) that closes nothing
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
	if closer == ')' {
		p.unbalanced = true // the text ended before the )
	}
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
		p.sub++
		raw.WriteString(p.parse(')', "", false))
		p.sub--
		raw.WriteByte(')')
	case strings.HasPrefix(rest, "`"):
		end := len(p.s)
		if j := strings.IndexByte(rest[1:], '`'); j >= 0 {
			end = p.i + 1 + j
		}
		inner := p.s[p.i+1 : end]
		raw.WriteString(p.s[p.i:min(end+1, len(p.s))])
		sub := &segParser{s: inner, depth: p.depth, sub: p.sub + 1}
		sub.parse(0, "", false)
		p.out = append(p.out, sub.out...)
		if sub.deep {
			p.deep = true
		}
		if sub.unbalanced || sub.brace != 0 {
			p.unbalanced = true
		}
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
