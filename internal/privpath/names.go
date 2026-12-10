package privpath

import "sort"

// nameSet finds every occurrence of a set of names in ONE pass over a text
// (Aho-Corasick), and reports a non-overlapping, leftmost-longest selection.
//
// ⛔ It replaces a loop of strings.ReplaceAll per name, which was names x text:
// a report naming a few thousand distinct accounts made the rewrite quadratic.
// It also fixes what the loop did wrong by construction: a later name could match
// INSIDE the placeholder an earlier name had just put in ("name" in
// "<name elided>"). The selection here reads the original text only.
type nameSet struct {
	names []string
	// trie nodes: transitions, failure link, pattern ending here (index+1, 0 = none),
	// and the nearest proper-suffix node that ends a pattern.
	next []map[byte]int32
	fail []int32
	end  []int32
	dict []int32
}

func newNameSet(names []string) *nameSet {
	s := &nameSet{names: names}
	s.add() // root
	for i, n := range names {
		if n == "" {
			continue
		}
		cur := int32(0)
		for j := len(n) - 1; j >= 0; j-- {
			nx, ok := s.next[cur][n[j]]
			if !ok {
				nx = s.add()
				s.next[cur][n[j]] = nx
			}
			cur = nx
		}
		if s.end[cur] == 0 {
			s.end[cur] = int32(i + 1)
		}
	}
	// Breadth-first failure links.
	var queue []int32
	for _, c := range sortedChildren(s.next[0]) {
		queue = append(queue, s.next[0][c])
	}
	for len(queue) > 0 {
		u := queue[0]
		queue = queue[1:]
		for _, c := range sortedChildren(s.next[u]) {
			v := s.next[u][c]
			f := s.fail[u]
			for {
				if nx, ok := s.next[f][c]; ok {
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

func (s *nameSet) add() int32 {
	s.next = append(s.next, map[byte]int32{})
	s.fail = append(s.fail, 0)
	s.end = append(s.end, 0)
	s.dict = append(s.dict, 0)
	return int32(len(s.next) - 1)
}

func sortedChildren(m map[byte]int32) []byte {
	out := make([]byte, 0, len(m))
	for c := range m {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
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
func (s *nameSet) find(text string) []nameHit {
	var rev []nameHit // descending start
	cur := int32(0)
	for i := len(text) - 1; i >= 0; i-- {
		c := text[i]
		for {
			if nx, ok := s.next[cur][c]; ok {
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
		if n != 0 {
			idx := int(s.end[n]) - 1
			rev = append(rev, nameHit{i, i + len(s.names[idx]), idx})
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
