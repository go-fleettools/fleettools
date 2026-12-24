package copycheck

// The fleet's own reading of the fingerprint hits. ShapeIndex.Match sorts all
// hits of a file pair into ONE chain, which is right for one of our files
// against a large reference, and wrong between two of our files: a block
// written twice in either of them interleaves two diagonals, the drift cut
// fires at every step and nothing is found. Picking one chain per hit is no
// better: in repetitive text a neighbouring diagonal takes a hit of an exact
// copy, and which one does depends on the order. So nothing is picked here:
// every run on one exact diagonal is kept, which is what an exact copy is, and
// runs close to each other are also judged together, which is what an edited
// copy is.

import "sort"

type run struct {
	diag        int // ref - our
	first, last int // our positions
	hits        []hit
}

// near: the gap between a and b is at most maxGap, in both files. This test is
// symmetric; the judgment of a chain (ShapeIndex.block) measures span and
// similarity on our side, so an EDITED copy can still be found in one argument
// order and not the other. An exact copy is found in both.
func near(a, b run, maxGap int) bool {
	our := max(a.first, b.first) - min(a.last, b.last)
	ref := max(a.first+a.diag, b.first+b.diag) - min(a.last+a.diag, b.last+b.diag)
	return our <= maxGap && ref <= maxGap
}

// chains returns the sets of hits to judge, each sorted by position in our
// file: the runs of one diagonal without a gap over maxGap, and the unions of
// runs whose diagonals are within maxDrift of each other.
func chains(hits []hit, maxGap, maxDrift int) [][]hit {
	sort.Slice(hits, func(a, b int) bool {
		x, y := hits[a].ref-hits[a].our, hits[b].ref-hits[b].our
		if x != y {
			return x < y
		}
		return hits[a].our < hits[b].our
	})
	var runs []run
	byDiag := map[int][2]int{} // diagonal -> its range of runs
	for i, h := range hits {
		d := h.ref - h.our
		if i > 0 && d == runs[len(runs)-1].diag && h.our-runs[len(runs)-1].last <= maxGap {
			r := &runs[len(runs)-1]
			r.last, r.hits = h.our, hits[i-len(r.hits):i+1]
			continue
		}
		rng, ok := byDiag[d]
		if !ok {
			rng[0] = len(runs)
		}
		rng[1] = len(runs) + 1
		byDiag[d] = rng
		runs = append(runs, run{d, h.our, h.our, hits[i : i+1]})
	}
	parent := make([]int, len(runs))
	for i := range parent {
		parent[i] = i
	}
	find := func(i int) int {
		for parent[i] != i {
			parent[i] = parent[parent[i]]
			i = parent[i]
		}
		return i
	}
	for i, a := range runs {
		for d := a.diag + 1; d <= a.diag+maxDrift; d++ {
			rng := byDiag[d]
			// The runs of one diagonal are in order and apart.
			j := rng[0] + sort.Search(rng[1]-rng[0], func(n int) bool { return runs[rng[0]+n].last >= a.first-maxGap })
			for ; j < rng[1] && runs[j].first <= a.last+maxGap; j++ {
				if near(a, runs[j], maxGap) {
					parent[find(i)] = find(j)
				}
			}
		}
	}
	size := map[int]int{}
	for i := range runs {
		size[find(i)]++
	}
	var out [][]hit
	joined := map[int][]hit{}
	for i, r := range runs {
		root := find(i)
		if size[root] == 1 {
			out = append(out, r.hits)
			continue
		}
		joined[root] = append(joined[root], r.hits...)
		if len(r.hits) > 1 {
			out = append(out, r.hits)
		}
	}
	for _, ch := range joined {
		sort.Slice(ch, func(a, b int) bool {
			if ch[a].our != ch[b].our {
				return ch[a].our < ch[b].our
			}
			return ch[a].ref < ch[b].ref
		})
		out = append(out, ch)
	}
	return out
}
