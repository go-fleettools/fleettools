package main

import "testing"

// TestReviewSplitRepoRefusesPathRewrite: ghrel builds DELETE URLs
// (main.go:371, :456) from splitRepo's parts unescaped; "o/r?x=" turns
// DELETE /repos/o/r?x=/releases/N into DELETE /repos/o/r. ghissue fixed its
// copy in #557; this copy is the same code.
func TestReviewSplitRepoRefusesPathRewrite(t *testing.T) {
	for _, s := range []string{"o/r?x=", "o/r#", "../r", "o/.."} {
		if o, r, err := splitRepo(s); err == nil {
			t.Errorf("splitRepo(%q) = %q, %q, nil; want an error", s, o, r)
		}
	}
}
