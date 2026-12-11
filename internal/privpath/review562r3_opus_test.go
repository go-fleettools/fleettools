package privpath

import (
	"strings"
	"testing"
)

// Review round 3 (opus) of #562. The user's decision is "keep the names":
// the README now promises that "every public name in the prose stays".
// The bare hunt is a case-insensitive SUBSTRING match, so a private identity
// that is also an ordinary word rewrites public words around it.

// A server account named after its role (/home/git, as in a pasted Gitea or
// GitLab log) is not generic, so every "git" in the document goes, including
// inside public module paths and words.
func TestReview562R3ServiceAccountErasesPublicWords(t *testing.T) {
	in := "The hook failed in /home/git/hooks/pre-receive.\nSee github.com/go-gitsafe/gitsafe and the Git manual.\n"
	got := Rewrite(in, nil, Env{}).Text
	for _, keep := range []string{"github.com/go-gitsafe/gitsafe", "Git manual"} {
		if !strings.Contains(got, keep) {
			t.Errorf("public text %q was rewritten:\n%s", keep, got)
		}
	}
}

// A Windows share named after a generic word (\\fs01\Users\..., \\nas\share\...)
// becomes a bare name hunted through the whole text, in any letter case.
func TestReview562R3GenericShareNameErasesProse(t *testing.T) {
	in := `Report: \\nas01\share\thesis\main.tex.` + "\nShared folders and file shares are out of scope.\n"
	got := Rewrite(in, nil, Env{}).Text
	for _, keep := range []string{"Shared folders", "file shares"} {
		if !strings.Contains(got, keep) {
			t.Errorf("public text %q was rewritten:\n%s", keep, got)
		}
	}
}

// An account that is a word fragment elides it inside unrelated words.
func TestReview562R3AccountIsHuntedInsideWords(t *testing.T) {
	in := "Built in /Users/ann/src/x.go.\nAnnual planning is in the channel.\n"
	got := Rewrite(in, nil, Env{}).Text
	for _, keep := range []string{"Annual", "planning", "channel"} {
		if !strings.Contains(got, keep) {
			t.Errorf("public word %q was rewritten:\n%s", keep, got)
		}
	}
}

// Idempotence: a second pass changes nothing.
func TestReview562R3RewriteIsIdempotent(t *testing.T) {
	in := `See /Users/alicia/Documents/thesis/main.tex and \\fileserver01\alicia$\x\y.tex; Alicia signed.`
	once := Rewrite(in, []string{"alicia"}, Env{}).Text
	twice := Rewrite(once, []string{"alicia"}, Env{}).Text
	if once != twice {
		t.Errorf("not idempotent:\n%s\n%s", once, twice)
	}
}
