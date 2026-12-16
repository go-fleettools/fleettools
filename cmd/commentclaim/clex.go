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
//	            and a template's ${…} nests code, which holds strings and
//	            templates of its own (https://tc39.es/ecma262/#sec-template-literals)
//	Swift       block comments that nest, """…""" strings spanning lines, and the
//	            extended delimiters #"…"#, #"""…"""# and #/…/# with any number of #
//	            (https://docs.swift.org/swift-book/documentation/the-swift-programming-language/stringsandcharacters/#Extended-String-Delimiters)
//	Kotlin      block comments that nest, """…""" strings spanning lines in which
//	            a backslash is a plain character: a raw string has no escapes
//	            (https://kotlinlang.org/spec/syntax-and-grammar.html, MultiLineStrText)
//	Java        """…""" text blocks spanning lines
type cLang struct {
	goRaw     bool
	template  bool
	sq        bool
	nested    bool
	rustRaw   bool
	triple    bool
	tripleEsc bool // a backslash escapes inside the """ string
	hashed    bool // Swift extended delimiters
	regex     bool
	strSpan   bool // an ordinary "…" string spans lines (Rust)
	strCont   bool // a backslash at the end of a line continues a string
	cxxRaw    bool // C++ raw strings R"delim(…)delim"
	splice    bool // a backslash at the end of a // comment continues it (C, C++)
	jsx       bool // an apostrophe after a word is JSX text, not a string
}

var cLangs = map[string]cLang{
	"c":      {goRaw: true, strCont: true},
	"cc":     {strCont: true, cxxRaw: true, splice: true},
	"java":   {triple: true, tripleEsc: true},
	"js":     {template: true, sq: true, regex: true, strCont: true, jsx: true},
	"rust":   {nested: true, rustRaw: true, strSpan: true},
	"swift":  {nested: true, triple: true, tripleEsc: true, hashed: true},
	"kotlin": {nested: true, triple: true},
}

// indexEnd is the index of the first d in s, skipping the escape sequence esc
// and the byte after it when esc is not empty, or -1.
func indexEnd(s, d, esc string) int {
	if esc == "" {
		return strings.Index(s, d)
	}
	for j := 0; j < len(s); j++ {
		if strings.HasPrefix(s[j:], esc) {
			j += len(esc)
		} else if strings.HasPrefix(s[j:], d) {
			return j
		}
	}
	return -1
}

// hashedOpen reads the opening of a Swift extended-delimiter literal at l[i],
// which is a #: the number of #, and the byte after them ('"' or '/').
func hashedOpen(l string, i int) (hashes int, next byte) {
	j := i
	for j < len(l) && l[j] == '#' {
		j++
	}
	if j < len(l) {
		next = l[j]
	}
	return j - i, next
}

// rustRawOpen reads the opening of a Rust raw string at l[i] (r"  r#"  br#"):
// the number of # and the index just past the opening quote.
func rustRawOpen(l string, i int) (hashes, next int, ok bool) {
	j := i
	if l[j] == 'b' || l[j] == 'c' { // br"…" and cr"…" (C string literals, Rust 1.77)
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

// contEnd reports whether s ends in a backslash that escapes the line end: the
// last byte is a backslash that no earlier backslash of s consumes.
func contEnd(s string) bool {
	for j := 0; j < len(s); j++ {
		if s[j] == '\\' {
			if j == len(s)-1 {
				return true
			}
			j++
		}
	}
	return false
}

// cxxRawOpen reads the opening of a C++ raw string at l[i], which is a ": an
// optional prefix (L, u, U, u8), R, the quote, a delimiter of at most 16
// characters without a space, parenthesis or backslash, and a (. It returns the
// delimiter and the index past the (. (C++ [lex.string], raw-string.)
func cxxRawOpen(l string, i int) (delim string, next int, ok bool) {
	if i == 0 || l[i-1] != 'R' {
		return "", 0, false
	}
	k := i - 1
	for k > 0 && isIdent(l[k-1]) {
		k--
	}
	switch l[k : i-1] {
	case "", "L", "u", "U", "u8":
	default:
		return "", 0, false
	}
	for j := i + 1; j < len(l); j++ {
		switch l[j] {
		case '(':
			return l[i+1 : j], j + 1, true
		case ' ', ')', '\\', '"', '\t':
			return "", 0, false
		}
		if j-i > 16 {
			return "", 0, false
		}
	}
	return "", 0, false
}

// charLit returns the index past a character literal at l[i], when it is one:
// a backslash escape that closes on the line, or one rune and a closing quote
// (a Rust lifetime 'a and a stray apostrophe are not).
func charLit(l string, i int) (int, bool) {
	if i+1 >= len(l) {
		return 0, false
	}
	if l[i+1] == '\\' {
		return skipQuoted(l, i)
	}
	r, size := utf8.DecodeRuneInString(l[i+1:])
	if r != '\'' && i+1+size < len(l) && l[i+1+size] == '\'' {
		return i + size + 2, true
	}
	return 0, false
}

// regexStart reports whether a / at l[i] begins a regular expression literal
// and not a division: it follows an operator or an opening bracket, or nothing.
//
// forAt caches, for the line l, the index of its first for keyword: -2 before it
// is looked for, -1 when there is none. A caller starts each line at -2, and the
// line is then scanned once, however many of keywords it holds.
//
// inFor says the innermost open ( is a for header, where of is a keyword, and
// ctlClose is the index of the ) that closed the header of an if, while, for or
// with: the statement after it starts with an operand, so a / there is a regex
// (ECMAScript, IfStatement: if ( Expression ) Statement).
func regexStart(l string, i int, forAt *int, inFor bool, ctlClose int) bool {
	j := i - 1
	for j >= 0 && (l[j] == ' ' || l[j] == '\t') {
		j--
	}
	if j < 0 {
		return true
	}
	if (l[j] == '+' || l[j] == '-') && j > 0 && l[j-1] == l[j] {
		return false // a postfix ++ or -- ends an operand: the / divides
	}
	if isIdent(l[j]) {
		k := j
		for k >= 0 && isIdent(l[k]) {
			k--
		}
		if k >= 0 && l[k] == '.' {
			return false // a property named like a keyword is an operand
		}
		w := l[k+1 : j+1]
		switch {
		case !regexKeywords[w]:
			return false
		case i+1 < len(l) && l[i+1] == '>':
			return false // <Item new /> : a JSX attribute named like a keyword
		case w == "of":
			// of is a name outside for (x of /re/): a division by a variable.
			if *forAt == -2 {
				forScans++
				*forAt = indexWord(l, "for")
			}
			// A for before this of: the first for of the line ends at or before k.
			return *forAt >= 0 && *forAt+len("for") <= k+1 && inFor
		}
		return true
	}
	if l[j] == '}' && i+1 < len(l) && l[i+1] == '>' {
		return false // the /> of a JSX element after {expr} or {...props}
	}
	if l[j] == ')' && j == ctlClose {
		return true
	}
	if l[j] == '!' {
		p := j // the first of the run of ! (a!! / b)
		for p > 0 && l[p-1] == '!' {
			p--
		}
		if p > 0 && (isIdent(l[p-1]) || l[p-1] == ')' || l[p-1] == ']') && !regexKeywords[wordBefore(l, p)] {
			return false // a TypeScript non-null assertion (x! / y) ends an operand
		}
	}
	// No < here: the / of a JSX closing tag (</x>) is not a regular expression.
	return strings.IndexByte("(,=:[!&|?{};+-*%>~^", l[j]) >= 0
}

// regexKeywords are the words after which a / starts a regular expression: they
// expect an operand (ECMAScript lexical grammar, InputElementRegExp: a / is a
// RegularExpressionLiteral wherever a division could not appear).
var regexKeywords = map[string]bool{
	"return": true, "typeof": true, "instanceof": true, "in": true, "of": true,
	"new": true, "delete": true, "void": true, "throw": true, "case": true,
	"do": true, "else": true, "yield": true, "await": true,
}

const (
	parenFor = 1 // the ( of a for header
	parenCtl = 2 // the ( of an if, while or with header
)

// parenKind says what the ( at l[i] opens: the header of a for (also for await),
// of an if, while or with, or something else (0).
//
// prevDot says that the code line before l ended in a member dot (o.<newline>if).
func parenKind(l string, i int, prevDot bool) byte {
	for pass := 0; pass < 2; pass++ {
		j := i
		for j > 0 && (l[j-1] == ' ' || l[j-1] == '\t') {
			j--
		}
		w := wordBefore(l, j)
		parenScans += i - j + len(w) + 1
		switch {
		case w != "" && afterMemberDot(l, j-len(w), prevDot):
			// o.if(a) is a call of the property if, not a header (ECMAScript,
			// MemberExpression . IdentifierName, and the blanks the grammar allows
			// around the dot, and a private name #if): the ) ends an operand.
		case w == "await" && pass == 0:
			i = j - len(w)
			continue
		case w == "for":
			return parenFor
		case w == "if", w == "while", w == "with":
			return parenCtl
		}
		break
	}
	return 0
}

// afterMemberDot reports whether the word that starts at l[s] is the name in a
// member access: a . (and a # of a private name) comes before it, past blanks, or
// the line before ended in one (prevDot). A . that ends a numeric literal (1.) is
// no member access.
func afterMemberDot(l string, s int, prevDot bool) bool {
	k := s
	if k > 0 && l[k-1] == '#' {
		k--
	}
	for {
		for k > 0 && (l[k-1] == ' ' || l[k-1] == '\t') {
			k--
		}
		// A block comment is blank space to the grammar (o. /* c */ if(a)).
		o := -1
		if k >= 2 && l[k-2] == '*' && l[k-1] == '/' {
			o = strings.LastIndex(l[:k-2], "/*")
		}
		if o < 0 {
			break
		}
		k = o
	}
	if k == 0 {
		return prevDot
	}
	return l[k-1] == '.' && !numericDot(l, k-1)
}

// numericDot reports whether the . at l[d] follows a numeric literal (1.).
func numericDot(l string, d int) bool {
	s := d
	for s > 0 && isIdent(l[s-1]) {
		s--
	}
	return s < d && l[s] >= '0' && l[s] <= '9'
}

// endsInMemberDot reports whether the code line l ends in a member dot.
func endsInMemberDot(l string) bool {
	t := strings.TrimRight(l, " \t")
	for strings.HasSuffix(t, "*/") {
		o := strings.LastIndex(t[:len(t)-2], "/*")
		if o < 0 {
			break
		}
		t = strings.TrimRight(t[:o], " \t")
	}
	return strings.HasSuffix(t, ".") && !numericDot(t, len(t)-1)
}

func isIdent(c byte) bool { return isWord(c) || c == '_' || c == '$' }

// forScans counts the scans of a line for its for keyword, which a test reads to
// hold the work of regexStart to one per line.
var forScans int

// indexWord is the index of the first whole identifier w in s, or -1.
func indexWord(s, w string) int {
	for from := 0; from < len(s); {
		k := strings.Index(s[from:], w)
		if k < 0 {
			return -1
		}
		i := from + k
		if hasWord(s, i, w) {
			return i
		}
		from = i + 1
	}
	return -1
}

// hasWord reports whether s[i:] starts with the whole identifier w.
func hasWord(s string, i int, w string) bool {
	if s[i:i+len(w)] == w && (i == 0 || !isIdent(s[i-1])) && (i+len(w) == len(s) || !isIdent(s[i+len(w)])) {
		return true
	}
	return false
}

// wordBefore is the identifier that ends just before l[i], or "".
func wordBefore(l string, i int) string {
	k := i
	for k > 0 && isIdent(l[k-1]) {
		k--
	}
	return l[k:i]
}

// jsxText reports whether the ' at l[i] is an apostrophe in JSX text (Don't) and
// not the start of a string: it follows a word that is not one of the keywords
// after which an operand, a string among them, can start.
func jsxText(l string, i int) bool {
	if i == 0 || !(isIdent(l[i-1]) || l[i-1] >= 0x80) {
		return false
	}
	switch w := wordBefore(l, i); {
	case regexKeywords[w], w == "import", w == "from", w == "default", w == "export", w == "extends":
		return false
	}
	return true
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
// multi-line string, whose content is text and not code. The third result is
// what the file ends inside (a comment, a string, a template) or "": a file
// that ends inside one was not understood, and a caller must not take its
// segments for the comments of the file.
//
// The segments go to sl, see segList: a dropping list keeps none (nil result),
// for a caller that wants the other two results alone.
func lexCLang(lines lineSeq, lg cLang, sl *segList) ([]segment, lineSet, string) {
	segs := sl
	var str lineSet
	var parens []byte // the ( open in code: parenFor, parenCtl or 0, see parenKind
	depth := 0        // block comments open
	rawEnd := ""      // what closes the multi-line string we are in
	rawEsc := ""      // the escape sequence in it, "" for none
	contStr := false  // the string we are in was continued by a backslash
	inTmpl := false   // in the text of a JavaScript template
	var tstack []int  // per open ${: the { opened inside it and not yet closed
	spliced := false  // the line before was a // comment ending in a backslash
	// pend counts the empty block comments that followed the last segment on its
	// line. sameLine joins the segments of a line with one space each, so each
	// owes the last segment one space; keeping a count and not a segment each
	// holds a 16 MiB file of /**/ to a few bytes and not 24 bytes per comment
	// (round 13, CI run 49118878056 ran out of its 2 GiB address space there).
	pend := 0
	prevDot := false // the code line before ended in a member dot, see parenKind
	flush := func() {
		if pend > 0 {
			segs.last().text += strings.Repeat(" ", pend)
			pend = 0
		}
	}
	for n, l := range lines {
		if spliced {
			flush()
			segs.add(segment{n + 1, strings.TrimLeft(l, "/ \t")})
			spliced = contEnd(l)
			continue
		}
		if rawEnd != "" || inTmpl {
			str.add(n + 1)
		}
		// failed[q] is set when a q opened and never closed on this line: every
		// later q of the line lies inside that scan, which found no closer, so it
		// cannot close either, and the quote is a character, not a string. The
		// comment after it is read, and the scan stays linear. 0 is ", 1 is ' and
		// 2 is a regular expression and 3 is a Swift #"…"# string.
		var failed [4]bool
		startDepth := depth
		forAt := -2    // see regexStart
		ctlClose := -1 // the index of the last ) that closed an if, while, for or with header
		i := 0
		for i < len(l) {
			clexSteps++
			switch {
			case depth > 0:
				j := i
				for j < len(l) && !strings.HasPrefix(l[j:], "*/") && !(lg.nested && strings.HasPrefix(l[j:], "/*")) {
					j++
				}
				if text := strings.Trim(l[i:j], "* \t"); text == "" && segs.n > 0 && segs.last().line == n+1 {
					pend++
				} else {
					flush()
					segs.add(segment{n + 1, text})
				}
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
					if contStr && !contEnd(l[i:]) {
						// A continued string that neither closes nor continues is
						// unterminated: the next line is code again.
						rawEnd, contStr = "", false
					}
					i = len(l)
				} else {
					contStr = false
					i += end + len(rawEnd)
					if rawEnd == `"""` && rawEsc == "" {
						// Kotlin: the closer is the last """ of a run of quotes, and
						// the quotes before it are content (MultiLineStrText).
						for i < len(l) && l[i] == '"' {
							i++
						}
					}
					rawEnd = ""
				}
			case inTmpl:
				j := i
				for j < len(l) {
					if l[j] == '\\' {
						j += 2
					} else if l[j] == '`' {
						inTmpl = false
						j++
						break
					} else if strings.HasPrefix(l[j:], "${") {
						inTmpl = false
						tstack = append(tstack, 0)
						j += 2
						break
					} else {
						j++
					}
				}
				i = min(j, len(l))
			case l[i] == '`' && lg.template:
				inTmpl = true
				i++
			case l[i] == '`' && lg.goRaw:
				rawEnd, rawEsc = "`", ""
				i++
			case lg.hashed && l[i] == '#':
				h, next := hashedOpen(l, i)
				pound := strings.Repeat("#", h)
				open := i + h
				switch {
				case next == '/':
					rawEnd, rawEsc = "/"+pound, ""
					i = open + 1
				case strings.HasPrefix(l[open:], `"""`):
					rawEnd, rawEsc = `"""`+pound, `\`+pound
					i = open + 3
				case next == '"' && !failed[3]:
					if end := indexEnd(l[open+1:], `"`+pound, `\`+pound); end < 0 {
						failed[3] = true
						i = open
					} else {
						i = open + 1 + end + 1 + h
					}
				default:
					i = open
				}
			case lg.rustRaw && (l[i] == 'r' || l[i] == 'b' || l[i] == 'c') && (i == 0 || !isIdent(l[i-1])):
				if h, next, ok := rustRawOpen(l, i); ok {
					rawEnd, rawEsc = `"`+strings.Repeat("#", h), ""
					i = next
				} else {
					i++
				}
			case lg.triple && strings.HasPrefix(l[i:], `"""`):
				rawEnd, rawEsc = `"""`, ""
				if lg.tripleEsc {
					rawEsc = `\`
				}
				i += 3
			case lg.jsx && l[i] == '\'' && jsxText(l, i):
				i++
			case l[i] == '"' || l[i] == '\'' && lg.sq:
				if lg.cxxRaw && l[i] == '"' {
					if delim, next, ok := cxxRawOpen(l, i); ok {
						rawEnd, rawEsc = ")"+delim+`"`, ""
						i = next
						break
					}
				}
				q := quoteIndex(l[i])
				if failed[q] {
					i++
					break
				}
				end, closed := skipQuoted(l, i)
				failed[q] = !closed
				switch {
				case closed:
					i = end
				case lg.strSpan || lg.strCont && contEnd(l[i+1:]):
					// The string goes on in the next line: in Rust whatever the line
					// ends in, elsewhere after a backslash at the end of the line.
					rawEnd, rawEsc, contStr = l[i:i+1], `\`, !lg.strSpan
					i = len(l)
				default:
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
			case lg.regex && l[i] == '/' && !failed[2] && !strings.HasPrefix(l[i:], "//") && !strings.HasPrefix(l[i:], "/*") && regexStart(l, i, &forAt, len(parens) > 0 && parens[len(parens)-1] == parenFor, ctlClose):
				end, closed := skipRegex(l, i)
				failed[2] = !closed
				if closed {
					i = end
				} else {
					i++
				}
			case strings.HasPrefix(l[i:], "//"):
				flush()
				segs.add(segment{n + 1, strings.TrimLeft(l[i+2:], "/ \t")})
				// A backslash at the end of the line splices the next one into the
				// comment in C and C++ ([lex.phases] 2). Go has no such phase: the
				// next line of a Go file is code.
				spliced = lg.splice && contEnd(l[i+2:])
				i = len(l)
			case strings.HasPrefix(l[i:], "/*"):
				depth = 1
				i += 2
			case lg.regex && l[i] == '(':
				parens = append(parens, parenKind(l, i, prevDot))
				i++
			case lg.regex && l[i] == ')':
				if top := len(parens) - 1; top >= 0 {
					if parens[top] != 0 {
						ctlClose = i
					}
					parens = parens[:top]
				}
				i++
			case lg.template && len(tstack) > 0 && l[i] == '{':
				tstack[len(tstack)-1]++
				i++
			case lg.template && len(tstack) > 0 && l[i] == '}':
				if top := len(tstack) - 1; tstack[top] == 0 {
					tstack = tstack[:top]
					inTmpl = true
				} else {
					tstack[top]--
				}
				i++
			default:
				i++
			}
		}
		if depth > 0 && len(l) == 0 {
			flush()
			segs.add(segment{n + 1, ""})
		}
		// A line of comment alone (// c, /* c */, or the text of a block comment)
		// is blank space to the grammar: the dot of the line before still stands.
		t := strings.TrimSpace(l)
		inCom := (startDepth > 0 || strings.HasPrefix(t, "/*")) && (depth > 0 || strings.HasSuffix(t, "*/"))
		if t != "" && !strings.HasPrefix(t, "//") && !inCom {
			prevDot = depth == 0 && rawEnd == "" && !inTmpl && endsInMemberDot(l)
		}
	}
	flush()
	open := ""
	switch {
	case depth > 0:
		open = "a block comment"
	case rawEnd != "":
		open = "a multi-line string"
	case inTmpl || len(tstack) > 0:
		open = "a template literal"
	}
	return segs.all(), str, open
}
