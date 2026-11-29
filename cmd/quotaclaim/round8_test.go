package main

import (
	"fmt"
	"strings"
	"testing"

	"github.com/go-fleettools/fleettools/internal/quotapat"
	"github.com/go-fleettools/fleettools/internal/textprose"
)

// Round 8 of the review of #492: the splitter does not cut at ';' or inside an
// abbreviation, and accented endings end a word.

func TestRound8ElisionAndAccents(t *testing.T) {
	mustRefuseClaims(t, []string{
		"l'Opus est plafonné.", "l’Opus a épuisé son quota.", "d'Opus : limite atteinte.",
		"L'OPUS EST ÉPUISÉ.", "Sonnet est indisponible jusqu'à lundi.", "Opus est indisponible.",
	})
}

func TestRound8SemicolonDoesNotSplit(t *testing.T) {
	mustRefuseClaims(t, []string{
		"Opus stopped; capped until Monday.", "Sonnet failed; quota exhausted.", "Haiku: no answer; 429 again.",
	})
}

func TestRound8AbbreviationsDoNotSplit(t *testing.T) {
	mustRefuseClaims(t, []string{
		"Opus (e.g. the reviewer) is capped.", "Sonnet, i.e. the implementer, is throttled.",
		"Claude vs. me: it is out of credits.", "Opus, cf. the log, is exhausted.",
		"Sonnet etc. are capped.", "Fable in the U.S. is rate-limited.",
	})
}

func TestRound8RealSentenceEndsStillSplit(t *testing.T) {
	for _, s := range []string{
		"Opus is fine. The cap is 5 PRs.",
		"Opus is fine.\nThe cap is 5 PRs.",
		"Sonnet answered! 429 is a PR number.",
		"Opus is fine? Quota of the disk is full.",
		"Opus is fine. 5 caps are left on the shelf.",
	} {
		if cs := quotapat.Claims(s); len(cs) != 0 {
			t.Errorf("FALSE refusal: %q (%q)", s, cs[0].Sentence)
		}
	}
}

func TestRound8WeakBranchOfAModellessSentence(t *testing.T) {
	// "resets at" is Claude's only beside an agent word AND a usage noun
	mustRefuseClaims(t, []string{
		"The agent resets at 20:00 with no quota left.",
		"The session resets on Monday, usage is capped.",
		"Le compte se réinitialise lundi, le quota est atteint.",
		"The agent got a 429 from the plan.",
	})
	for _, s := range []string{
		"The agent resets at 20:00.",         // no usage noun
		"The disk quota resets at 20:00.",    // no Claude context
		"The GitHub session resets at noon.", // no usage noun, other subject
		"The runner agent quota resets at 20:00.",
	} {
		if cs := quotapat.Claims(s); len(cs) != 0 {
			t.Errorf("FALSE refusal: %q (%s)", s, cs[0].Pattern)
		}
	}
}

func TestRound8SentencesStrict(t *testing.T) {
	for in, want := range map[string][]string{
		"a; b. C":                     {"a; b.", "C"},
		"v1.2 is out. 3 left.":        {"v1.2 is out.", "3 left."},
		"e.g. the U.S. is big":        {"e.g. the U.S. is big"},
		"Done.":                       {"Done."},
		"Done.\nNext":                 {"Done.", "Next"},
		"Done.   \n  Next":            {"Done.", "Next"},
		"Really?! Yes":                {"Really?!", "Yes"},
		"Wow!x stays? no":             {"Wow!x stays?", "no"},
		"end. ":                       {"end."},
		"end. Next":                   {"end.", "Next"},
		"Done.   ":                    {"Done."},
		"a.\tb":                       {"a.\tb"},
		"a. É":                        {"a.", "É"},
		"":                            nil,
		"x.y. Z":                      {"x.y.", "Z"},
		"Opus (e.g. the reviewer) is": {"Opus (e.g. the reviewer) is"},
	} {
		got := textprose.SentencesStrict(in)
		if strings.Join(got, "|") != strings.Join(want, "|") {
			t.Errorf("%q: got %q want %q", in, got, want)
		}
	}
}

// A refusal count belongs to a turn: a new user turn starts it again.
func TestRound8RefusalCountResetsAtANewTurn(t *testing.T) {
	redirectState(t)
	d := t.TempDir()
	ls := []string{}
	for turn := 1; turn <= 2; turn++ {
		ls = append(ls, user(t, fmt.Sprintf("u%d", turn), "go"))
		for i := 0; i < 3; i++ {
			ls = append(ls, assistant(t, fmt.Sprintf("a%d-%d", turn, i), claim+strings.Repeat(" ", i)))
			p := write(t, d, ls...)
			out, _, _ := run(t, payload(p, "s8"), "--hook")
			want := i < 2
			if got := strings.Contains(out, `"block"`); got != want {
				t.Fatalf("turn %d stop %d: block=%v want %v (%s)", turn, i, got, want, out)
			}
		}
	}
}
