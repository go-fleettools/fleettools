package main

import (
	"strings"
	"unicode/utf8"
)

// cLang is what one C-family language adds to the base rules (// and /* */, a
// "…" string on one line). Each flag is read from the language's lexical
// grammar:
//
//	Go          raw strings `…` span lines, have no escapes
//	            (https://go.dev/ref/spec#String_literals)
//	JavaScript  '…' and "…" strings, `…` template literals spanning lines, and
//	            regular expression literals /…/ in which a quote is a plain
//	            character (https://tc39.es/ecma262/#sec-literals-string-literals,
//	            https://tc39.es/ecma262/#sec-literals-regular-expression-literals)
//	Rust        r"…" and r#"…"# raw strings spanning lines, block comments that
//	            nest (https://doc.rust-lang.org/reference/tokens.html#raw-string-literals,
//	            https://doc.rust-lang.org/reference/comments.html)
//	Swift, Kotlin  block comments that nest, """…""" strings spanning lines
//	Java        """…""" text blocks spanning lines
type cLang struct {
	goRaw    bool
	template bool
	sq       bool
	nested   bool
	rustRaw  bool
	triple   bool
	regex    bool
}

var cLangs = map[string]cLang{
	"c":      {goRaw: true},
	"java":   {triple: true},
	"js":     {template: true, sq: true, regex: true},
	"rust":   {nested: true, rustRaw: true},
	"swift":  {nested: true, triple: true},
	"kotlin": {nested: true, triple: true},
}

// indexEnd is the index of the first d in s, skipping a backslash and the byte
// after it when esc, or -1.
func indexEnd(s, d string, esc bool) int {
	if !esc {
		return strings.Index(s, d)
	}
	for j := 0; j < len(s); j++ {
		if s[j] == '\\' {
			j++
		} else if strings.HasPrefix(s[j:], d) {
			return j
		}
	}
	return -1
}

// rustRawOpen reads the opening of a Rust raw string at l[i] (r"  r#"  br#"):
// the number of # and the index just past the opening quote.
func rustRawOpen(l string, i int) (hashes, next int, ok bool) {
	j := i
	if l[j] == 'b' {
		j++
	}
	if j >= len(l) || l[j] != 'r' {
		return 0, 0, false
	}
	for j++; j < len(l) && l[j] == '#'; j++ {
		hashes++
	}
	if j >= len(l) || l[j] != '"' {
		return 0, 0, false
	}
	return hashes, j + 1, true
}

// charLit returns the index past a character literal at l[i], when it is one:
// a backslash escape that closes on the line, or one rune and a closing quote
// (a Rust lifetime 'a and a stray apostrophe are not).
func charLit(l string, i int) (int, bool) {
	if i+1 < len(l) && l[i+1] == '\\' {
		return skipQuoted(l, i)
	}
	if i+1 >= len(l) {
		return 0, false
	}
	r, size := utf8.DecodeRuneInString(l[i+1:])
	if r != '\'' && i+1+size < len(l) && l[i+1+size] == '\'' {
		return i + size + 2, true
	}
	return 0, false
}

// regexStart reports whether a / at l[i] begins a regular expression literal
// and not a division: it follows an operator or an opening bracket, or nothing.
func regexStart(l string, i int) bool {
	j := i - 1
	for j >= 0 && (l[j] == ' ' || l[j] == '\t') {
		j--
	}
	return j < 0 || strings.IndexByte("(,=:[!&|?{};+-*%<>~^", l[j]) >= 0
}

// skipRegex returns the index past the regular expression literal opening at
// l[i], which a / inside a [...] class or after a backslash does not close; a
// literal that does not close on its line is not one.
func skipRegex(l string, i int) (int, bool) {
	class := false
	for j := i + 1; j < len(l); j++ {
		switch {
		case l[j] == '\\':
			j++
		case l[j] == '[':
			class = true
		case l[j] == ']':
			class = false
		case l[j] == '/' && !class:
			return j + 1, true
		}
	}
	return len(l), false
}

// lexCLang reads // and /* */ comments, skipping the string forms of lg. It
// returns the comment segments and the lines (1-based) that begin inside a
// multi-line string, whose content is text and not code.
func lexCLang(lines []string, lg cLang) ([]segment, map[int]bool) {
	var segs []segment
	str := map[int]bool{}
	depth := 0      // block comments open
	rawEnd := ""    // what closes the multi-line string we are in
	rawEsc := false // whether a backslash escapes in it
	for n, l := range lines {
		if rawEnd != "" {
			str[n+1] = true
		}
		// failed[q] is set when a q opened and never closed on this line: every
		// later q of the line lies inside that scan, which found no closer, so it
		// cannot close either, and the quote is a character, not a string. The
		// comment after it is read, and the scan stays linear. 0 is ", 1 is ' and
		// 2 is a regular expression.
		var failed [3]bool
		i := 0
		for i < len(l) {
			switch {
			case depth > 0:
				j := i
				for j < len(l) && !strings.HasPrefix(l[j:], "*/") && !(lg.nested && strings.HasPrefix(l[j:], "/*")) {
					j++
				}
				segs = append(segs, segment{n + 1, strings.Trim(l[i:j], "* \t")})
				switch {
				case j == len(l):
					i = j
				case l[j] == '*':
					depth--
					i = j + 2
				default:
					depth++
					i = j + 2
				}
			case rawEnd != "":
				if end := indexEnd(l[i:], rawEnd, rawEsc); end < 0 {
					i = len(l)
				} else {
					i += end + len(rawEnd)
					rawEnd = ""
				}
			case l[i] == '`' && (lg.goRaw || lg.template):
				rawEnd, rawEsc = "`", lg.template
				i++
			case lg.rustRaw && (l[i] == 'r' || l[i] == 'b') && (i == 0 || !isWord(l[i-1])):
				if h, next, ok := rustRawOpen(l, i); ok {
					rawEnd, rawEsc = `"`+strings.Repeat("#", h), false
					i = next
				} else {
					i++
				}
			case lg.triple && strings.HasPrefix(l[i:], `"""`):
				rawEnd, rawEsc = `"""`, true
				i += 3
			case l[i] == '"' || l[i] == '\'' && lg.sq:
				q := quoteIndex(l[i])
				if failed[q] {
					i++
					break
				}
				end, closed := skipQuoted(l, i)
				failed[q] = !closed
				if closed {
					i = end
				} else {
					i++
				}
			case l[i] == '\'':
				if failed[1] {
					i++
					break
				}
				end, ok := charLit(l, i)
				if ok {
					i = end
				} else {
					failed[1] = l[min(i+1, len(l)-1)] == '\\'
					i++
				}
			case lg.regex && l[i] == '/' && !failed[2] && !strings.HasPrefix(l[i:], "//") && !strings.HasPrefix(l[i:], "/*") && regexStart(l, i):
				end, closed := skipRegex(l, i)
				failed[2] = !closed
				if closed {
					i = end
				} else {
					i++
				}
			case strings.HasPrefix(l[i:], "//"):
				segs = append(segs, segment{n + 1, strings.TrimLeft(l[i+2:], "/ \t")})
				i = len(l)
			case strings.HasPrefix(l[i:], "/*"):
				depth = 1
				i += 2
			default:
				i++
			}
		}
		if depth > 0 && len(l) == 0 {
			segs = append(segs, segment{n + 1, ""})
		}
	}
	return segs, str
}
