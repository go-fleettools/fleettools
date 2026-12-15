package privpath

import (
	"strings"
	"testing"
)

// review562 D3 (pre-existing in Scan, inherited by Rewrite): an account at the
// end of a sentence is captured WITH its dot, so the bare account elsewhere is
// hunted as "alicia." and "alicia" survives. rewriteOne already knows the dot is
// punctuation; the account learned in Rewrite does not.
func TestReview562SentenceDotAccountIsStillHunted(t *testing.T) {
	text := "the files are in /Users/alicia. Ask alicia for access.\n"
	res := Rewrite(text, nil, Env{})
	if strings.Contains(res.Text, "alicia") {
		t.Errorf("account survives the rewrite: %q", res.Text)
	}
}
