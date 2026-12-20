package main

import (
	"fmt"
	"iter"
	"path"
	"regexp"
	"strings"
)

// A segment is the text a comment carries on one source line (1-based), with
// the comment marker removed.
type segment struct {
	line int
	text string
}

// segList collects the segments of a file in chunks, and hands them over as one
// slice of exactly their number. A slice grown by append leaves each old array
// behind as garbage, a quarter of the new one at a time for a large slice, and a
// 16 MiB file of one-line comments (millions of segments) then took the whole
// address space of the process before the collector could return it (round 14,
// the `//a` and `#a` bombs under the 2 GiB cap of CI): the chunks are never
// copied and the one copy at the end is the size of the result.
//
// A list that drops keeps the last segment only, for a reader that wants the
// verdict of the lexer and not its comments (lexCheck, stringLines): a 16 MiB file
// of one-line comments would otherwise be held whole to be thrown away.
//
// What is enforced, and what is only measured: the input is bounded by maxFile
// (16 MiB, larger is refused as unread), and the peak of one analysis is the input,
// the segments of one pass (at most segChunk held while counting) and one slice of
// exactly the count. That the hook stays inside a 2 GiB address space on a 16 MiB
// file of `#a` lines is a measurement, held by TestR11SegmentBombAnalyze under
// R11_AS_MB in CI; no code refuses a file for its segment count.
type segList struct {
	chunks [][]segment
	n      int
	drop   bool
	probe  bool // the list holds up to segChunk segments, then only counts (see segsOf)
	exact  int  // when > 0, the first chunk is allocated at that size: the count of a first pass
}

// segsOf is what lex adds to a list, as one slice. A file of up to a chunk of
// segments is lexed once. A larger one is lexed again into a slice of exactly
// its count, after the chunks of the first pass are let go: the chunks of a list
// are copied into one slice at the end, and for millions of segments that copy
// is a second array beside the first (round 15, CI run 49143141699 ran out of
// the 2 GiB address space of the bomb there).
func segsOf(lex func(*segList)) []segment {
	sl := &segList{probe: true}
	lex(sl)
	if !sl.drop {
		return sl.all()
	}
	n := sl.n
	sl = &segList{exact: n}
	lex(sl)
	return sl.all()
}

// segChunk is the most segments a chunk holds (1.5 MiB).
const segChunk = 1 << 16

// add appends s.
func (l *segList) add(s segment) {
	if l.probe && !l.drop && l.n >= segChunk {
		// Too many for one pass to hold: from here the list only counts, and what
		// it held is garbage at once (the second pass of segsOf keeps them).
		l.drop, l.chunks = true, nil
	}
	if l.drop {
		if len(l.chunks) == 0 {
			l.chunks = [][]segment{make([]segment, 1)}
		}
		l.chunks[0][0] = s
		l.n++
		return
	}
	c := len(l.chunks) - 1
	if c < 0 || len(l.chunks[c]) == cap(l.chunks[c]) {
		size := 16
		if c >= 0 {
			size = min(2*cap(l.chunks[c]), segChunk)
		} else if l.exact > 0 {
			size = l.exact
		}
		l.chunks = append(l.chunks, make([]segment, 0, size))
		c++
	}
	l.chunks[c] = append(l.chunks[c], s)
	l.n++
}

// pop removes the last k segments, which must be there.
func (l *segList) pop(k int) {
	for ; k > 0; k-- {
		c := len(l.chunks) - 1
		if !l.drop {
			l.chunks[c] = l.chunks[c][:len(l.chunks[c])-1]
			if len(l.chunks[c]) == 0 {
				l.chunks = l.chunks[:c]
			}
		}
		l.n--
	}
}

// last is the segment added last; the list must not be empty.
func (l *segList) last() *segment {
	c := l.chunks[len(l.chunks)-1]
	return &c[len(c)-1]
}

// all is the segments in order, in one slice (nil when there are none).
func (l *segList) all() []segment {
	if l.drop {
		return nil
	}
	switch len(l.chunks) {
	case 0:
		return nil
	case 1:
		return l.chunks[0]
	}
	out := make([]segment, 0, l.n)
	for i, c := range l.chunks {
		out = append(out, c...)
		l.chunks[i] = nil // each chunk is garbage as soon as it is copied
	}
	l.chunks = [][]segment{out} // a second call returns the same slice
	return out
}

// A block is a run of segments on consecutive lines: one comment as a reader
// sees it, however it is spelled.
type block struct {
	segs []segment
}

// kindOf names the comment syntax of a file from its name: "c" (Go) and "cc" (C
// and C++, which also continue a // comment with a backslash and have raw
// strings): // and /* */, "js", "rust", "java", "swift" and "kotlin" (the same comments,
// each with its own string forms and, for the last three but Java, nested block
// comments; see cLang),
// "hash" (# after a blank), "yaml" (the same, and a quote opens a string only
// where a scalar starts), "py" (# anywhere outside a string, and triple-quoted
// strings), "hcl" (# anywhere, // and /* */), "html" (<!-- --> and {{/* */}}), "md" (Markdown: every line is
// text, and only the dependency-count rule reads it), or "" for a file that is
// not read.
func kindOf(name string) string {
	base := path.Base(name)
	switch base {
	case "Makefile", "Justfile":
		return "make"
	case "Dockerfile":
		return "hash"
	}
	switch strings.ToLower(path.Ext(base)) {
	case ".go":
		return "c"
	case ".c", ".h", ".cc", ".cpp", ".hpp":
		return "cc"
	case ".js", ".mjs", ".cjs", ".jsx", ".ts", ".mts", ".cts", ".tsx":
		return "js"
	case ".rs":
		return "rust"
	case ".java":
		return "java"
	case ".swift":
		return "swift"
	case ".kt", ".kts":
		return "kotlin"
	case ".hcl", ".tf", ".tfvars":
		return "hcl"
	case ".py":
		return "py"
	case ".yml", ".yaml":
		return "yaml"
	case ".mk":
		return "make"
	case ".sh", ".bash", ".zsh", ".bats":
		return "hash"
	case ".toml", ".rb":
		return "hashany"
	case ".md":
		return "md"
	case ".html", ".htm", ".gohtml", ".tmpl", ".tpl", ".xml", ".svg":
		return "html"
	}
	return ""
}

// lineSeq is the lines of a text, numbered from 0, as a lexer reads them.
type lineSeq = iter.Seq2[int, string]

// linesOf yields src cut at each \n, and drops the \r of a CRLF line end: a \r is
// part of the line break, not of the line, and left in it hides a backslash that
// continues a string from the lexers. The lines are not collected: a slice of
// them is 16 bytes a line, 90 MB for a 16 MiB file of three-byte lines, held
// beside the segments of the lexer (round 15, the bombs of the review ran out of
// a 2 GiB address space there, and CI run 49143141699 of round 14 with them).
func linesOf(src []byte) lineSeq {
	return func(yield func(int, string) bool) {
		s := string(src)
		// A text of len(src) bytes has at most len(src)+1 lines: the bound is
		// never what ends a walk, the more of Cut is, and a walk whose end is
		// lost reads extra empty lines and stops, where it would never stop.
		for n := 0; n <= len(src); n++ {
			l, rest, more := strings.Cut(s, "\n")
			if !yield(n, strings.TrimSuffix(l, "\r")) || !more {
				return
			}
			s = rest
		}
	}
}

// lexCheck is an error when src, read as the syntax kind, ends inside a comment,
// a string or a template: the lexer then did not understand the file, and what
// it took for comments (or for code) is not the file's. Failing closed here is
// what makes the next gap in a grammar a refusal and not a silent pass.
func lexCheck(file, kind string, src []byte) error {
	lg, ok := cLangs[kind]
	if kind == "py" {
		if _, _, problem := lexHashLike(linesOf(src), pyOpts, &segList{drop: true}); problem != "" {
			return fmt.Errorf("could not lex %s: %s", file, problem)
		}
		return nil
	}
	if !ok {
		return nil
	}
	if _, _, open := lexCLang(linesOf(src), lg, &segList{drop: true}); open != "" {
		return fmt.Errorf("could not lex %s: the file ends inside %s", file, open)
	}
	return nil
}

// blocksOf lexes src as the syntax kind and groups the comment text into blocks.
func blocksOf(kind string, src []byte) []block {
	lines := linesOf(src)
	var segs []segment
	hashLike := func(o hashOpts) []segment {
		return segsOf(func(sl *segList) { lexHashLike(lines, o, sl) })
	}
	if lg, ok := cLangs[kind]; ok {
		segs = segsOf(func(sl *segList) { lexCLang(lines, lg, sl) })
	}
	switch kind {
	case "hash":
		// POSIX 2.3 starts a comment at the start of a token, and a ; | & ( ) ends
		// one (`a;# c`, `(# c`) as a blank does. `a#b` and `${#x}` are no comment.
		segs = hashLike(hashOpts{shellOps: true})
	case "hashany":
		// TOML (Comments) and Ruby start a comment at a # outside a string
		// wherever it stands (`k = 1# c`).
		segs = hashLike(hashOpts{anyHash: true, rbBlock: true})
	case "make":
		// A make or just file: a quote does not protect a # (GNU make 3.1, "What
		// Makefiles Contain"; the text after # is a comment wherever it stands), so
		// no quote opens a string and a # anywhere starts a comment.
		segs = hashLike(hashOpts{anyHash: true, noquote: true})
	case "yaml":
		segs = hashLike(hashOpts{yaml: true})
	case "hcl":
		segs = hashLike(hashOpts{slashes: true, anyHash: true})
	case "py":
		segs = hashLike(pyOpts)
	case "html":
		segs = segsOf(func(sl *segList) { lexHTML(lines, sl) })
	case "md":
		segs = segsOf(func(sl *segList) {
			for n, l := range lines {
				if t := strings.TrimSpace(l); t != "" {
					sl.add(segment{n + 1, t})
				}
			}
		})
	}
	// The blocks are windows on the one merged slice, not copies of it: a file of
	// millions of one-line comments holds its segments once (round 14, 16 MiB of
	// //a lines held them four times and ran out of a 2 GiB address space).
	merged := sameLine(segs)
	var out []block
	for a := 0; a < len(merged); {
		b := a + 1
		for b < len(merged) && merged[b].line == merged[b-1].line+1 {
			b++
		}
		out = append(out, block{segs: merged[a:b:b]})
		a = b
	}
	return out
}

// sameLine merges the segments that share a source line into one, joining each
// run once: appending to a growing string per segment copies it every time, which
// is quadratic on a line (minified code) holding millions of comments. It reuses
// the array of segs (the write index never passes the read one), which the caller
// must not read again.
func sameLine(segs []segment) []segment {
	out := segs[:0]
	for i := 0; i < len(segs); {
		j := i + 1
		for j < len(segs) && segs[j].line == segs[i].line {
			j++
		}
		s := segs[i]
		if j > i+1 {
			// One Builder sized once: a []string of the parts would hold 16 bytes
			// per comment beside the segments, and a 16 MiB minified file of empty
			// comments is millions of them.
			n := j - i - 1
			for _, p := range segs[i:j] {
				n += len(p.text)
			}
			var b strings.Builder
			b.Grow(n)
			for k, p := range segs[i:j] {
				if k > 0 {
					b.WriteByte(' ')
				}
				b.WriteString(p.text)
			}
			s.text = b.String()
		}
		out = append(out, s)
		i = j
	}
	return out
}

// skipQuoted returns the index just past the string literal that opens at
// l[i], on this line only, and whether it closed there. An unterminated
// literal ends at the line.
func skipQuoted(l string, i int) (int, bool) { return skipQuotedRaw(l, i, false) }

// skipQuotedRaw is skipQuoted, and with raw a backslash is an ordinary byte: a
// shell single-quoted string (POSIX 2.2.2), a YAML single-quoted scalar
// (YAML 1.2, 7.3.2) and a TOML literal string have no escape at all, so '\'
// is a whole string.
func skipQuotedRaw(l string, i int, raw bool) (int, bool) {
	q := l[i]
	for j := i + 1; j < len(l); j++ {
		if l[j] == '\\' && q != '`' && !raw {
			j++
		} else if l[j] == q {
			quoteScans += j + 1 - i
			return j + 1, true
		}
	}
	quoteScans += len(l) - i
	return len(l), false
}

// stringLines returns the lines (1-based) of src that begin inside a
// multi-line string: a Go raw string, a Python triple-quoted string.
func stringLines(kind string, src []byte) lineSet {
	if lg, ok := cLangs[kind]; ok {
		_, s, _ := lexCLang(linesOf(src), lg, &segList{drop: true})
		return s
	}
	if kind == "py" {
		_, s, _ := lexHashLike(linesOf(src), pyOpts, &segList{drop: true})
		return s
	}
	return lineSet{}
}

// lexHash reads # comments: at the start of a line or after a blank, outside
// single-line quotes (so $#, ${#x} and a URL fragment are not comments).
func lexHash(lines lineSeq) []segment {
	segs, _, _ := lexHashLike(lines, hashOpts{}, &segList{})
	return segs
}

// lexPython reads # comments, which Python's lexical analysis ("Comments")
// starts at any # outside a string literal, and the triple-quoted strings
// ("String and Bytes literals") that span lines. The lines that begin inside
// such a string are read by stringLines, and lexCheck refuses a file that ends
// inside one, or holds a string that does not close on its line.
var pyOpts = hashOpts{anyHash: true, triple: true}

// pyPrefix reports whether the quote at l[i] follows a Python string prefix
// (r, u, b, f, br, rb, fr, rf, in any case, standing alone): a quote after one
// opens a string. Python lexical analysis, "String and Bytes literals":
// https://docs.python.org/3/reference/lexical_analysis.html#string-and-bytes-literals
// It also says whether the prefix is an f-string's (PEP 701 lets the quote that
// closes one reappear inside its {…}).
func pyPrefix(l string, i int) (prefixed, fstring bool) {
	j := i
	for j > 0 && isWord(l[j-1]) {
		j--
	}
	p := strings.ToLower(l[j:i])
	switch p {
	case "r", "u", "b", "f", "br", "rb", "fr", "rf":
		return true, strings.Contains(p, "f")
	}
	return false, false
}

// leadScans counts the scans of a line for the end of its leading blanks and
// string prefix letters, which a test reads to hold the work to one per line.
var leadScans int

// quoteScans counts the bytes skipQuotedRaw and closeIn read, clexSteps the turns
// of the C lexer's loop over a line and parenScans the bytes parenKind reads: the
// tests hold each to a multiple of the input, which is exact under any load.
var quoteScans, clexSteps, parenScans int

// leadEnd is the index where the blanks at the start of l, followed by string
// prefix letters (r, u, b, f), end. A triple quote at or before it opens a
// string that starts its line.
func leadEnd(l string) int {
	i := 0
	for i < len(l) && (l[i] == ' ' || l[i] == '\t') {
		i++
	}
	for i < len(l) && strings.IndexByte("rRuUbBfF", l[i]) >= 0 {
		i++
	}
	return i
}

// hashOpts says what a #-comment language adds to the base rules: slashes is
// // and /* */, anyHash a # anywhere outside a string, triple the multi-line
// """ and ”' strings, yaml that a quote opens a string only where a scalar
// starts.
//
// noquote says that no quote opens a string (make: a quote protects no #).
//
// shellOps says that a # also starts a comment right after one of ; | & ( )
// (POSIX Shell Command Language 2.3: a # begins a comment at a token start).
type hashOpts struct{ slashes, anyHash, triple, yaml, noquote, shellOps, rbBlock bool }

// yamlState says whether a quote opens a quoted scalar. YAML 1.2
// (7.3 Flow Scalar Styles, 7.3.3 Plain Style) lets a quote start a quoted scalar
// only where a node starts: after nothing, a block indicator (- ? :) or a flow
// indicator ([ { ,). Inside a plain scalar (size: 3" board) a quote is a
// plain character. Shell and HCL have no such case, and a quote always opens
// a string there (POSIX Shell Command Language 2.2 Quoting).
//
// The answer depends on what came before on the line, so it is a small state
// machine (yamlState) that reads each character the lexer passes over: a quote
// opens a scalar only at the start of a node, never inside a plain scalar
// (7.3.3) and never in the content of a block scalar (8.1, the lines under a |
// or > header). Where the grammar is in doubt the quote opens nothing, so the
// text after it is read as a comment: a refusal, not a pass.
type yamlState struct {
	plain bool // inside a plain scalar: a quote is a character
	block bool // the line is text of a block scalar, which a ": " does not end
	prop  bool // inside a tag, an anchor or an alias, before its blank
	flow  int  // [ and { open on this line
}

// opens reports whether a quote here starts a quoted scalar.
func (s *yamlState) opens() bool { return !s.plain && !s.prop }

// step reads the unquoted character l[i] and reports whether it starts the
// header of a block scalar (| or >, with its indicators) that ends the line.
func (s *yamlState) step(l string, i int) bool {
	c := l[i]
	if c == ' ' || c == '\t' {
		s.prop = false
		return false
	}
	if i < 3 && docMarker(l) {
		return false
	}
	if s.prop {
		return false
	}
	nb := i+1 >= len(l) || l[i+1] == ' ' || l[i+1] == '\t'
	if s.plain {
		switch {
		case c == ':' && nb && !s.block:
			s.plain = false
		case s.flow > 0 && c == ',':
			s.plain = false
		case s.flow > 0 && (c == ']' || c == '}'):
			s.plain = false
			s.flow--
		}
		return false
	}
	switch c {
	case '-', '?', ':':
		if nb {
			return false
		}
	case '[', '{':
		s.flow++
		return false
	case ']', '}':
		if s.flow > 0 {
			s.flow--
		}
		return false
	case ',':
		if s.flow > 0 {
			return false
		}
	case '!', '&', '*':
		s.prop = true
		return false
	case '|', '>':
		if s.flow == 0 && blockHeaderRest(l[i+1:]) {
			s.plain = true
			return true
		}
	}
	s.plain = true
	return false
}

// blockHeaderRest reports whether s is what may follow the | or > of a block
// scalar header: indentation and chomping indicators, then a comment or nothing.
func blockHeaderRest(s string) bool {
	i := 0
	for i < len(s) && (s[i] == '+' || s[i] == '-' || (s[i] >= '0' && s[i] <= '9')) {
		i++
	}
	t := strings.TrimLeft(s[i:], " \t")
	return t == "" || t[0] == '#'
}

// nodeIndent is the indentation of the node whose block scalar the header at the
// end of l opens (YAML 1.2, 8.1.1.1: the content is indented more than its
// parent node). After "- " entries it is the column of the key that follows
// them (- run: |), and the column of the last "-" when the scalar is the entry
// itself (- |).
func nodeIndent(l string) int {
	p, _ := indentOf(l)
	dash := p
	for p+1 < len(l) && l[p] == '-' && (l[p+1] == ' ' || l[p+1] == '\t') {
		dash = p
		p++
		for p < len(l) && (l[p] == ' ' || l[p] == '\t') {
			p++
		}
	}
	// Node properties (an anchor &a, a tag !!str) come before the node itself:
	// the node is what follows them, not the property (- &a |, - !!str key: |).
	// A property before a key belongs to the key, which is in the mapping that
	// starts at the property (- &a k: |), so that is the column of the node.
	start := p
	for p < len(l) && (l[p] == '&' || l[p] == '!') {
		for p < len(l) && l[p] != ' ' && l[p] != '\t' {
			p++
		}
		for p < len(l) && (l[p] == ' ' || l[p] == '\t') {
			p++
		}
	}
	if p < len(l) && (l[p] == '|' || l[p] == '>') {
		return dash
	}
	return start
}

// docMarker reports whether l starts with a document marker (--- or ...,
// YAML 1.2, 9.1.2), which is no plain scalar and no block indicator.
func docMarker(l string) bool {
	return len(l) >= 3 && (l[:3] == "---" || l[:3] == "...") && (len(l) == 3 || l[3] == ' ' || l[3] == '\t')
}

// indentOf is the number of leading blanks of l, and whether l is all blank.
func indentOf(l string) (int, bool) {
	n := 0
	for n < len(l) && (l[n] == ' ' || l[n] == '\t') {
		n++
	}
	return n, n == len(l)
}

// lexHashLike returns the comment segments and the lines (1-based) that begin
// inside a multi-line string. The third result, for a language with triple
// quotes, says what was not understood: the file ends inside a triple-quoted
// string, or a string opens on a line and does not close there (Python has no
// other single-line form, and a backslash at the end of the line continues it).
// The segments go to sl, see segList: a dropping list keeps none (nil result).
func lexHashLike(lines lineSeq, o hashOpts, sl *segList) ([]segment, lineSet, string) {
	problem := ""
	segs := sl
	var str lineSet
	inBlock := false
	inTriple := ""
	inStr := byte(0)  // the quote of a string that began on an earlier line and may go on
	mkCont := false   // make: the lines now read continue a comment (a trailing backslash)
	rbBlock := false  // Ruby: the lines now read are inside =begin ... =end
	doc := false      // the triple-quoted string we are in is a docstring
	yBlock := false   // YAML: the lines now read are the text of a block scalar
	yBlockIndent := 0 // and the indentation of the line that opened it
	var fs []fframe
	ySt := newYamlCont() // YAML: the plain scalar still open, and the enclosing openers
	for n, l := range lines {
		yCont := false
		if o.yaml {
			yCont = yamlStep(ySt, l)
		}
		if mkCont {
			// GNU make 3.1: a trailing backslash not escaped by another one
			// continues the comment on the next line.
			segs.add(segment{n + 1, strings.TrimSpace(l)})
			mkCont = oddBackslashEnd(l)
			continue
		}
		if o.rbBlock {
			// Ruby =begin ... =end (syntax, comments): the lines between the two
			// markers, which start in column 0, are a comment (a TOML file has no
			// such line, and reading it as one is the failing-closed side).
			if rbBlock {
				segs.add(segment{n + 1, strings.TrimSpace(l)})
				rbBlock = !rbEnd(l)
				continue
			}
			if rbBegin(l) {
				rbBlock = true
				segs.add(segment{n + 1, strings.TrimSpace(l)})
				continue
			}
		}
		if inTriple != "" {
			str.add(n + 1)
			if doc && len(l) == 0 {
				segs.add(segment{n + 1, ""})
			}
		}
		// failed[q] is set when a q opened and never closed on this line. Every
		// later q of the line lies inside that scan, which found no closer, so it
		// cannot close either: skipping the scan keeps the line linear.
		var failed [2]bool
		var ys yamlState
		if o.yaml && yBlock {
			// The lines under a | or > header, and the blank ones between
			// them, are the scalar's text: no quote in it opens anything.
			if ind, blank := indentOf(l); blank || ind > yBlockIndent {
				ys.plain, ys.block = true, true
			} else {
				yBlock = false
			}
		}
		lead := -1     // see leadEnd; -1 before it is looked for
		fcont := false // a backslash ends the line inside an f-string's text
		if len(fs) > 0 && !fs[len(fs)-1].field {
			str.add(n + 1)
		}
		openQ := byte(0) // the first quote of this line that did not close on it
		uncAt := -1      // where a string the lexer cannot be sure of began (see uncertainSpan)
		covered := -1    // the first # of this line already added: its text runs to the end of the line
		addHash := func(j int) {
			if covered >= 0 && covered <= j {
				return
			}
			covered = j
			segs.add(segment{n + 1, strings.TrimLeft(l[j:], "#/* \t")})
		}
		if inStr != 0 {
			// The lexer is not sure that the string it holds open is one (an
			// apostrophe in a here-document, a regex, a plain scalar), so the first #
			// of the line is read as a comment whatever the quote state says: a
			// comment is never lost to a quote that the lexer cannot verify. At worst
			// the text of a real string is refused, and a rewrite costs less than a
			// missed claim.
			if h := strings.IndexByte(l, '#'); h >= 0 {
				addHash(h)
			}
		}
		for i := 0; i < len(l); {
			if inStr != 0 {
				end := closeIn(l[i:], inStr)
				if end < 0 {
					break
				}
				i += end
				inStr = 0
				ys.plain = false
				continue
			}
			if len(fs) > 0 {
				i = fstringStep(&fs, l, i, n+1, segs, &fcont, &problem)
				continue
			}
			if inTriple != "" {
				end := indexTriple(l[i:], inTriple)
				if end < 0 {
					if doc {
						segs.add(segment{n + 1, strings.TrimSpace(l[i:])})
					}
					if len(inTriple) == 1 && !contEnd(l[i:]) {
						// A string continued by a backslash that neither closes nor
						// continues: the file was not understood.
						if problem == "" {
							problem = fmt.Sprintf("line %d has a string that does not close on its line", n+1)
						}
						inTriple = ""
					}
					break
				}
				if doc {
					segs.add(segment{n + 1, strings.TrimSpace(l[i : i+end])})
				}
				i += end + len(inTriple)
				inTriple = ""
				continue
			}
			if o.triple && (strings.HasPrefix(l[i:], `"""`) || strings.HasPrefix(l[i:], "'''")) {
				inTriple = l[i : i+3]
				// A triple-quoted string that starts its line is a docstring or a
				// bare string statement: Python's way of writing a comment, which
				// the reader of the code takes as one (Python reference, "String
				// literals" and PEP 257), so its text is read as comment text.
				// The text before the quotes is blanks and then prefix letters only:
				// the end of that run is looked for once per line.
				if lead < 0 {
					leadScans++
					lead = leadEnd(l)
				}
				doc = i <= lead
				i += 3
				continue
			}
			if inBlock {
				end := strings.Index(l[i:], "*/")
				if end < 0 {
					segs.add(segment{n + 1, strings.Trim(l[i:], "* \t")})
					break
				}
				segs.add(segment{n + 1, strings.Trim(l[i:i+end], "* \t")})
				i += end + 2
				inBlock = false
				continue
			}
			// A quote that never closes on its line, or a ' after a letter or
			// digit (an apostrophe: "it's"), is a character and not a string, so
			// it does not hide the comment after it.
			// An unquoted backslash escapes the next byte in a shell (POSIX
			// 2.2.1), so \' and \# start nothing.
			// YAML has no escape outside a quoted scalar: "\" may start a plain
			// scalar (1.2.2 7.3.3), so it goes through the node state like any
			// other character.
			if l[i] == '\\' && !o.triple && !o.slashes && !o.yaml {
				i += 2
				continue
			}
			end, closed := 0, false
			prefixed, fstring := false, false
			if o.triple && quoteIndex(l[i]) >= 0 {
				prefixed, fstring = pyPrefix(l, i)
				if fstring {
					// An f-string is read field by field (PEP 701): see fstringStep.
					fs = append(fs, fframe{q: l[i]})
					i++
					continue
				}
			}
			if q := quoteIndex(l[i]); q >= 0 && !o.noquote && !failed[q] && !(o.yaml && !ys.opens()) {
				raw := l[i] == '\'' && !o.triple && !o.slashes
				end, closed = skipQuotedRaw(l, i, raw)
				if closed && uncAt < 0 && uncertainSpan(o, l, i, end, yCont) {
					uncAt = i
				}
				failed[q] = !closed
				if !closed && !o.triple && !o.slashes && !(i > 0 && isWord(l[i-1])) && openQ == 0 {
					// A string that goes on past the line (awk '{ ..., jq, python3 -c,
					// a double-quoted shell string): the next quote on a later line
					// closes it, and what follows that one is code again (POSIX 2.2.2,
					// 2.2.3; YAML 1.2.2 7.3.2).
					//
					// Nothing is skipped or withdrawn on a guess: the rest of this line
					// is read as if no string opened, and every line inside it keeps
					// its first # as a comment (see naiveAt), so a quote the lexer has
					// wrong costs a false refusal and never a lost claim.
					openQ = l[i]
				}
				if !closed && o.triple && (prefixed || i == 0 || !isWord(l[i-1]) || pyKeywords[wordBefore(l, i)]) {
					if contEnd(l[i+1:]) {
						// A backslash at the end of the line continues the string
						// (Python lexical analysis, "Explicit line joining").
						inTriple, doc = l[i:i+1], false
						break
					}
					if problem == "" {
						problem = fmt.Sprintf("line %d has a string that does not close on its line", n+1)
					}
				}
			}
			switch {
			// An apostrophe after a word is a character in Python's prose-like
			// positions only; a shell, TOML or HCL ' opens a string wherever it
			// stands (POSIX 2.2.2 Single-Quotes), and YAML is read by yamlState.
			case closed && !(l[i] == '\'' && i > 0 && isWord(l[i-1]) && !prefixed && o.triple && !pyKeywords[wordBefore(l, i)]):
				i = end
				ys.plain = false
			case l[i] == '#' && (o.anyHash || i == 0 || l[i-1] == ' ' || l[i-1] == '\t' || o.yaml || (o.shellOps && strings.IndexByte(";|&()", l[i-1]) >= 0)):
				addHash(i)
				if o.noquote {
					mkCont = oddBackslashEnd(l)
				}
				i = len(l)
			case o.slashes && strings.HasPrefix(l[i:], "//"):
				segs.add(segment{n + 1, strings.TrimLeft(l[i+2:], "/ \t")})
				i = len(l)
			case o.slashes && strings.HasPrefix(l[i:], "/*"):
				inBlock = true
				i += 2
			default:
				if o.yaml && ys.step(l, i) {
					yBlock = true
					yBlockIndent = nodeIndent(l)
				}
				i++
			}
		}
		if uncAt >= 0 {
			// A string that closed here may not be one (a quote nested in $( ) or
			// ${ }, $'..', a Ruby literal, a YAML continuation line): the first #
			// after it, whatever precedes the #, is read as a comment too, so a
			// guess about a quote cannot hide a claim. The cost is a false refusal
			// on a # inside a real string that carries a claim word.
			if h := commentStart(o, l[uncAt:]); h >= 0 {
				addHash(uncAt + h)
			}
		}
		if openQ != 0 {
			inStr = openQ
		}
		if inBlock && len(l) == 0 {
			segs.add(segment{n + 1, ""})
		}
		if len(fs) > 0 && !fs[len(fs)-1].field && !fcont {
			// The text of an f-string that neither closes nor continues.
			if problem == "" {
				problem = fmt.Sprintf("line %d has a string that does not close on its line", n+1)
			}
			fs = nil
		}
	}
	if len(fs) > 0 && problem == "" {
		problem = "the file ends inside an f-string"
	}
	if inTriple != "" && problem == "" {
		problem = "the file ends inside a multi-line string"
	}
	return segs.all(), str, problem
}

// uncertainSpan reports whether the quoted span l[i:end], which the lexer read as
// a string, may not be one, so that the # after it must be read too:
//   - shell: a double-quoted span holding $(, ${ or a backquote, whose command or
//     expansion is parsed recursively (POSIX 2.2.3), so an inner quote is not the
//     close; and a single quote right after a dollar sign, the dollar-single-quote
//     form where a backslash escapes the quote (POSIX 2024, 2.2.4);
//   - Ruby (TOML): any quote on a line that holds a /, a % or a ?, which may open a
//     regexp /a'b/, a %q(it's) or %w[don't] literal or a ?' character literal
//     (Ruby syntax, literals), none of which is a string the lexer follows;
//   - YAML: a quote that starts a line, or that follows only indicators and node
//     properties on a line that may continue a multi-line plain scalar (YAML 1.2.2
//     7.3.3, s-ns-plain-next-line), where a quote is a plain character;
func uncertainSpan(o hashOpts, l string, i, end int, yCont bool) bool {
	switch {
	case o.yaml:
		return strings.TrimLeft(l[:i], " \t") == "" || yCont
	case o.slashes && o.anyHash && !o.triple:
		// HCL: a template ${ } or %{ } nests quotes (HCL spec, "Templates").
		return strings.Contains(l, "${") || strings.Contains(l, "%{")
	case o.anyHash && !o.slashes && !o.triple:
		// Ruby and TOML: a literal the lexer does not follow may be on the line. A
		// regexp /a'b/, %q(it's), %w[don't], ?' ; a #{ } interpolation, which nests
		// quotes; a $' or $" global; a TOML '''..''' or """.."""  string.
		return strings.ContainsAny(l, "/%?$`") || strings.Contains(l, "#{") ||
			strings.Contains(l, `"""`) || strings.Contains(l, "'''")
	case o.shellOps:
		if l[i] == '\'' {
			return i > 0 && l[i-1] == '$'
		}
		s := l[i:end]
		return strings.Contains(s, "$(") || strings.Contains(s, "${") || strings.Contains(s, "`")
	}
	return false
}

// commentStart is where the first comment opener of s is: a # and, in HCL, a //
// or a /*. It is -1 when there is none.
func commentStart(o hashOpts, s string) int {
	h := strings.IndexByte(s, '#')
	if o.slashes {
		for _, m := range []string{"//", "/*"} {
			if j := strings.Index(s, m); j >= 0 && (h < 0 || j < h) {
				h = j
			}
		}
	}
	return h
}

// yamlStep reports whether line l may continue a multi-line plain scalar that an
// earlier line opened (YAML 1.2.2 7.3.3), and returns the state for the next line:
// the indentation l must exceed, or yNone. The scalar is judged from the line that
// OPENED it, not from the previous line, and stays open across continuation lines.
// A sibling list item, or the first item under "key:", is not a continuation.
func yamlStep(s *yamlCont, l string) bool {
	ind, blank := indentOf(l)
	if blank {
		return false
	}
	if s.blk != yNone {
		if ind > s.blk {
			return false // block scalar content: the lexer reads it as text
		}
		s.blk = yNone
	}
	// Inside a flow collection ([ ] or { }) indentation means nothing (YAML 1.2.2
	// 7.3.3): every line goes on the scalar before it, and no line opens a node. A
	// plain scalar that held the bracket as text goes on after the collection, so
	// base is kept.
	inFlow := s.flow > 0 || s.q != 0
	s.flowScan(l)
	if inFlow {
		return true
	}
	cont := s.base != yNone && ind > s.base
	t := l
	if h := yamlCommentCut(t); h >= 0 {
		t = t[:h]
	}
	t = strings.TrimRight(t, " \t")
	body := strings.TrimLeft(t, " \t")
	if body == "" || strings.HasPrefix(body, "#") {
		s.base = yNone // a comment line ends the scalar
		return cont
	}
	if cont {
		return true // inside a plain scalar every word is text
	}
	// The enclosing nodes: openers (a key or a "- " entry) shallower than this line.
	for len(s.open) > 0 && s.open[len(s.open)-1] >= ind {
		s.open = s.open[:len(s.open)-1]
	}
	opener := strings.Contains(body, ": ") || strings.HasSuffix(body, ":") || body == "-" || strings.HasPrefix(body, "- ")
	parent := -1 // top level, or unknown: the scalar continues at any indentation
	if len(s.open) > 0 {
		parent = s.open[len(s.open)-1]
	}
	if opener {
		s.open = append(s.open, ind)
	}
	s.base = yNone
	if !yamlOpensPlain(t) {
		if w := t[strings.LastIndexAny(t, " \t")+1:]; blockHeader(w) {
			// A block scalar: its content is deeper than the key that owns it, which
			// sits after any leading "- " entries.
			s.blk = ind
			if strings.Contains(body, ": ") {
				s.blk = ind + yamlDashWidth(body)
			}
		}
		return false
	}
	// A key or a "- " entry continues deeper than its own indentation; a bare
	// scalar continues deeper than the node that encloses it (YAML 1.2.2 8.2.3),
	// not than the line that opened it.
	if opener {
		s.base = ind
	} else {
		s.base = parent
	}
	return false
}

// yamlCommentCut returns the index of the first " #" of l that is outside a
// quoted span (a quote opens one only where a scalar starts, blockScalarStart),
// or -1. A quoted key such as `"a: #": b` holds its " #" as text (YAML 1.2.2 7.3).
func yamlCommentCut(l string) int {
	for i := 0; i < len(l); i++ {
		switch c := l[i]; c {
		case ' ':
			if i+1 < len(l) && l[i+1] == '#' {
				return i
			}
		case '\'', '"':
			if !blockScalarStart(l[:i]) {
				continue
			}
			j := closeFlowQuote(l, i+1, c)
			if j < 0 {
				return -1 // the span goes on after this line: the rest is text
			}
			i = j - 1
		}
	}
	return -1
}

// yamlCont is the state yamlStep carries: the indentation a plain scalar still
// open must be exceeded by, and the indentations of the enclosing openers.
type yamlCont struct {
	base int
	blk  int // a block scalar is open: its content is deeper than this
	open []int
	flow int  // unquoted [ and { minus ] and } so far: above 0 is flow context
	q    byte // a quote opened inside flow context and not closed yet
}

func newYamlCont() *yamlCont { return &yamlCont{base: yNone, blk: yNone} }

// flowScan counts the brackets of l that are not in a quoted span and not in a
// comment. In block context (depth 0) a quote opens a span only where a scalar
// starts (blockScalarStart: YAML 1.2.2 7.3.1 and 7.3.2, a quote inside a plain
// scalar is text, so a bracket after it still counts); inside flow context the
// quote opens a span only where a node starts (flowScalarStart: a quote inside a
// plain value such as "{a: b 'c" is text). An unclosed
// quote is carried to the next line only inside flow context, where a quoted
// scalar may span lines. A closer never takes the depth below 0. A document
// marker (docMarker: "---" or "..." in column 0 followed by a blank or the end
// of the line) resets the depth and the quote; "---x" is a plain scalar.
func (s *yamlCont) flowScan(l string) {
	if docMarker(l) {
		s.flow, s.q = 0, 0
	}
	i, spanEnd := 0, -2 // spanEnd: the index after the last quoted span closed on this line
	if s.q != 0 {
		j := closeFlowQuote(l, 0, s.q)
		if j < 0 {
			return
		}
		s.q, i, spanEnd = 0, j, j
	}
	for ; i < len(l); i++ {
		switch c := l[i]; c {
		case '[', '{':
			s.flow++
		case ']', '}':
			if s.flow > 0 {
				s.flow--
			}
		case '#':
			if i == 0 || l[i-1] == ' ' || l[i-1] == '\t' {
				return
			}
		case '\'', '"':
			if s.flow == 0 && !blockScalarStart(l[:i]) || s.flow > 0 && !flowScalarStart(l[:i], spanEnd == i-1) {
				continue // a quote inside a plain scalar is text
			}
			j := closeFlowQuote(l, i+1, c)
			if j < 0 {
				if s.flow > 0 {
					s.q = c
				}
				return
			}
			i, spanEnd = j-1, j
		}
	}
}

// blockScalarStart reports whether a node starts right after pre, in block
// context: nothing before it, or the last word is a "- " or "? " indicator, a key
// ending in ":", or a node property (an anchor or a tag).
func blockScalarStart(pre string) bool {
	if pre != "" && pre[len(pre)-1] != ' ' && pre[len(pre)-1] != '\t' {
		return false
	}
	p := strings.TrimRight(pre, " \t")
	if p == "" {
		return true
	}
	w := p[strings.LastIndexAny(p, " \t")+1:]
	if w == "-" || w == "?" || w[0] == '&' || w[0] == '!' {
		// An indicator or a property only counts where a node starts: "a &x 'b" is text.
		return blockScalarStart(p[:len(p)-len(w)])
	}
	return strings.HasSuffix(w, ":")
}

// flowScalarStart reports whether a node starts right after pre, in flow context
// (YAML 1.2.2 7.4): nothing before it, a "[", "{" or "," right before it, a ":"
// that is itself a node start (after a blank, a bracket, a comma, or adj: the
// ":" follows a closed quoted span), or after blanks a ":" or "," or a "?"
// indicator or a node property that itself sits at a node start. A quote after a
// plain word ("b 'c", "a:'b", "b &x 'c") is text.
func flowScalarStart(pre string, adj bool) bool {
	if pre == "" {
		return true
	}
	last := pre[len(pre)-1]
	if last == ':' {
		return len(pre) == 1 || adj || strings.IndexByte("[{, \t", pre[len(pre)-2]) >= 0
	}
	if strings.IndexByte("[{,", last) >= 0 {
		return true
	}
	if last != ' ' && last != '\t' {
		return false
	}
	p := strings.TrimRight(pre, " \t")
	if p == "" || strings.IndexByte("[{,:", p[len(p)-1]) >= 0 {
		return true
	}
	w := p[strings.LastIndexAny(p, " \t[{,")+1:]
	if w == "?" || w[0] == '&' || w[0] == '!' {
		return flowScalarStart(p[:len(p)-len(w)], false)
	}
	return false
}

// closeFlowQuote returns the index after the quote q that closes a span whose text
// starts at from, or -1 when the line ends first. ” is an escape in a single
// quoted span, a backslash in a double quoted one.
func closeFlowQuote(l string, from int, q byte) int {
	for i := from; i < len(l); i++ {
		switch {
		case q == '"' && l[i] == '\\':
			i++
		case l[i] == q && q == '\'' && i+1 < len(l) && l[i+1] == '\'':
			i++
		case l[i] == q:
			return i + 1
		}
	}
	return -1
}

// yamlDashWidth is the width of the leading "- " entries of body.
func yamlDashWidth(body string) int {
	n := 0
	for strings.HasPrefix(body[n:], "- ") {
		n += 2
		for n < len(body) && body[n] == ' ' {
			n++
		}
	}
	return n
}

// yNone is the yamlStep state of a line that opens no plain scalar.
const yNone = -2

// yamlOpensPlain reports whether the line t (no comment, no trailing blank) ends
// in plain text that a following line may continue: it does not end in a key's
// colon, and its last word is not an indicator or a block scalar header in value
// position (after nothing, a colon, or only indicators and node properties). The
// same word inside a plain scalar (a |, x >y, a >2) is text.
func yamlOpensPlain(t string) bool {
	if strings.HasSuffix(t, ":") {
		return false
	}
	i := strings.LastIndexAny(t, " \t") + 1
	w, before := t[i:], strings.TrimRight(t[:i], " \t")
	if w == "-" || w == "?" || w == "[" || w == "{" || blockHeader(w) {
		if before == "" || strings.HasSuffix(before, ":") || yamlIndicatorsOnly(before) {
			return false
		}
	}
	return true
}

// blockHeader reports whether w is a block scalar header: | or > with an optional
// indentation digit 1-9 and an optional chomping + or -, in either order (YAML
// 1.2.2 8.1.1).
func blockHeader(w string) bool {
	if w == "" || (w[0] != '|' && w[0] != '>') {
		return false
	}
	digit, chomp := false, false
	for _, c := range []byte(w[1:]) {
		switch {
		case c >= '1' && c <= '9' && !digit:
			digit = true
		case (c == '+' || c == '-') && !chomp:
			chomp = true
		default:
			return false
		}
	}
	return true
}

// yamlIndicatorsOnly reports whether s holds nothing but YAML indicators and node
// properties: - ? : , [ { and &anchor !tag. A quote after them starts a quoted
// scalar when the line starts a node, and is a plain character when the line
// continues a multi-line plain scalar (YAML 1.2.2 7.3.3), which a line cannot tell.
func yamlIndicatorsOnly(s string) bool {
	for {
		s = strings.TrimLeft(s, " \t")
		switch {
		case s == "":
			return true
		case strings.HasPrefix(s, "["), strings.HasPrefix(s, "{"), strings.HasPrefix(s, ","):
			s = s[1:]
		case strings.HasPrefix(s, "-"), strings.HasPrefix(s, "?"), strings.HasPrefix(s, ":"):
			rest := s[1:]
			if rest != "" && strings.TrimLeft(rest, " \t") == rest {
				return false
			}
			s = rest
		case strings.HasPrefix(s, "&"), strings.HasPrefix(s, "!"):
			// a node property runs to the next blank
			s = strings.TrimLeftFunc(s, func(r rune) bool { return r != ' ' && r != '\t' })
		default:
			return false
		}
	}
}

// rbBegin and rbEnd say whether l is a Ruby =begin or =end line: the marker is
// in column 0 and is followed by a blank or the end of the line.
func rbBegin(l string) bool { return rbMarker(l, "=begin") }
func rbEnd(l string) bool   { return rbMarker(l, "=end") }
func rbMarker(l, m string) bool {
	return strings.HasPrefix(l, m) && (len(l) == len(m) || l[len(m)] == ' ' || l[len(m)] == '\t')
}

// closeIn returns the length of s up to and including the quote q that closes a
// string held open from an earlier line, or -1. A single quote has no escape
// (POSIX 2.2.2); a double quote has the backslash (2.2.3).
func closeIn(s string, q byte) int {
	if q == '\'' {
		if e := strings.IndexByte(s, '\''); e >= 0 {
			quoteScans += e + 1
			return e + 1
		}
		quoteScans += len(s)
		return -1
	}
	for j := 0; j < len(s); j++ {
		switch s[j] {
		case '\\':
			j++
		case q:
			quoteScans += j + 1
			return j + 1
		}
	}
	quoteScans += len(s)
	return -1
}

// oddBackslashEnd reports whether l ends in a backslash that no other backslash
// escapes.
func oddBackslashEnd(l string) bool {
	n := 0
	for i := len(l) - 1; i >= 0 && l[i] == '\\'; i-- {
		n++
	}
	return n%2 == 1
}

// pyKeywords are the words after which a string can start with no space.
var pyKeywords = map[string]bool{
	"and": true, "as": true, "assert": true, "await": true, "case": true,
	"del": true, "elif": true, "else": true, "except": true, "for": true,
	"from": true, "if": true, "import": true, "in": true, "is": true,
	"match": true, "not": true, "or": true, "raise": true, "return": true,
	"while": true, "with": true, "yield": true,
}

// fframe is one level of an f-string being read: its text (the quote q that
// closes it) or one of its replacement fields.
type fframe struct {
	q     byte
	field bool
	paren int  // ( and [ open in the field: a : inside them starts no format spec
	spec  bool // after the : of a format spec, where only { and } matter
}

// fstringStep reads one step of an f-string at l[i] and returns the next index.
// Python 3.12 (PEP 701) lets a replacement field hold the quote that closes the
// f-string, strings of every quote, nested f-strings, comments and line breaks,
// so a field is read as code and the text around it as text; {{ and }} are
// literal braces. A string in a field that does not close on its line, or a
// triple-quoted one, is not understood and sets problem.
func fstringStep(fs *[]fframe, l string, i, line int, segs *segList, fcont *bool, problem *string) int {
	top := &(*fs)[len(*fs)-1]
	c := l[i]
	if !top.field {
		switch {
		case c == '\\':
			if i+1 >= len(l) {
				*fcont = true
			}
			return i + 2
		case c == '{' && i+1 < len(l) && l[i+1] == '{':
			return i + 2
		case c == '{':
			*fs = append(*fs, fframe{field: true})
		case c == top.q:
			*fs = (*fs)[:len(*fs)-1]
		}
		return i + 1
	}
	switch {
	case c == '}':
		*fs = (*fs)[:len(*fs)-1]
	case c == '{':
		*fs = append(*fs, fframe{field: true})
	case top.spec:
	case c == '#':
		segs.add(segment{line, strings.TrimLeft(l[i:], "# \t")})
		return len(l)
	case c == '(' || c == '[':
		top.paren++
	case c == ')' || c == ']':
		if top.paren > 0 {
			top.paren--
		}
	case c == ':' && top.paren == 0:
		top.spec = true
	case c == '"' || c == '\'':
		triple := strings.HasPrefix(l[i:], strings.Repeat(string(c), 3))
		if _, f := pyPrefix(l, i); f && !triple {
			*fs = append(*fs, fframe{q: c})
			return i + 1
		}
		end, closed := skipQuoted(l, i)
		if !closed || triple {
			if *problem == "" {
				*problem = fmt.Sprintf("line %d has a string in an f-string field that is not understood", line)
			}
			*fs = nil
			return len(l)
		}
		return end
	}
	return i + 1
}

// indexTriple is the index of the first unescaped d (a """ or ”') in s, or -1.
func indexTriple(s, d string) int {
	for j := 0; j < len(s); j++ {
		if s[j] == '\\' {
			j++
		} else if strings.HasPrefix(s[j:], d) {
			return j
		}
	}
	return -1
}

// quoteIndex is 0 for ", 1 for ' and -1 for any other byte.
func quoteIndex(c byte) int {
	switch c {
	case '"':
		return 0
	case '\'':
		return 1
	}
	return -1
}

func isWord(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

var (
	htmlOpen  = regexp.MustCompile(`<!--|\{\{-?\s*/\*`)
	closeHTML = regexp.MustCompile(`-->`)
	closeHugo = regexp.MustCompile(`\*/\s*-?\}\}`)
)

// lexHTML reads <!-- --> and Hugo or Go template {{/* */}} comments, which may
// span lines.
func lexHTML(lines lineSeq, segs *segList) {
	var closer *regexp.Regexp
	for n, l := range lines {
		i := 0
		for i <= len(l) {
			if closer == nil {
				loc := htmlOpen.FindStringIndex(l[i:])
				if loc == nil {
					break
				}
				closer = closeHugo
				if l[i+loc[0]] == '<' {
					closer = closeHTML
				}
				i += loc[1]
			}
			loc := closer.FindStringIndex(l[i:])
			if loc == nil {
				segs.add(segment{n + 1, strings.TrimSpace(l[i:])})
				break
			}
			segs.add(segment{n + 1, strings.TrimSpace(l[i : i+loc[0]])})
			i += loc[1]
			closer = nil
		}
	}
}
