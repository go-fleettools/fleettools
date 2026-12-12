package main

// The veto's reading of a comment as GitHub RENDERS it. A comment is untrusted
// input, and the person who writes a DEFECT writes it in whatever shape the
// renderer shows as a verdict: an escaped or full-width colon, a zero-width
// character, a look-alike letter, a tag or a code span around the key, an
// indented or fenced line, a label word before the key, a heading, an emoji, a
// bracket or a quote before the word, a value on the next line or in the next
// table cell. The approval reads none of this (it stays line 1 of the merge
// gate's own format); the veto folds the text first and then fails CLOSED.
//
// The rule of the value (round 7): a line whose key is "verdict" (any
// decoration) is a verdict line, and its value must be EXACTLY an approving word
// (MERGE-OK, MERGE, SOUND, APPROVE), optionally followed by "at <hex>"; any other
// value, a word we do not know, a phrase, an emoji, prose, vetoes. There is no
// "prose that happens to follow the word verdict" any more: it cannot be told
// from "Verdict: ❌ DEFECT" by a grammar of words.
//
// The only forgiveness (only in a comment whose line 1 approves the head, and
// only for an UNBOUND hit) is for a quotation of an earlier round, which is
// "soft": a block quote, a closed code fence (opened by at most 3 spaces of
// indent, CommonMark 4.5), a cell of a real GFM table (a header row, a delimiter
// row of the same width, rows below it: a bare "|" is no table), or a line whose
// key is preceded by a word that dates it (previous, prior, earlier, former, old,
// past, last, superseded, optionally "round N"): "Previous verdict: DEFECT
// (round 6), now fixed." is history, not this round's word.
//
// Cost: the text is folded once and every line is cleaned once, so a body of
// maxReviewBody bytes costs O(len): the value of a key with nothing after it is
// read from a memoised next line, never re-cleaned per cell.
//
// References (opened 2026-12-11; TR39 not opened, the confusable list below is a
// minimal, extendable one):
//
//	https://spec.commonmark.org/0.31.2/  (list items, fenced code blocks, backslash escapes, entities, raw HTML)
//	https://github.github.com/gfm/#tables-extension-
//	https://docs.github.com/en/get-started/writing-on-github/getting-started-with-writing-and-formatting-on-github/basic-writing-and-formatting-syntax
//	https://unicode.org/reports/tr15/    (NFKC: full-width and no-break forms fold to ASCII)

import (
	"html"
	"regexp"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// confusables maps the letters of other scripts that render like a Latin one.
var confusables = map[rune]rune{
	'а': 'a', 'е': 'e', 'о': 'o', 'р': 'p', 'с': 'c', 'у': 'y', 'х': 'x',
	'і': 'i', 'ј': 'j', 'ѕ': 's', 'к': 'k', 'м': 'm', 'т': 't', 'н': 'h', 'в': 'b',
	'А': 'A', 'В': 'B', 'Е': 'E', 'К': 'K', 'М': 'M', 'Н': 'H', 'О': 'O', 'Р': 'P',
	'С': 'C', 'Т': 'T', 'Х': 'X', 'І': 'I', 'Ѕ': 'S', 'Ј': 'J',
	'ο': 'o', 'ν': 'v', 'ρ': 'p', 'τ': 't', 'ι': 'i', 'κ': 'k', 'ε': 'e',
	'Α': 'A', 'Β': 'B', 'Ε': 'E', 'Η': 'H', 'Ι': 'I', 'Κ': 'K', 'Μ': 'M', 'Ν': 'N',
	'Ο': 'O', 'Ρ': 'P', 'Τ': 'T', 'Υ': 'Y', 'Χ': 'X',
	'ı': 'i', 'ɩ': 'i', 'ԁ': 'd', 'ɡ': 'g', 'ӏ': 'l', 'ɑ': 'a', 'г': 'r', 'ѵ': 'v', 'Ѵ': 'V',
}

// colons are the characters that render as a colon and that NFKC leaves alone.
var colons = map[rune]bool{
	'∶': true, // U+2236 RATIO
	'꞉': true, // U+A789 MODIFIER LETTER COLON
	'ː': true, // U+02D0 MODIFIER LETTER TRIANGULAR COLON
	'։': true, // U+0589 ARMENIAN FULL STOP
	'׃': true, // U+05C3 HEBREW PUNCTUATION SOF PASUQ
	'⁚': true, // U+205A TWO DOT PUNCTUATION
}

// invisible are the characters that render as nothing and are not category Cf.
func invisible(r rune) bool {
	switch r {
	case 0x034F, // COMBINING GRAPHEME JOINER
		0x115F, 0x1160, // HANGUL CHOSEONG / JUNGSEONG FILLER
		0x17B4, 0x17B5, // KHMER INHERENT VOWELS
		0x3164, 0xFFA0: // HANGUL FILLER, HALFWIDTH HANGUL FILLER
		return true
	}
	return unicode.Is(unicode.Variation_Selector, r) || unicode.Is(unicode.Cf, r)
}

var (
	// reTag is a raw HTML open or close tag as CommonMark 6.6 defines it: a name
	// follows the "<" at once and the attributes are well formed. "n < 4" and
	// "x <3 ... > 2" are text: the characters between them stay.
	reTag    = regexp.MustCompile(`</?[A-Za-z][A-Za-z0-9-]*(?:[ \t]+[A-Za-z_:][A-Za-z0-9_.:-]*(?:[ \t]*=[ \t]*(?:[^ \t"'=<>` + "`" + `\n]+|'[^'\n]*'|"[^"\n]*"))?)*[ \t]*/?>`)
	reEscape = regexp.MustCompile("\\\\([!-/:-@\\[-`{-~])")
	// reVerdictKey: the key "verdict", up to 4 closing decorations, then a colon,
	// or a dash set off by a space. Group 1 is the key (its start dates the
	// prefix), group 2 the value.
	reVerdictKey = regexp.MustCompile("(?i)(?:^|[^a-z])(verdict)[ \t\"'`*_~)\\]>]{0,4}(?::|[—–-][ \t])[ \t]*(.*)$")
	// reVerdictEnd: the key at the end of a cell or line, its value being next.
	reVerdictEnd = regexp.MustCompile("(?i)(?:^|[^a-z])(verdict)[ \t\"'`*_~)\\]>]*:?$")
	reHistory    = regexp.MustCompile(`(?i)(?:^|[^a-z])(?:previous|prior|earlier|former|old|past|last|superseded)(?:[ \t]+round(?:[ \t]*[0-9]+)?)?[ \t]*$`)
	reBoundVal   = regexp.MustCompile(`^([A-Za-z][A-Za-z-]*)[ \t]+at[ \t]+([0-9A-Fa-f]+)\b`)
	reDelimCell  = regexp.MustCompile(`^:?-+:?$`)
	reMarkup     = strings.NewReplacer("`", "", "~", "")
)

// foldText makes a comment read the way it renders: entities and escapes
// resolved, NFKC applied, format and invisible characters dropped, other colons
// mapped to ":", look-alike letters mapped, comment delimiters and raw HTML tags
// removed (their content stays: a verdict written inside one is an attempt).
func foldText(body string) string {
	s := norm.NFKC.String(html.UnescapeString(body))
	s = strings.Map(func(r rune) rune {
		if invisible(r) {
			return -1
		}
		if colons[r] {
			return ':'
		}
		if m, ok := confusables[r]; ok {
			return m
		}
		if r == 0x2800 { // BRAILLE PATTERN BLANK renders as a blank
			return ' '
		}
		if unicode.IsSpace(r) && r != '\n' && r != '\r' {
			return ' '
		}
		return r
	}, s)
	s = strings.NewReplacer("<!--", " ", "-->", " ").Replace(s)
	s = reTag.ReplaceAllString(s, "")
	return reEscape.ReplaceAllString(s, "$1")
}

// splitLines splits on LF, CR and CRLF and KEEPS the blank lines.
func splitLines(s string) []string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.Split(strings.ReplaceAll(s, "\r", "\n"), "\n")
}

// foldHit is one verdict found by foldedVerdicts. word is the first word of the
// value when the value is "WORD" or "WORD at HEX", else the whole value in upper
// case (which is never an approving word). soft marks a hit that sits in a
// closed code fence, a block quote, a cell of a real table or behind a dating
// label: places where a reviewer quotes an earlier round.
type foldHit struct {
	word, bound string
	soft        bool
}

func indentOf(line string) int {
	n := 0
	for _, r := range line {
		switch r {
		case ' ':
			n++
		case '\t':
			n += 4 - n%4
		default:
			return n
		}
	}
	return n
}

// fenceLines marks the lines of every CLOSED fenced code block. A fence is
// opened or closed by at most 3 spaces of indent (CommonMark 4.5): four or more
// is an indented code block, whose "```" is text.
func fenceLines(lines []string) []bool {
	fenced := make([]bool, len(lines))
	open, fence := -1, ""
	for i, line := range lines {
		if indentOf(line) > 3 {
			continue
		}
		text := strings.TrimLeft(line, " \t")
		if open < 0 {
			if m := reFenceOpen.FindString(text); m != "" && !(m[0] == '`' && strings.Contains(text[len(m):], "`")) {
				open, fence = i, m
			}
			continue
		}
		if strings.HasPrefix(text, fence) && strings.Trim(strings.TrimRight(text, " \t"), fence[:1]) == "" {
			for j := open; j <= i; j++ {
				fenced[j] = true
			}
			open = -1
		}
	}
	return fenced
}

// unquote strips the block-quote markers of a line.
func unquote(line string) (string, bool) {
	t, quoted := strings.TrimLeft(line, " \t"), false
	for strings.HasPrefix(t, ">") {
		quoted = true
		t = strings.TrimLeft(t[1:], " \t")
	}
	return t, quoted
}

func tableCells(t string) []string {
	t = strings.TrimSpace(t)
	t = strings.TrimPrefix(t, "|")
	t = strings.TrimSuffix(t, "|")
	return strings.Split(t, "|")
}

// isDelimRow: a GFM delimiter row, "---", ":-:" cells separated by pipes.
func isDelimRow(t string) bool {
	if !strings.Contains(t, "|") || !strings.Contains(t, "-") {
		return false
	}
	for _, c := range tableCells(t) {
		if !reDelimCell.MatchString(strings.TrimSpace(c)) {
			return false
		}
	}
	return true
}

// tableLines marks the lines of every GFM table: a header row followed by a
// delimiter row of the same width, then the rows up to a blank line. header[i]
// marks the header row itself and delim[i] the delimiter row.
func tableLines(texts []string) (in, header, delim []bool) {
	in, header, delim = make([]bool, len(texts)), make([]bool, len(texts)), make([]bool, len(texts))
	for i := 0; i+1 < len(texts); i++ {
		if in[i] || !strings.Contains(texts[i], "|") || !isDelimRow(texts[i+1]) {
			continue
		}
		if len(tableCells(texts[i])) != len(tableCells(texts[i+1])) {
			continue
		}
		header[i], delim[i+1] = true, true
		j := i
		for ; j < len(texts) && (j <= i+1 || strings.TrimSpace(texts[j]) != ""); j++ {
			in[j] = true
		}
		i = j
	}
	return in, header, delim
}

// foldedVerdicts lists the verdicts of a comment after foldText: a key
// "verdict" followed by a colon (or a dash) anywhere in a line (a label word may
// precede it), or the key at the end of a line or cell with the value on the
// next non-blank line or in the next cell of the row. Nothing is skipped for
// being indented or fenced; an unclosed fence hides nothing.
func foldedVerdicts(body string) []foldHit {
	lines := splitLines(foldText(body))
	fenced := fenceLines(lines)
	texts, quoted := make([]string, len(lines)), make([]bool, len(lines))
	for i, l := range lines {
		texts[i], quoted[i] = unquote(l)
	}
	inTable, header, delim := tableLines(texts)
	// next[i] is the index of the first non-blank line after i, or -1.
	next := make([]int, len(lines))
	nx := -1
	for i := len(lines) - 1; i >= 0; i-- {
		next[i] = nx
		if strings.TrimSpace(texts[i]) != "" {
			nx = i
		}
	}
	cleaned := make([]string, len(lines))
	done := make([]bool, len(lines))
	clean := func(i int) string {
		if !done[i] {
			cleaned[i], done[i] = cleanCell(texts[i]), true
		}
		return cleaned[i]
	}
	var hits []foldHit
	add := func(prefix, value string, soft bool) {
		if value == "" {
			return
		}
		word, bound := verdictValue(value)
		hits = append(hits, foldHit{word: word, bound: bound, soft: soft || reHistory.MatchString(prefix)})
	}
	for i := range lines {
		if delim[i] {
			continue
		}
		soft := fenced[i] || quoted[i]
		if !inTable[i] {
			cell := clean(i)
			if m := reVerdictKey.FindStringSubmatchIndex(cell); m != nil {
				// "| Verdict: X |" with no delimiter row is no table, but its outer
				// pipes are not part of the word.
				value := strings.Trim(cell[m[4]:m[5]], "| \t")
				if value == "" && next[i] >= 0 {
					value = clean(next[i])
				}
				add(cell[:m[2]], value, soft)
			} else if m := reVerdictEnd.FindStringSubmatchIndex(cell); m != nil && next[i] >= 0 {
				add(cell[:m[2]], clean(next[i]), soft)
			} else if strings.Contains(cell, "|") {
				// pipes with no delimiter row: no table, but "| Verdict | X |" is
				// still a key and its value (hard: nothing says it is quoted).
				cells := tableCells(texts[i])
				for c := 0; c+1 < len(cells); c++ {
					if m := reVerdictEnd.FindStringSubmatchIndex(cleanCell(cells[c])); m != nil {
						add("", cleanCell(cells[c+1]), soft)
					}
				}
			}
			continue
		}
		cells := tableCells(texts[i])
		for c, raw := range cells {
			cell := cleanCell(raw)
			if m := reVerdictKey.FindStringSubmatchIndex(cell); m != nil {
				value := strings.TrimSpace(cell[m[4]:m[5]])
				if value == "" && c+1 < len(cells) {
					value = cleanCell(cells[c+1])
				}
				add(cell[:m[2]], value, true) // a quotation in a cell is soft
			} else if m := reVerdictEnd.FindStringSubmatchIndex(cell); m != nil && !header[i] && c+1 < len(cells) {
				// the key alone in a row's cell, its value in the next: the table is the
				// verdict, not a quotation of one, so it is hard.
				add(cell[:m[2]], cleanCell(cells[c+1]), soft)
			}
		}
	}
	return hits
}

// verdictValue reads the value of a verdict line: "WORD at HEX" or a bare word
// give the word (upper case) and the bound (lower case hex); anything else is
// the whole value in upper case, which no approving word equals.
func verdictValue(value string) (word, bound string) {
	value = strings.TrimSpace(value)
	if m := reBoundVal.FindStringSubmatch(value); m != nil {
		return strings.ToUpper(m[1]), strings.ToLower(m[2])
	}
	return strings.ToUpper(value), ""
}

func cleanCell(cell string) string {
	cell = strings.TrimSpace(cell)
	cell = reBlock.ReplaceAllString(cell, "")
	cell = emphasis.Replace(cell)
	return strings.TrimSpace(reMarkup.Replace(cell))
}

// namesHead reports whether a hex run designates the head: it is a prefix of it,
// extends it, or is too short to name another commit (a fail-closed reading).
func namesHead(run, head string) bool {
	return len(run) < 7 || strings.HasPrefix(head, run) || strings.HasPrefix(run, head)
}

// foldVeto is the veto of the folded reading. A verdict bound to another commit
// is no veto (a quoted older round); a soft hit is no veto in a comment whose
// line 1 approves the head, unless it is bound to the head itself. Any other hit
// whose value is not an approving word vetoes.
func foldVeto(body, head string, approving bool) bool {
	for _, h := range foldedVerdicts(body) {
		if h.bound != "" && !namesHead(h.bound, head) {
			continue
		}
		if h.soft && approving && h.bound == "" {
			continue
		}
		if !approvingWord[h.word] {
			return true
		}
	}
	return false
}
