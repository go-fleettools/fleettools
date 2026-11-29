// Package textprose cuts what an assistant wrote into the part it SAYS and the
// sentences of that part. It was statecheck's own pair of functions; the Stop
// hooks that judge a reply's claims (statecheck, quotaclaim) share this one.
package textprose

import (
	"regexp"
	"strings"
	"unicode"
)

var (
	fence      = regexp.MustCompile("(?s)```.*?```")
	inlineCode = regexp.MustCompile("`[^`\n]*`")
	quoted     = regexp.MustCompile(`«[^»]*»|“[^”]*”|"[^"\n]*"`)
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
	return quoted.ReplaceAllString(text, " ")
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
// uppercase letter or a digit, so "e.g. the" and "the U.S. is" do not split and
// a dot between digits never does.
func SentencesStrict(text string) []string {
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
		switch r {
		case '\n':
			emit()
		case '!', '?':
			cur = append(cur, r)
			if i+1 == len(rs) || unicode.IsSpace(rs[i+1]) {
				emit()
			}
		case '.':
			cur = append(cur, r)
			if dotEnds(rs, i+1) {
				emit()
			}
		default:
			cur = append(cur, r)
		}
	}
	emit()
	return out
}

// dotEnds reports whether the text from j (just after a dot) ends a sentence.
func dotEnds(rs []rune, j int) bool {
	if j >= len(rs) {
		return true
	}
	if !unicode.IsSpace(rs[j]) {
		return false
	}
	// a newline ends the sentence by itself, in the caller's loop
	for ; j < len(rs); j++ {
		if !unicode.IsSpace(rs[j]) {
			return unicode.IsUpper(rs[j]) || unicode.IsDigit(rs[j])
		}
	}
	return true
}
