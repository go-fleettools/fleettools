package copycheck

// The fleet's own reading of the fingerprint hits. ShapeIndex.Match sorts all
// hits of a file pair into ONE chain, which is right for one of our files
// against a large reference, and wrong between two of our files: a block
// written twice in either of them interleaves two diagonals, the drift cut
// fires at every step and nothing is found. Here each diagonal keeps its own
// chain.

import "sort"

// chains splits hits, sorted by position in our file, into runs that stay on
// one diagonal (within maxDrift) without a gap over maxGap. Chains are indexed
// by diagonal band, so a hit looks at three of them however many there are.
func chains(hits []hit, maxGap, maxDrift int) [][]hit {
	sort.Slice(hits, func(a, b int) bool {
		if hits[a].our != hits[b].our {
			return hits[a].our < hits[b].our
		}
		return hits[a].ref < hits[b].ref
	})
	band := func(h hit) int {
		d, w := h.ref-h.our, maxDrift+1
		if d < 0 {
			d -= w - 1 // floor, so that no band is twice as wide
		}
		return d / w
	}
	var out [][]hit
	open := map[int][]hit{}
	for _, h := range hits {
		b := band(h)
		at, best, found := 0, 0, false
		for _, c := range []int{b - 1, b, b + 1} {
			ch, ok := open[c]
			if !ok {
				continue
			}
			last := ch[len(ch)-1]
			drift := (h.ref - h.our) - (last.ref - last.our)
			if drift < 0 {
				drift = -drift
			}
			if h.our-last.our > maxGap || drift > maxDrift {
				continue
			}
			if !found || drift < best {
				at, best, found = c, drift, true
			}
		}
		var ch []hit
		if found {
			ch = open[at]
			delete(open, at)
		}
		if old, ok := open[b]; ok {
			out = append(out, old)
		}
		open[b] = append(ch, h)
	}
	for _, ch := range open {
		out = append(out, ch)
	}
	return out
}
