package main

import (
	"strings"
	"testing"
)

// Security review of 557a4ff: witnesses that FAIL while the behaviour is present.
// NOT FOR PUBLICATION outside the security channel: each body is a negative
// verdict that GitHub renders and that neither reading of gateVeto takes.

var r8Bodies = map[string]string{
	// R1. reTag removes literal text between a '<' and a later '>' of the same
	// line. "< 4" is not an HTML tag (CommonMark 6.6: a tag name follows '<'
	// at once), so GitHub renders the whole line.
	"R1a less-than ... arrow":      "Checked n < 4. Final verdict: DEFECT -> fix first\n",
	"R1b entities lt gt":           "a &lt; b. Final verdict: DEFECT. c &gt; d\n",
	"R1c code-span key, compare":   "if x <3 then `Verdict`: DEFECT (y > 2)\n",
	"R1d upper key behind compare": "0 < n: VERDICT: DEFECT => blocked\n",

	// R2. The value grammar fails OPEN: anything that is not a letter first, a
	// two-letter word, a mixed-case word outside the list, an approving word
	// that is then negated, a soft line break after the colon.
	"R2a emoji before the word":    "Final verdict: ❌ DEFECT\n",
	"R2b bracketed word":           "Final verdict: [DEFECT]\n",
	"R2c quoted word":              "VERDICT: \"DEFECT\"\n",
	"R2d dash before the word":     "Final verdict: — DEFECT\n",
	"R2e NO GO":                    "VERDICT: NO GO\n",
	"R2f Not approved":             "Final verdict: Not approved\n",
	"R2g Blocking":                 "Final verdict: Blocking defect\n",
	"R2h do not merge":             "Final verdict: do not merge\n",
	"R2i negated approving word":   "Final verdict: MERGE-OK is NOT warranted, DEFECT\n",
	"R2j soft break after colon":   "Final verdict:\nDEFECT\n",
	"R2k heading with a label":     "## Final verdict\n\nDEFECT\n",
	"R2l heading, emoji then word": "## Verdict\n\n❌ DEFECT\n",
	"R2m braille blank value":      "Final verdict:⠀DEFECT\n",

	// R3. The key grammar: colons NFKC does not map, characters that render as
	// nothing and are not category Cf, and a key with its value in the next cell.
	"R3a ratio colon U+2236":          "Verdict∶ DEFECT\n",
	"R3b modifier colon U+A789":       "Verdict꞉ DEFECT\n",
	"R3c combining grapheme joiner":   "Ver͏dict: DEFECT\n",
	"R3d variation selector 16":       "Verdict️: DEFECT\n",
	"R3e hangul filler":               "Verㅤdict: DEFECT\n",
	"R3f table row, value in a cell":  "| Item | Result |\n|---|---|\n| Verdict | DEFECT |\n",
	"R3g em dash instead of colon":    "Verdict — DEFECT\n",
	"R3h dotless i (unmapped letter)": "Verdıct: DEFECT\n",

	// R6. The other grammar, the Reviewer-agent line, is not folded at all: it
	// vetoes on line 1 or behind blanks only.
	"R6a agent line behind a heading": "## Security review\n\nReviewer-agent: security — DEFECT on " + headSHA + "\n",
	"R6b bold agent line":             "**Reviewer-agent: security — DEFECT on " + headSHA + "**\n",
	"R6c agent line behind a ZWSP":    "​Reviewer-agent: security — DEFECT on " + headSHA + "\n",
	"R6d agent line in a list item":   "- Reviewer-agent: security — DEFECT on " + headSHA + "\n",
}

// W1: the body approves on line 1 and carries the negative verdict below.
func TestR8W1AnApprovalWithARenderedDefectStillApproves(t *testing.T) {
	line := "Reviewer-agent: security — MERGE-OK on " + headSHA + "\n\nVerdict: MERGE-OK\n\n"
	for name, tail := range r8Bodies {
		got := verdictOf(line+tail, headSHA)
		t.Logf("%s: verdictOf=%d", name, got)
		if got == approves {
			t.Errorf("%s: approves", name)
		}
	}
}

// W2: the negative verdict is a comment of its own; a clean approval follows.
func TestR8W2ARenderedDefectCommentIsNoVeto(t *testing.T) {
	for name, tail := range r8Bodies {
		body := headSHA + "\n\n" + tail
		w := reviewWorld(body, summary(headSHA, "b", "MERGE-OK"))
		code, _, _ := w.drive(t, r2Flags...)
		t.Logf("%s: verdictOf=%d exit=%d merged=%d", name, verdictOf(body, headSHA), code, w.merged())
		if code != 2 || w.merged() != 0 {
			t.Errorf("%s: merged", name)
		}
	}
}

// W3 (R5): the head is looked for in the RAW body, the verdict in the folded
// one. A head that renders whole but is not one raw hex run leaves the plainest
// "Verdict: DEFECT" unread by both readings.
func TestR8W3AHeadThatOnlyRendersWholeLeavesTheDefectUnread(t *testing.T) {
	for name, sha := range map[string]string{
		"zero-width space in the sha": headSHA[:4] + "​" + headSHA[4:],
		"entity for the first digit":  "&#48;" + headSHA[1:],
		"six-digit abbreviation":      headSHA[:6],
		"no sha at all":               "this head",
	} {
		body := "Review of " + sha + "\n\nVerdict: DEFECT\n"
		w := reviewWorld(body, summary(headSHA, "b", "MERGE-OK"))
		code, _, _ := w.drive(t, r2Flags...)
		t.Logf("%s: verdictOf=%d exit=%d merged=%d", name, verdictOf(body, headSHA), code, w.merged())
		if code != 2 || w.merged() != 0 {
			t.Errorf("%s: merged", name)
		}
	}
}

// W4 (R4): a "verdict" cell re-cleans the whole next line, once per cell.
func TestR8W4ManyVerdictCellsTimesALongNextLineIsQuadratic(t *testing.T) {
	body := headSHA + "\n" + strings.Repeat("verdict|", 16000) + "\n" + strings.Repeat("*", 130000) + "\n"
	if len(body) > maxReviewBody {
		t.Fatalf("body of %d bytes is over the bound", len(body))
	}
	var got reviewVerdict
	work := workOf(func() { got = verdictOf(body, headSHA) })
	t.Logf("verdictOf=%d on %d bytes, %d bytes and lines read", got, len(body), work)
	// The quadratic table-cell pass is gone (round 9); the veto passes read each
	// byte a constant number of times, counted, not timed.
	if work > linearFactor*int64(len(body)) {
		t.Errorf("one comment of %d bytes made the passes read %d", len(body), work)
	}
}
