package privpath

import (
	"regexp"
	"sort"
	"strings"
)

// A Windows share in its two spellings. The plain one is what a console prints;
// the ESCAPED one is what the same path reads inside JSON or a Go string literal,
// with every backslash doubled. Both are the same disclosure.
//
// ⛔ The alphabets are Unicode letters, combining marks and digits: a host or a
// share is as often written in the user's language as an account is
// (`\\serveur\josé$\…`), and a decomposed (NFD) name carries marks (UAX #15).
// The ESCAPED form is its own pattern because RE2 has no back-reference: one
// pattern with `\\{1,2}` separators would also accept a TeX line break glued to a
// control word (`\\hbox\\par\\x`) as a share.
const (
	uncHost  = `[\p{L}\p{M}\p{N}._-]{3,}`
	uncShare = `[\p{L}\p{M}\p{N}._$-]{2,}`
	uncComp  = `[\p{L}\p{M}\p{N}._-]+`
)

var (
	uncPlain = regexp.MustCompile(`\\\\(` + uncHost + `)\\(` + uncShare + `)((?:\\` + uncComp + `)+)`)
	uncEsc   = regexp.MustCompile(`\\\\\\\\(` + uncHost + `)\\\\(` + uncShare + `)((?:\\\\` + uncComp + `)+)`)
)

// uncMatch is one share found in a text, by byte offsets.
type uncMatch struct {
	start, end     int // the whole path
	hostS, hostE   int // the server (private)
	shareS, shareE int // the share (private)
	tailS, tailE   int // the document path (kept)
	text           string
}

func (u uncMatch) host() string  { return u.text[u.hostS:u.hostE] }
func (u uncMatch) share() string { return u.text[u.shareS:u.shareE] }
func (u uncMatch) tail() string  { return u.text[u.tailS:u.tailE] }
func (u uncMatch) whole() string { return u.text[u.start:u.end] }

// uncAll returns every share in text, in order, without overlaps.
func uncAll(text string) []uncMatch {
	var all []uncMatch
	for _, re := range []*regexp.Regexp{uncPlain, uncEsc} {
		for _, l := range re.FindAllStringSubmatchIndex(text, -1) {
			all = append(all, uncMatch{l[0], l[1], l[2], l[3], l[4], l[5], l[6], l[7], text})
		}
	}
	// The two spellings cannot overlap: the plain one needs a single backslash
	// before the share, the escaped one never has one.
	sort.SliceStable(all, func(i, j int) bool { return all[i].start < all[j].start })
	return all
}

// tailComponents splits a share's document path, in either spelling.
func tailComponents(tail string) []string {
	return strings.FieldsFunc(tail, func(r rune) bool { return r == '\\' })
}
