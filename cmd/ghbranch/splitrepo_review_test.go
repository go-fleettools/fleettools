package main

import "testing"

// TestReviewSplitRepoRefusesPathRewrite: ghbranch sends DELETE to a ref URL
// (main.go:182) built from splitRepo's parts; "o/r?x=" rewrites the path.
func TestReviewSplitRepoRefusesPathRewrite(t *testing.T) {
	for _, s := range []string{"o/r?x=", "o/r#", "../r", "o/.."} {
		if o, r, err := splitRepo(s); err == nil {
			t.Errorf("splitRepo(%q) = %q, %q, nil; want an error", s, o, r)
		}
	}
}
