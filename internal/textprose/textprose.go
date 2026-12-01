// Package textprose cuts what an assistant wrote into the part it SAYS and the
// sentences of that part. It started as a copy of statecheck's own pair of
// functions; statecheck still keeps its own copy (cmd/statecheck/main.go), and
// only quotaclaim (through internal/quotapat) uses this one.
package textprose

import (
	"regexp"
	"strings"
	"unicode"
)

var (
	fence      = regexp.MustCompile("(?s)```.*?```")
	inlineCode = regexp.MustCompile("`[^`\n]*`")
	quoted     = regexp.MustCompile(`«[^»]*»|“[^”]*”|(^|\D)"[^"\n]*"`)
)

// Prose strips what is not the assistant speaking for itself: fenced and inline
// code, block quotes, quotations.
func Prose(text string) string {
	text = fence.ReplaceAllString(text, " ")
	var keep []string
	for _, l := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), ">") {
			continue
		}
		keep = append(keep, l)
	}
	text = strings.Join(keep, "\n")
	text = inlineCode.ReplaceAllString(text, " ")
	// $1 keeps the character before a straight quote: a `"` after a digit is an
	// inch mark (27" screen) and opens nothing.
	return quoted.ReplaceAllString(text, "$1 ")
}

// Sentences splits on . ! ? ; followed by space, and on newlines, keeping the
// terminator so a question can be told from an assertion.
func Sentences(text string) []string {
	var out []string
	var cur []rune
	rs := []rune(text)
	emit := func() {
		if s := strings.TrimSpace(string(cur)); s != "" {
			out = append(out, s)
		}
		cur = cur[:0]
	}
	for i, r := range rs {
		switch {
		case r == '\n':
			emit()
		case r == '.' || r == '!' || r == '?' || r == ';':
			cur = append(cur, r)
			if i+1 == len(rs) || rs[i+1] == ' ' || rs[i+1] == '\n' || rs[i+1] == ' ' {
				emit()
			}
		default:
			cur = append(cur, r)
		}
	}
	emit()
	return out
}

// SentencesStrict is the splitter of the claim gates (quotaclaim): sentences
// end at ! ? newline and at a dot, never at ;. A dot ends a sentence only at
// the end of the text, before a newline, or before whitespace followed by an
// uppercase letter, a digit, or a lowercase word that is not the continuation
// of an abbreviation ("e.g. the", "the U.S. is", "etc. and" do not split, and a
// dot between digits never does). Closing and opening markup (** _ " ) around
// the dot and the next word is looked through. A newline ends a sentence,
// except a soft wrap: a line that stops short of a terminator, is not a heading
// and is followed by a line that starts in lowercase continues.
func SentencesStrict(text string) []string {
	return split(softWrap([]rune(text)), true)
}

// Readings are every way a claim gate must read text: SentencesStrict and
// SentencesLines, each with and without the bold merge. A merge can hand a
// claim the subject of the next sentence that exempts it, and can also be the
// only reading in which a model word meets its cap word; a gate refuses on the
// union of the four.
func Readings(text string) [][]string {
	rs := []rune(text)
	wrapped := softWrap(rs)
	// without a ** or __ nothing is ever bold, and the merge changes nothing:
	// the flat readings would repeat the first two.
	if !strings.Contains(text, "**") && !strings.Contains(text, "__") {
		return [][]string{split(wrapped, true), split(rs, true)}
	}
	return [][]string{split(wrapped, true), split(rs, true), split(wrapped, false), split(rs, false)}
}

// SentencesLines is SentencesStrict without the soft-wrap join: every newline
// ends a sentence. A gate that joins wrapped lines also reads these, because a
// join can hand a claim a subject that exempts it ("…the usage limit" + "while
// the GitHub sweep ran").
func SentencesLines(text string) []string {
	return split([]rune(text), true)
}

// split cuts rs into sentences. With merge, a dot that ends a bold span (the
// dot is the last character before the closing ** or __) does not end the
// sentence; without it every dot is judged by dotEnds alone.
func split(rs []rune, merge bool) []string {
	var out []string
	var cur []rune
	// marked: a run of two or more * or _ stands earlier in the current sentence,
	// whatever it can do. A closer "**" before whitespace after a dot then ends
	// the span even when a stray marker has inverted the parity; with no marker
	// before it ("Done.** Next one.") the dot ends the sentence as anywhere else.
	marked := false
	emit := func() {
		if s := strings.TrimSpace(string(cur)); s != "" {
			out = append(out, s)
		}
		cur = cur[:0]
		marked = false
	}
	// bold: inside an open ** or __ span of the current sentence (an unclosed
	// "2**20" never closes, so merges nothing; a dot that closes the span does
	// not end the sentence, a dot in the middle of it ends it as anywhere else):
	// "**… à 15h.** À ce rythme …" is one claim, and emphasis must not hide it
	// by cutting the model word from the cap word.
	bold := false
	for i, r := range rs {
		switch r {
		case '\n':
			bold = false
			emit()
		case '!', '?':
			cur = append(cur, r)
			if i+1 == len(rs) || unicode.IsSpace(rs[i+1]) {
				bold = false
				emit()
			}
		case '.':
			cur = append(cur, r)
			// a dot before a ** that is followed by whitespace closes a span
			// whatever the parity: a stray marker before it ("f(**kwargs)",
			// "n ** 2") must not hide the claim. Readings are a union, so this
			// can only add refusals.
			closes, endsRun := closesSpan(rs, i)
			if !(merge && closes && (bold || endsRun && marked)) && dotEnds(rs, i) {
				emit()
			}
		default:
			if (r == '*' || r == '_') && i > 0 && rs[i-1] == r {
				marked = true
			}
			if open, close, ok := delimiterAt(rs, i); ok {
				if bold && close {
					bold = false
				} else if !bold && open {
					bold = true
				}
			}
			cur = append(cur, r)
		}
	}
	emit()
	return out
}

// delimiterAt: rs[i] is the second marker of a run of two or more * or _
// ("**", "***": ONE toggle, taken at the second character), and reports
// whether the run can open and whether it can close a span, by the CommonMark
// 0.31.2 definitions of a left- and a right-flanking delimiter run
// (https://spec.commonmark.org/0.31.2/#left-flanking-delimiter-run), punctuation
// and Unicode whitespace clauses included: "a ** b" is neither, "Voir**Opus" is
// both, and for _ the intraword rule withdraws the ability. A backslash before
// the first marker makes it a literal character that leaves the run.
func delimiterAt(rs []rune, i int) (open, close, ok bool) {
	r := rs[i]
	if (r != '*' && r != '_') || i == 0 || rs[i-1] != r {
		return false, false, false
	}
	s := i - 1
	for s > 0 && rs[s-1] == r {
		s--
	}
	b := 0
	for k := s; k > 0 && rs[k-1] == '\\'; k-- {
		b++
	}
	if b%2 == 1 {
		s++
	}
	if i != s+1 {
		return false, false, false
	}
	e := i + 1
	for e < len(rs) && rs[e] == r {
		e++
	}
	// the start and the end of the text count as whitespace
	prevSpace, nextSpace := s == 0 || isSpace(rs[s-1]), e == len(rs) || isSpace(rs[e])
	prevPunct, nextPunct := s > 0 && isPunct(rs[s-1]), e < len(rs) && isPunct(rs[e])
	left := !nextSpace && (!nextPunct || prevSpace || prevPunct)
	right := !prevSpace && (!prevPunct || nextSpace || nextPunct)
	if r == '*' {
		return left, right, true
	}
	return left && (!right || prevPunct), right && (!left || nextPunct), true
}

// isSpace is CommonMark's Unicode whitespace: Zs, tab, line feed, form feed,
// carriage return.
func isSpace(r rune) bool {
	return r == '\t' || r == '\n' || r == '\f' || r == '\r' || unicode.Is(unicode.Zs, r)
}

// isPunct is CommonMark 0.31's Unicode punctuation: the P and S categories.
func isPunct(r rune) bool { return unicode.IsPunct(r) || unicode.IsSymbol(r) }

// closesSpan: the dot at rs[i] is directly followed by a run of two or more
// ** or __ markers. endsRun reports that the run is followed by whitespace or
// the end of the text, which is how a bold span ends whatever the parity of the
// markers before it.
func closesSpan(rs []rune, i int) (closes, endsRun bool) {
	rest := rs[i+1:]
	if len(rest) < 2 || (rest[0] != '*' && rest[0] != '_') || rest[1] != rest[0] {
		return false, false
	}
	e := 0
	for e < len(rest) && rest[e] == rest[0] {
		e++
	}
	return true, e == len(rest) || isSpace(rest[e])
}

// softWrap replaces by a space the newline of a paragraph that is only wrapped.
func softWrap(rs []rune) []rune {
	out := make([]rune, len(rs))
	copy(out, rs)
	lineStart := 0
	for i, r := range rs {
		if r != '\n' {
			continue
		}
		if wrapped(rs, lineStart, i) {
			out[i] = ' '
		} else {
			lineStart = i + 1
		}
	}
	return out
}

// wrapped: the line rs[start:nl] continues on the next line.
func wrapped(rs []rune, start, nl int) bool {
	e := nl
	for e > start && (rs[e-1] == ' ' || rs[e-1] == '\t' || rs[e-1] == '\r') {
		e--
	}
	if e == start {
		return false
	}
	if strings.ContainsRune(".!?:;|", rs[e-1]) {
		return false
	}
	s := start
	for s < e && (rs[s] == ' ' || rs[s] == '\t') {
		s++
	}
	if s < e && rs[s] == '#' {
		return false
	}
	k := nl + 1
	for k < len(rs) && (rs[k] == ' ' || rs[k] == '\t' || rs[k] == '\r') {
		k++
	}
	return k < len(rs) && unicode.IsLower(rs[k])
}

// abbreviations whose dot does not end a sentence.
var abbreviations = map[string]bool{
	"etc": true, "vs": true, "cf": true, "approx": true, "incl": true, "resp": true,
	"fig": true, "no": true, "nr": true, "pp": true, "st": true, "mr": true,
	"mrs": true, "dr": true, "ca": true, "ex": true, "est": true, "env": true,
}

// markup are the characters that close or open a span around a dot or a word.
const markup = "*_\"“”«»’'()[]"

// dotEnds reports whether the dot at rs[i] ends a sentence.
func dotEnds(rs []rune, i int) bool {
	j := i + 1
	for j < len(rs) && strings.ContainsRune(markup, rs[j]) {
		j++
	}
	if j >= len(rs) {
		return true
	}
	if !unicode.IsSpace(rs[j]) {
		return false
	}
	// a newline ends the sentence by itself, in the caller's loop
	newline := false
	for ; j < len(rs); j++ {
		if rs[j] == '\n' {
			newline = true
		}
		if unicode.IsSpace(rs[j]) {
			continue
		}
		if strings.ContainsRune(markup, rs[j]) {
			continue
		}
		break
	}
	if j >= len(rs) || newline {
		return true
	}
	if unicode.IsUpper(rs[j]) || unicode.IsDigit(rs[j]) {
		return true
	}
	if !unicode.IsLower(rs[j]) {
		return false
	}
	return !abbreviation(rs, i)
}

// abbreviation: the token that ends at the dot rs[i] is one that continues.
func abbreviation(rs []rune, i int) bool {
	k := i
	for k > 0 && !unicode.IsSpace(rs[k-1]) && !strings.ContainsRune(markup, rs[k-1]) {
		k--
	}
	tok := strings.ToLower(string(rs[k:i]))
	if tok == "" || strings.ContainsRune(tok, '.') || len([]rune(tok)) == 1 {
		return true
	}
	return abbreviations[tok]
}
