package copycheck

import "testing"

// Each cut of ShapeIndex.block, with a chain on both sides of it.
func TestShapeBlockCuts(t *testing.T) {
	ix := &ShapeIndex{k: 4}
	file := func(pos ...int) *ShapeFile {
		f := &ShapeFile{Path: "f.go", Toks: make([]ST, 40)}
		for _, p := range pos {
			f.FPs = append(f.FPs, Fingerprint{Pos: p})
		}
		return f
	}
	dense := file(0, 10, 20, 30)
	for _, c := range []struct {
		name string
		our  *ShapeFile
		blk  []hit
		want bool
	}{
		{"a block", dense, []hit{{0, 0}, {10, 10}, {20, 20}}, true},
		{"no hit", dense, nil, false},
		{"under the minimum", dense, []hit{{0, 0}, {10, 10}}, false},
		{"no fingerprint of ours inside", file(35), []hit{{0, 0}, {20, 20}}, false},
		{"a reference side under half", dense, []hit{{0, 0}, {10, 0}, {20, 0}}, false},
		{"too few of our fingerprints", dense, []hit{{0, 0}, {30, 30}}, false},
	} {
		if _, ok := ix.block(c.our, file(), c.blk, 20, 0.6); ok != c.want {
			t.Errorf("%s: %v", c.name, ok)
		}
	}
}

func TestSortPairs(t *testing.T) {
	a, b, c := DupLocation{File: "a"}, DupLocation{File: "b"}, DupLocation{File: "c"}
	pairs := []DupBlock{
		{Tokens: 3, Locations: []DupLocation{a, c}},
		{Tokens: 1, Locations: []DupLocation{a, b}},
		{Tokens: 2, Locations: []DupLocation{a, b}},
	}
	// Places first, the longer block first only for the same places.
	sortPairs(pairs)
	if pairs[0].Tokens != 2 || pairs[1].Tokens != 1 || pairs[2].Tokens != 3 {
		t.Fatalf("%+v", pairs)
	}
}
