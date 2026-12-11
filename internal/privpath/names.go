package privpath

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// fold lower-cases s WITHOUT changing its length in bytes, so an offset found in
// fold(s) is an offset of s. A rune whose lower case has another encoded length
// (U+0130 and a few more) is kept as it is, and bytes that are not UTF-8 are
// copied untouched. Accounts and machine names are case-insensitive on Windows
// and macOS, and a signature capitalises a name: the hunt must not be
// byte-exact.
func fold(s string) string {
	ascii := true
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			ascii = false
			break
		}
	}
	if ascii {
		// strings.ToLower returns s itself, with no allocation, when it holds
		// no capital: a guard here would only repeat that check.
		return strings.ToLower(s)
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && n == 1 {
			b.WriteByte(s[i])
			i++
			continue
		}
		if l := unicode.ToLower(r); utf8.RuneLen(l) == n {
			b.WriteRune(l)
		} else {
			b.WriteString(s[i : i+n])
		}
		i += n
	}
	return b.String()
}

// canon returns s in canonical decomposition (NFD, UAX #15), lower-cased, and
// for each byte of the result the byte offset in s where the normalisation
// segment holding it starts (plus a last entry, len(s)). A name read
// precomposed in a path (NFC) and written decomposed in the prose (NFD, what
// macOS file APIs return) is the same name: both sides are compared in this form.
// For pure ASCII the offsets are the identity and the map is nil.
func canon(s string) (string, []int32) {
	ascii := true
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			ascii = false
			break
		}
	}
	if ascii {
		return strings.ToLower(s), nil
	}
	var b strings.Builder
	b.Grow(len(s) + len(s)/2)
	seg := make([]int32, 0, len(s)+len(s)/2+1)
	var it norm.Iter
	it.InitString(norm.NFD, s)
	for start := 0; !it.Done(); {
		chunk := it.Next()
		end := it.Pos()
		for i := 0; i < len(chunk); {
			r, n := utf8.DecodeRune(chunk[i:])
			if r == utf8.RuneError && n == 1 {
				b.WriteByte(chunk[i])
				seg = append(seg, int32(start))
				i++
				continue
			}
			l := b.Len()
			b.WriteRune(unicode.ToLower(r))
			for k := b.Len() - l; k > 0; k-- {
				seg = append(seg, int32(start))
			}
			i += n
		}
		start = end
	}
	seg = append(seg, int32(len(s)))
	return b.String(), seg
}

// isWordRune reports whether r continues a word: a letter, a digit, an
// underscore or a combining mark.
func isWordRune(r rune) bool {
	return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r)
}

// nameSet finds every occurrence of a set of names in ONE pass over a text
// (Aho-Corasick), ignoring letter case, and reports a non-overlapping,
// leftmost-longest selection.
//
// ⛔ It replaces a loop of strings.ReplaceAll per name, which was names x text:
// a report naming a few thousand distinct accounts made the rewrite quadratic.
// It also fixes what the loop did wrong by construction: a later name could match
// INSIDE the placeholder an earlier name had just put in ("name" in
// "<name elided>"). The selection here reads the original text only.
//
// ⛔ Memory is bounded by the names' bytes, with a small constant: one node is
// four int32 and one edge is two int32 and a byte, in slices sized once. A map per
// node (the first version) cost 268x the input for one long account.
type nameSet struct {
	names []string
	clen  []int // length in bytes of each name in canonical form
	// trie nodes: first edge (index+1, 0 = none), failure link, pattern ending
	// here (index+1, 0 = none), and the nearest proper-suffix node that ends one.
	head []int32
	fail []int32
	end  []int32
	dict []int32
	// Every node but the root has exactly one incoming edge, so the edge is stored
	// at the node's own index: sib is the next sibling (0 = none) and ec the byte
	// that leads to this node. head[u] is u's first child.
	sib []int32
	ec  []byte
}

// child returns the node reached from u by byte c, or -1.
func (s *nameSet) child(u int32, c byte) int32 {
	for v := s.head[u]; v != 0; v = s.sib[v] {
		if s.ec[v] == c {
			return v
		}
	}
	return -1
}

func newNameSet(names []string) *nameSet {
	total := 0
	canons := make([]string, len(names))
	for i, n := range names {
		canons[i], _ = canon(n)
		total += len(canons[i])
	}
	s := &nameSet{
		names: names,
		clen:  make([]int, len(names)),
		head:  make([]int32, 1, total+1),
		fail:  make([]int32, 1, total+1),
		end:   make([]int32, 1, total+1),
		dict:  make([]int32, 1, total+1),
		sib:   make([]int32, 1, total+1),
		ec:    make([]byte, 1, total+1),
	}
	for i, n := range names {
		if n == "" {
			continue
		}
		n = canons[i]
		s.clen[i] = len(n)
		cur := int32(0)
		for j := len(n) - 1; j >= 0; j-- {
			nx := s.child(cur, n[j])
			if nx < 0 {
				nx = int32(len(s.head))
				s.head = append(s.head, 0)
				s.fail = append(s.fail, 0)
				s.end = append(s.end, 0)
				s.dict = append(s.dict, 0)
				s.sib = append(s.sib, s.head[cur])
				s.ec = append(s.ec, n[j])
				s.head[cur] = nx
			}
			cur = nx
		}
		if s.end[cur] == 0 {
			s.end[cur] = int32(i + 1)
		}
	}
	// Breadth-first failure links; the queue is the node list itself.
	queue := make([]int32, 0, len(s.head))
	for v := s.head[0]; v != 0; v = s.sib[v] {
		queue = append(queue, v)
	}
	for q := 0; q < len(queue); q++ {
		u := queue[q]
		for v := s.head[u]; v != 0; v = s.sib[v] {
			c := s.ec[v]
			f := s.fail[u]
			for {
				if nx := s.child(f, c); nx >= 0 {
					s.fail[v] = nx
					break
				}
				if f == 0 {
					s.fail[v] = 0
					break
				}
				f = s.fail[f]
			}
			if s.end[s.fail[v]] != 0 {
				s.dict[v] = s.fail[v]
			} else {
				s.dict[v] = s.dict[s.fail[v]]
			}
			queue = append(queue, v)
		}
	}
	return s
}

type nameHit struct {
	start, end int
	name       int // index into names
}

// find returns the leftmost-longest non-overlapping occurrences in text.
//
// ⛔ The automaton is built on the REVERSED names and run over the text from its
// last byte to its first. A match that ends at byte i of that backward walk
// STARTS at byte i of the text, and the longest pattern ending at a node is the
// node's own (or its first dictionary link): one O(1) lookup per start. The
// forward walk had to list every pattern ending at every byte to find the
// longest per start, which is bytes x names when names are suffixes of one
// another.
func (s *nameSet) find(text string) []nameHit { return s.search(text, false) }

// findWords is find restricted to WHOLE TOKENS: a hit counts only when the
// character before it and the character after it are not word characters
// (letters, digits, underscore, combining marks). `ann` is an account, not
// `Annual`; `git` is a word of `github.com/go-gitsafe/gitsafe`. Where the
// longest name at a position is not a whole token a shorter one may be.
func (s *nameSet) findWords(text string) []nameHit { return s.search(text, true) }

func (s *nameSet) search(orig string, words bool) []nameHit {
	text, seg := canon(orig)
	src := func(i int) int {
		if seg == nil {
			return i
		}
		return int(seg[i])
	}
	// wordEnd judges only the END of a candidate: its start is judged once per
	// position, below, before any name is tried there.
	wordEnd := func(b int) bool {
		if b < len(text) {
			if r, _ := utf8.DecodeRuneInString(text[b:]); isWordRune(r) {
				return false
			}
		}
		return true
	}
	var rev []nameHit // descending start
	cur := int32(0)
	for i := len(text) - 1; i >= 0; i-- {
		c := text[i]
		for {
			if nx := s.child(cur, c); nx >= 0 {
				cur = nx
				break
			}
			if cur == 0 {
				break
			}
			cur = s.fail[cur]
		}
		n := cur
		if s.end[n] == 0 {
			n = s.dict[n]
		}
		// A word start is a property of the position, not of the name: without
		// it no name qualifies and the dictionary chain is not walked (that walk
		// made the pass names x bytes inside a long word).
		if words && i > 0 {
			if r, _ := utf8.DecodeLastRuneInString(text[:i]); isWordRune(r) {
				continue
			}
		}
		for ; n != 0; n = s.dict[n] {
			idx := int(s.end[n]) - 1
			if words && !wordEnd(i+s.clen[idx]) {
				continue
			}
			rev = append(rev, nameHit{src(i), src(i + s.clen[idx]), idx})
			break
		}
	}
	var out []nameHit
	at := 0
	for k := len(rev) - 1; k >= 0; k-- {
		if h := rev[k]; h.start >= at {
			out = append(out, h)
			at = h.end
		}
	}
	return out
}
