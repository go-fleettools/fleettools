package main

// The veto's reading of a comment as GitHub RENDERS it. A comment is untrusted
// input, and the person who writes a DEFECT writes it in whatever shape the
// renderer shows as a verdict: an escaped or full-width colon, a zero-width
// character, a look-alike letter, a tag or a code span around the key, an
// indented or fenced line, a label word before the key, a heading. The approval
// reads none of this (it stays line 1 of the merge gate's own format); the veto
// folds the text first and then fails CLOSED.
//
// References (opened 2026-12-11):
//
//	https://spec.commonmark.org/0.31.2/  (list items, fenced code blocks, backslash escapes, entities)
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
}

var (
	reTag        = regexp.MustCompile(`<[^<>\n]*>`)
	reEscape     = regexp.MustCompile("\\\\([!-/:-@\\[-`{-~])")
	reVerdictKey = regexp.MustCompile(`(?i)(?:^|[^a-z])verdict[ \t]*:[ \t]*(.*)$`)
	reVerdictVal = regexp.MustCompile(`^([A-Za-z][A-Za-z-]*)(?:[ \t]+at[ \t]+([0-9A-Fa-f]+))?`)
	reMarkup     = strings.NewReplacer("`", "", "~", "")
)

// negativeWord are the words, in any case, that refuse a head; an upper-case
// word of three letters or more is read as a verdict as well.
var negativeWord = map[string]bool{
	"DEFECT": true, "DEFECTS": true, "BLOCK": true, "BLOCKED": true, "BLOCKS": true,
	"BLOCKER": true, "REJECT": true, "REJECTED": true, "FAIL": true, "FAILED": true,
	"FAILS": true, "NO-GO": true, "NOGO": true, "CHANGES": true, "CHANGES-REQUESTED": true,
	"UNSOUND": true, "UNSAFE": true, "REFUSE": true, "REFUSED": true, "DENY": true,
	"DENIED": true, "NACK": true, "UNREAD": true,
}

// foldText makes a comment read the way it renders: entities and escapes
// resolved, NFKC applied, format characters (zero-width space and joiner, soft
// hyphen, ...) dropped, look-alike letters mapped, comment delimiters and tags
// removed (their content stays: a verdict written inside one is an attempt).
func foldText(body string) string {
	s := norm.NFKC.String(html.UnescapeString(body))
	s = strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) {
			return -1
		}
		if m, ok := confusables[r]; ok {
			return m
		}
		if unicode.IsSpace(r) && r != '\n' && r != '\r' && r != '\t' {
			return ' '
		}
		return r
	}, s)
	s = strings.NewReplacer("<!--", " ", "-->", " ").Replace(s)
	s = reTag.ReplaceAllString(s, "")
	return reEscape.ReplaceAllString(s, "$1")
}

// foldHit is one verdict found by foldedVerdicts. soft marks a hit that sits in
// a closed code fence, a block quote or a table cell: places where a reviewer
// quotes or tabulates an earlier round. It is the only kind an approving
// comment may carry without being refused.
type foldHit struct {
	word, bound string
	soft        bool
}

// foldedVerdicts lists the verdicts of a comment after foldText: a key
// "verdict" followed by a colon anywhere in a line (a label word may precede
// it), or a heading that is the bare word followed by the value on the next
// line; the value is a word, optionally "at <hex>". Nothing is skipped for being
// indented or fenced; an unclosed fence hides nothing.
func foldedVerdicts(body string) []foldHit {
	lines := strings.FieldsFunc(foldText(body), func(r rune) bool { return r == '\n' || r == '\r' })
	fenced := make([]bool, len(lines))
	open, fence := -1, ""
	for i, line := range lines {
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
	var hits []foldHit
	for i, line := range lines {
		t := strings.TrimLeft(line, " \t")
		quoted := false
		for strings.HasPrefix(t, ">") {
			quoted = true
			t = strings.TrimLeft(t[1:], " \t")
		}
		cells := strings.Split(t, "|")
		for _, cell := range cells {
			cell = cleanCell(cell)
			var rest string
			if m := reVerdictKey.FindStringSubmatch(cell); m != nil {
				rest = m[1]
			} else if strings.EqualFold(cell, "verdict") && i+1 < len(lines) {
				rest = cleanCell(lines[i+1])
			} else {
				continue
			}
			m := reVerdictVal.FindStringSubmatch(rest)
			if m == nil {
				continue
			}
			word := strings.ToUpper(m[1])
			if !approvingWord[word] && !negativeWord[word] && !(m[1] == word && len(word) >= 3) {
				continue // prose that happens to follow the word "verdict:"
			}
			hits = append(hits, foldHit{word: word, bound: strings.ToLower(m[2]), soft: fenced[i] || quoted || len(cells) > 1})
		}
	}
	return hits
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
// line 1 approves the head, unless it is bound to the head itself.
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
