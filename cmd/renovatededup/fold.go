package main

// The veto's reading of a comment. A comment is untrusted input, and the person
// who writes a DEFECT writes it in whatever shape the renderer shows. Round 8
// stopped chasing those shapes one by one and made the two directions
// asymmetric:
//
//   - APPROVAL is accepted from one strict, anchored, machine line only (line 1,
//     reVerdictLine in merge.go). Nothing loose ever approves.
//   - VETO is anything loose: a word of reNegative (verdict, defect, block, ...)
//     anywhere in the RAW body or in the body after foldText vetoes, unless the
//     line is exactly an approving machine line (reApprovalLine). A quotation, a
//     fence, a table cell, a history word or an escape never un-vetoes.
//
// The fold is therefore only a second place to look for a negative word: entities
// resolved, NFKC applied, invisible characters dropped, look-alike letters and
// confusables mapped, comment delimiters and raw HTML tags removed. The union of the
// two readings can only add vetoes.
//
// Cost: the text is folded once and scanned once per reading, O(len) for a body
// of at most maxReviewBody bytes.
//
// References (opened 2026-12-11; TR39 not opened, the confusable list below is a
// minimal, extendable one):
//
//	https://spec.commonmark.org/0.31.2/  (backslash escapes, entities, raw HTML)
//	https://unicode.org/reports/tr15/    (NFKC: full-width and no-break forms fold to ASCII)

import (
	"html"
	"regexp"
	"strings"
	"sync/atomic"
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

// invisible are the characters that render as nothing and are not category Cf.
func invisible(r rune) bool {
	switch r {
	case 0x034F, // COMBINING GRAPHEME JOINER
		0x115F, 0x1160, // HANGUL CHOSEONG / JUNGSEONG FILLER
		0x17B4, 0x17B5, // KHMER INHERENT VOWELS
		0x3164, 0xFFA0: // HANGUL FILLER, HALFWIDTH HANGUL FILLER
		return true
	}
	switch {
	case r == 0x2065, // unassigned, default ignorable
		r >= 0xFFF0 && r <= 0xFFF8,        // unassigned, default ignorable
		r >= 0xE0000 && r <= 0xE0FFF,      // tags and unassigned, default ignorable
		r == 0x7F, r >= 0x80 && r <= 0x9F, // DEL and C1 controls
		r < 0x20 && r != '\n' && r != '\r' && r != '\t': // C0 controls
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
	reMarkup = strings.NewReplacer("`", "", "~", "")

	// reNegative is every word that can say "not this commit". It is deliberately
	// wide (a substring, case-insensitive): a false veto costs one human click, a
	// missed one a merge. "verdict" itself is in it: only the exact approval line
	// may hold the word.
	reNegative = regexp.MustCompile(`(?i)verdict|defect|block|reject|refus|do not merge|don'?t merge|hold(?:ing)? off|\bnack\b|not (?:yet )?(?:approved|sound|ready|ok)|unsound|needs? (?:a )?(?:change|work|fix)|changes? requested|request(?:ed)? changes|no[ -]?go\b|\bnogo\b|\bfail|\bbroken\b|\bunsafe\b`)
	// reApprovalLine is the one machine line that may hold the word "verdict": the
	// whole line, byte for byte, "Verdict: <approving word>", optionally bound to a
	// hex run (gitsafe reviewgate splits "WORD at HEX"; the bound is checked by
	// verdictRests).
	reApprovalLine = regexp.MustCompile(`^Verdict: (?:MERGE-OK|MERGE|SOUND|APPROVE)(?: at [0-9a-fA-F]{4,40})?$`)
)

// negativeListText names reNegative in words, for --help and the README. A test
// pins both to it and probes every item against the code.
const negativeListText = "verdict, defect, block, reject, refus-, do not merge, don't merge, hold off (holding off), NACK, " +
	"not (yet) approved/sound/ready/ok, unsound, need(s) change/work/fix, change(s) requested, " +
	"request(ed) changes, no-go, nogo, fail-, broken, unsafe"

// scanWork counts the bytes (and lines, one each) the veto passes read. The
// regexps are RE2 (linear), so the count, not the clock, is what a test bounds:
// it is exact under any load and a quadratic pass shows in it at once.
var scanWork atomic.Int64

// foldText makes a comment read the way it renders: entities and escapes
// resolved, NFKC applied, format and invisible characters dropped, look-alike letters mapped, comment delimiters and raw HTML tags
// removed (their content stays: a verdict written inside one is an attempt).
func foldText(body string) string {
	scanWork.Add(int64(len(body)))
	s := norm.NFKC.String(html.UnescapeString(body))
	scanWork.Add(int64(len(s)))
	s = strings.Map(func(r rune) rune {
		if invisible(r) {
			return -1
		}
		if m, ok := confusables[r]; ok {
			return m
		}
		if r == 0x2800 { // BRAILLE PATTERN BLANK renders as a blank
			return ' '
		}
		switch r {
		case '‘', '’', '‛', 'ʼ', '′': // typographic apostrophes (NFKC leaves them)
			return '\''
		case '“', '”', '„', '‟', '″': // typographic double quotes
			return '"'
		case '*', '_', '~', '`': // emphasis, strike-through and code marks render as nothing
			return -1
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

// unquote strips the block-quote markers of a line.
func unquote(line string) (string, bool) {
	t, quoted := strings.TrimLeft(line, " \t"), false
	for strings.HasPrefix(t, ">") {
		quoted = true
		t = strings.TrimLeft(t[1:], " \t")
	}
	return t, quoted
}

func cleanCell(cell string) string {
	cell = strings.TrimSpace(cell)
	cell = reBlock.ReplaceAllString(cell, "")
	cell = emphasis.Replace(cell)
	return strings.TrimSpace(reMarkup.Replace(cell))
}

// negativeWord reports whether any line of text holds a word of reNegative
// without being exactly an approving machine line.
func negativeWord(text string) bool {
	for _, l := range splitLines(text) {
		scanWork.Add(int64(len(l)) + 1)
		// Emphasis and blanks around an approving machine line are tolerated
		// (round 12): "**Verdict: MERGE-OK**" is the line, bold.
		if reApprovalLine.MatchString(l) || reApprovalLine.MatchString(strings.Trim(l, "*_~` \t\r")) {
			continue
		}
		if reNegative.MatchString(l) {
			return true
		}
	}
	return false
}

// negativeVeto is the veto of the loose reading: the raw body, then the folded
// one. No quotation, fence, table or dating word un-vetoes.
func negativeVeto(body string) bool {
	return negativeWord(body) || negativeWord(foldText(body))
}

// aboutAnotherCommit reports whether body is a verdict about an OLDER head of the
// pull request and about the head in no form.
//
// Round 12: a mention is not a binding. pulls/N/commits lists every commit of the
// pull request, so a DEFECT that merely CITES an earlier commit ("introduced in
// <sha>, still present") would be waved off. A body is about another commit only
// when its verdict is BOUND to it: the first line is the verdict line
// "Reviewer-agent: <id> — WORD on <sha>", or the body holds "Verdict: WORD at <sha>"
// lines, and EVERY binding of the body names a full 40-hex SHA that is provably an
// older head (older reports true: a commit of the pull request, or a head it had
// before a force push). A verdict line with no binding, or bound to anything else,
// is about the head. With no older predicate nothing is provable. No hex run of the
// raw or the folded text may be the head, extend it, or be a prefix of 4 or more
// digits of it; a run of digits (a comment id, a run id) names nothing.
func aboutAnotherCommit(body, head string, olderOpt ...func(string) bool) bool {
	older := func(string) bool { return false }
	if len(olderOpt) > 0 && olderOpt[0] != nil {
		older = olderOpt[0]
	}
	for _, text := range []string{strings.ToLower(body), strings.ToLower(foldText(body))} {
		scanWork.Add(int64(len(text)))
		for _, run := range reHexRuns.FindAllString(text, -1) {
			if run == head || (len(run) >= 4 && (strings.HasPrefix(head, run) || strings.HasPrefix(run, head))) {
				return false
			}
		}
	}
	bound := verdictBindings(body)
	if len(bound) == 0 {
		return false
	}
	for _, sha := range bound {
		if len(sha) != 40 || !older(sha) {
			return false
		}
	}
	return true
}

// verdictBindings lists what each verdict of body is bound to, lower-case: the
// SHA of the first line when it is exactly the verdict line, and the SHA of each
// "Verdict: WORD at <sha>" line, or "" for a verdict line that binds nothing.
func verdictBindings(body string) []string {
	var out []string
	lead := ""
	first, _, _ := strings.Cut(body, "\n")
	if m := reVerdictLine.FindStringSubmatch(strings.TrimRight(first, " \t\r")); m != nil {
		lead = strings.ToLower(m[2])
		out = append(out, lead)
	} else if t := strings.TrimRight(first, " \t\r"); reHexSHA.MatchString(strings.ToLower(t)) {
		lead = strings.ToLower(t) // the merge gate's format: the commit alone on line 1
	}
	for _, raw := range verdictRests(body) {
		_, sha := splitVerdict(raw)
		if sha == "" {
			// The summary format repeats the verdict on a line of its own; it
			// belongs to the summary whose first line is bound.
			sha = lead
		}
		out = append(out, sha)
	}
	return out
}
