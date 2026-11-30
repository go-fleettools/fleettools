package quotapat

import "testing"

// FN: a bold span of two sentences. The cap sentence names no model; its
// neighbour names GitHub. Base 3fe1c8c cut them and refused the first; the
// bold merge hands the claim the neighbour's `other` word and it passes.
func TestReview513dBoldMergeHidesStrongClaim(t *testing.T) {
	s := "**Weekly usage limit reached. I will rerun the GitHub sweep tomorrow.**"
	if len(Claims(s)) == 0 {
		t.Fatalf("no claim in %q", s)
	}
}

// FP: a model word in one bolded sentence and GitHub's limit in the next.
// Base: no claim (two sentences). Head: one merged sentence, model+cap.
func TestReview513dBoldMergeInventsModelCap(t *testing.T) {
	s := "**Opus reviewed the diff. The GitHub API rate limit then stopped the sweep.**"
	if c := Claims(s); len(c) != 0 {
		t.Fatalf("false claim %+v", c)
	}
}

// FP: an unclosed "**" (an exponent) turns bold on for the rest of the line.
func TestReview513dUnclosedStarsMergeLine(t *testing.T) {
	s := "The table holds 2**20 rows. Opus wrote the parser. The GitHub limit was hit by the sweep."
	if c := Claims(s); len(c) != 0 {
		t.Fatalf("false claim %+v", c)
	}
}
