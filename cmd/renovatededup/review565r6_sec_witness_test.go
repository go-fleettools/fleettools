package main

import "testing"

// Security re-review of 8654f14: witnesses that FAIL while the defect is present.
//
// W1: a non-approving "Verdict:" line that GitHub RENDERS, behind a "<!--" that
// is not an HTML comment in CommonMark (inside a code span, or in the middle of
// a paragraph), must veto. verdictRests cuts the body at the first unclosed
// "<!--" and deletes every "<!--...-->" span before it looks for lines.
func TestR6W1AVisibleVerdictBehindACommentMarkerVetoes(t *testing.T) {
	for name, body := range map[string]string{
		"unclosed marker in a code span": headSHA + "\nThe parser cuts the body at `<!--`, as reviewgate does.\n\nVerdict: DEFECT\n",
		"unclosed marker in prose":       headSHA + "\nA body holding <!-- is cut there.\n\nVerdict: DEFECT\n",
		"closed pair in code spans":      headSHA + "\nIt strips `<!--` up to\n\nVerdict: DEFECT\n\nthe next `-->` first.\n",
	} {
		got := verdictOf(body, headSHA)
		w := reviewWorld(body, summary(headSHA, "b", "MERGE-OK"))
		code, _, _ := w.drive(t, r2Flags...)
		t.Logf("%s: verdictOf=%d exit=%d merged=%d review=%q", name, got, code, w.merged(), reviewArg(w))
		if got != blocks || code != 2 || w.merged() != 0 {
			t.Errorf("%s: a rendered Verdict: DEFECT on the head is no veto", name)
		}
	}
}

// W2: informational. How other spellings of a negative verdict are read.
func TestR6W2Spellings(t *testing.T) {
	for name, body := range map[string]string{
		"upper case key":   headSHA + "\nVERDICT: DEFECT\n",
		"lower case key":   headSHA + "\nverdict: DEFECT\n",
		"space before ':'": headSHA + "\nVerdict : DEFECT\n",
		"block quote":      headSHA + "\n> Verdict: DEFECT\n",
		"table cell":       headSHA + "\n| Verdict: DEFECT |\n",
		"CR-only break":    headSHA + "\rVerdict: DEFECT\r",
		"bold":             headSHA + "\n**Verdict:** DEFECT\n",
		"trailing period":  headSHA + "\nVerdict: DEFECT.\n",
	} {
		t.Logf("%s: verdictOf=%d", name, verdictOf(body, headSHA))
	}
}
