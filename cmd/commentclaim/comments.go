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
// "hash" (#), "hcl" (#, // and /* */), "html" (<!-- --> and {{/* */}}), "md" (Markdown: every line is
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
	case ".yml", ".yaml", ".sh", ".bash", ".zsh", ".toml", ".py", ".rb", ".mk", ".bats":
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
	var segs []segment
	inBlock, inRaw := false, false
	for n, l := range lines {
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
	return segs
}

// lexHash reads # comments: at the start of a line or after a blank, outside
// single-line quotes (so $#, ${#x} and a URL fragment are not comments).
func lexHash(lines []string) []segment { return lexHashLike(lines, false) }

// lexHCL reads what HCL accepts: # and // to the end of the line, and /* */.
func lexHCL(lines []string) []segment { return lexHashLike(lines, true) }

func lexHashLike(lines []string, slashes bool) []segment {
	var segs []segment
	inBlock := false
	for n, l := range lines {
		// failed[q] is set when a q opened and never closed on this line. Every
		// later q of the line lies inside that scan, which found no closer, so it
		// cannot close either: skipping the scan keeps the line linear.
		var failed [2]bool
		for i := 0; i < len(l); {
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
			case l[i] == '#' && (i == 0 || l[i-1] == ' ' || l[i-1] == '\t'):
				segs = append(segs, segment{n + 1, strings.TrimLeft(l[i:], "# \t")})
				i = len(l)
			case slashes && strings.HasPrefix(l[i:], "//"):
				segs = append(segs, segment{n + 1, strings.TrimLeft(l[i+2:], "/ \t")})
				i = len(l)
			case slashes && strings.HasPrefix(l[i:], "/*"):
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
	return segs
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
