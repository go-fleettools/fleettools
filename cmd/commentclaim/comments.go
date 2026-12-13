package main

import (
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

// A block is a run of segments on consecutive lines: one comment as a reader
// sees it, however it is spelled.
type block struct {
	segs []segment
}

// kindOf names the comment syntax of a file from its name: "c" (// and /* */),
// "hash" (# after a blank), "py" (# anywhere outside a string, and triple-quoted
// strings), "hcl" (# anywhere, // and /* */), "html" (<!-- --> and {{/* */}}), "md" (Markdown: every line is
// text, and only the dependency-count rule reads it), or "" for a file that is
// not read.
func kindOf(name string) string {
	base := path.Base(name)
	switch base {
	case "Makefile", "Dockerfile", "Justfile":
		return "hash"
	}
	switch strings.ToLower(path.Ext(base)) {
	case ".go", ".c", ".h", ".cc", ".cpp", ".hpp", ".js", ".mjs", ".ts", ".tsx", ".rs", ".java", ".swift", ".kt":
		return "c"
	case ".hcl", ".tf", ".tfvars":
		return "hcl"
	case ".py":
		return "py"
	case ".yml", ".yaml", ".sh", ".bash", ".zsh", ".toml", ".rb", ".mk", ".bats":
		return "hash"
	case ".md":
		return "md"
	case ".html", ".htm", ".gohtml", ".tmpl", ".tpl", ".xml", ".svg":
		return "html"
	}
	return ""
}

// blocksOf lexes src as the syntax kind and groups the comment text into blocks.
func blocksOf(kind string, src []byte) []block {
	lines := strings.Split(string(src), "\n")
	var segs []segment
	switch kind {
	case "c":
		segs = lexC(lines)
	case "hash":
		segs = lexHash(lines)
	case "hcl":
		segs = lexHCL(lines)
	case "py":
		segs, _ = lexPython(lines)
	case "html":
		segs = lexHTML(lines)
	case "md":
		for n, l := range lines {
			if t := strings.TrimSpace(l); t != "" {
				segs = append(segs, segment{n + 1, t})
			}
		}
	}
	var out []block
	for _, s := range sameLine(segs) {
		n := len(out)
		if n > 0 {
			last := out[n-1].segs[len(out[n-1].segs)-1]
			if s.line == last.line+1 {
				out[n-1].segs = append(out[n-1].segs, s)
				continue
			}
		}
		out = append(out, block{segs: []segment{s}})
	}
	return out
}

// sameLine merges the segments that share a source line into one, joining each
// run once: appending to a growing string per segment copies it every time, which
// is quadratic on a line (minified code) holding millions of comments.
func sameLine(segs []segment) []segment {
	var out []segment
	for i := 0; i < len(segs); {
		j := i + 1
		for j < len(segs) && segs[j].line == segs[i].line {
			j++
		}
		s := segs[i]
		if j > i+1 {
			parts := make([]string, 0, j-i)
			for _, p := range segs[i:j] {
				parts = append(parts, p.text)
			}
			s.text = strings.Join(parts, " ")
		}
		out = append(out, s)
		i = j
	}
	return out
}

// skipQuoted returns the index just past the string literal that opens at
// l[i], on this line only, and whether it closed there. An unterminated
// literal ends at the line.
func skipQuoted(l string, i int) (int, bool) {
	q := l[i]
	for j := i + 1; j < len(l); j++ {
		if l[j] == '\\' && q != '`' {
			j++
		} else if l[j] == q {
			return j + 1, true
		}
	}
	return len(l), false
}

// lexC reads // and /* */ comments, skipping "…", rune literals and raw `…`
// strings, which may span lines.
func lexC(lines []string) []segment {
	segs, _ := lexCStr(lines)
	return segs
}

// lexCStr is lexC that also returns the lines (1-based) that begin inside a
// raw string: the Go specification ("String literals") lets a raw string span
// lines, and what it holds is text, not code.
func lexCStr(lines []string) ([]segment, map[int]bool) {
	var segs []segment
	str := map[int]bool{}
	inBlock, inRaw := false, false
	for n, l := range lines {
		if inRaw {
			str[n+1] = true
		}
		i := 0
		for i < len(l) {
			switch {
			case inBlock:
				end := strings.Index(l[i:], "*/")
				if end < 0 {
					segs = append(segs, segment{n + 1, strings.Trim(l[i:], "* \t")})
					i = len(l)
				} else {
					segs = append(segs, segment{n + 1, strings.Trim(l[i:i+end], "* \t")})
					i += end + 2
					inBlock = false
				}
			case inRaw:
				end := strings.IndexByte(l[i:], '`')
				if end < 0 {
					i = len(l)
				} else {
					i += end + 1
					inRaw = false
				}
			case l[i] == '`':
				if end := strings.IndexByte(l[i+1:], '`'); end < 0 {
					inRaw = true
					i = len(l)
				} else {
					i += end + 2
				}
			case l[i] == '"':
				i, _ = skipQuoted(l, i)
			case l[i] == '\'' && (i+2 < len(l) && l[i+2] == '\'' || i+1 < len(l) && l[i+1] == '\\'):
				i, _ = skipQuoted(l, i)
			case strings.HasPrefix(l[i:], "//"):
				segs = append(segs, segment{n + 1, strings.TrimLeft(l[i+2:], "/ \t")})
				i = len(l)
			case strings.HasPrefix(l[i:], "/*"):
				inBlock = true
				i += 2
			default:
				i++
			}
		}
		if inBlock && len(l) == 0 {
			segs = append(segs, segment{n + 1, ""})
		}
	}
	return segs, str
}

// stringLines returns the lines (1-based) of src that begin inside a
// multi-line string: a Go raw string, a Python triple-quoted string.
func stringLines(kind string, src []byte) map[int]bool {
	lines := strings.Split(string(src), "\n")
	switch kind {
	case "c":
		_, s := lexCStr(lines)
		return s
	case "py":
		_, s := lexPython(lines)
		return s
	}
	return nil
}

// lexHash reads # comments: at the start of a line or after a blank, outside
// single-line quotes (so $#, ${#x} and a URL fragment are not comments).
func lexHash(lines []string) []segment {
	segs, _ := lexHashLike(lines, hashOpts{})
	return segs
}

// lexHCL reads what HCL accepts: # and // to the end of the line, and /* */.
// The HCL native syntax specification (comments) starts a # comment wherever a
// token could start, so a # after a non-blank byte is one.
func lexHCL(lines []string) []segment {
	segs, _ := lexHashLike(lines, hashOpts{slashes: true, anyHash: true})
	return segs
}

// lexPython reads # comments, which Python's lexical analysis ("Comments")
// starts at any # outside a string literal, and the triple-quoted strings
// ("String and Bytes literals") that span lines. It also returns the lines
// that begin inside such a string.
func lexPython(lines []string) ([]segment, map[int]bool) {
	return lexHashLike(lines, hashOpts{anyHash: true, triple: true})
}

// hashOpts says what a #-comment language adds to the base rules: slashes is
// // and /* */, anyHash a # anywhere outside a string, triple the multi-line
// """ and ”' strings.
type hashOpts struct{ slashes, anyHash, triple bool }

// lexHashLike returns the comment segments and the lines (1-based) that begin
// inside a multi-line string.
func lexHashLike(lines []string, o hashOpts) ([]segment, map[int]bool) {
	var segs []segment
	str := map[int]bool{}
	inBlock := false
	inTriple := ""
	for n, l := range lines {
		if inTriple != "" {
			str[n+1] = true
		}
		// failed[q] is set when a q opened and never closed on this line. Every
		// later q of the line lies inside that scan, which found no closer, so it
		// cannot close either: skipping the scan keeps the line linear.
		var failed [2]bool
		for i := 0; i < len(l); {
			if inTriple != "" {
				end := indexTriple(l[i:], inTriple)
				if end < 0 {
					break
				}
				i += end + 3
				inTriple = ""
				continue
			}
			if o.triple && (strings.HasPrefix(l[i:], `"""`) || strings.HasPrefix(l[i:], "'''")) {
				inTriple = l[i : i+3]
				i += 3
				continue
			}
			if inBlock {
				end := strings.Index(l[i:], "*/")
				if end < 0 {
					segs = append(segs, segment{n + 1, strings.Trim(l[i:], "* \t")})
					break
				}
				segs = append(segs, segment{n + 1, strings.Trim(l[i:i+end], "* \t")})
				i += end + 2
				inBlock = false
				continue
			}
			// A quote that never closes on its line, or a ' after a letter or
			// digit (an apostrophe: "it's"), is a character and not a string, so
			// it does not hide the comment after it.
			end, closed := 0, false
			if q := quoteIndex(l[i]); q >= 0 && !failed[q] {
				end, closed = skipQuoted(l, i)
				failed[q] = !closed
			}
			switch {
			case closed && !(l[i] == '\'' && i > 0 && isWord(l[i-1])):
				i = end
			case l[i] == '#' && (o.anyHash || i == 0 || l[i-1] == ' ' || l[i-1] == '\t'):
				segs = append(segs, segment{n + 1, strings.TrimLeft(l[i:], "# \t")})
				i = len(l)
			case o.slashes && strings.HasPrefix(l[i:], "//"):
				segs = append(segs, segment{n + 1, strings.TrimLeft(l[i+2:], "/ \t")})
				i = len(l)
			case o.slashes && strings.HasPrefix(l[i:], "/*"):
				inBlock = true
				i += 2
			default:
				i++
			}
		}
		if inBlock && len(l) == 0 {
			segs = append(segs, segment{n + 1, ""})
		}
	}
	return segs, str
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
func lexHTML(lines []string) []segment {
	var segs []segment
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
				segs = append(segs, segment{n + 1, strings.TrimSpace(l[i:])})
				break
			}
			segs = append(segs, segment{n + 1, strings.TrimSpace(l[i : i+loc[0]])})
			i += loc[1]
			closer = nil
		}
	}
	return segs
}
