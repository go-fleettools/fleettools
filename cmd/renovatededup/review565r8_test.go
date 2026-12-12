package main

import (
	"strings"
	"testing"
	"time"
)

// Round 8 regressions (PR #565, round-7 reviews). Each case names its finding.

// Finding 2: a verdict value that is not an approving word vetoes, whatever
// decorates the key.
func TestR8UnrecognisedVerdictValueVetoes(t *testing.T) {
	for name, body := range map[string]string{
		"emoji":          "Verdict: ❌ nope",
		"brackets":       "Verdict: [REJECTED]",
		"quotes":         "Verdict: \"WONTFIX\"",
		"heading":        "## Verdict\nREJECTED",
		"bold":           "**Verdict:** REJECTED",
		"table cell":     "| Verdict | REJECTED |",
		"line break":     "Verdict:\nREJECTED",
		"colon U+2236":   "Verdict∶ REJECTED",
		"colon U+A789":   "Verdict꞉ REJECTED",
		"U+034F":         "Ver͏dict: REJECTED",
		"U+FE0F":         "Verdict️: REJECTED",
		"U+3164":         "Verdict:ㅤREJECTED",
		"do not merge":   "Verdict: Do not merge",
		"needs changes":  "Verdict: Needs changes",
		"no go":          "Verdict: NO GO",
		"not approved":   "Verdict: Not approved",
		"blocking":       "Verdict: Blocking",
		"dash separator": "Verdict — REJECTED",
	} {
		body := headSHA + "\n" + body + "\n"
		if got := gateVeto(body, headSHA); got != blocks {
			t.Errorf("%s: gateVeto = %d, want blocks", name, got)
		}
	}
	for name, body := range map[string]string{
		"merge-ok":    "Verdict: MERGE-OK",
		"bold ok":     "**Verdict:** MERGE-OK",
		"table ok":    "| Verdict | MERGE-OK |",
		"heading ok":  "## Verdict\nMERGE-OK",
		"colon ok":    "Verdict∶ MERGE-OK",
		"bound to us": "Verdict: MERGE-OK at " + headSHA,
	} {
		if got := gateVeto(headSHA+"\n"+body+"\n", headSHA); got == blocks {
			t.Errorf("%s: an approving value vetoed", name)
		}
	}
}

// Finding 1: text between a literal < and a later > is not a tag.
func TestR8LiteralAngleBracketsAreText(t *testing.T) {
	body := headSHA + "\nn < 4 and Verdict: DEFECT and m > 2\n"
	if got := gateVeto(body, headSHA); got != blocks {
		t.Errorf("a verdict between < and >: %d, want blocks", got)
	}
	if got := foldText("a < b > c"); got != "a < b > c" {
		t.Errorf("foldText ate text: %q", got)
	}
	if got := foldText("a <b>bold</b> c"); strings.Contains(got, "<b>") {
		t.Errorf("a real tag survived: %q", got)
	}
}

// Finding 3: the head is matched against the folded text; a body naming no
// commit, or an abbreviation of 4 to 6 digits, is read as about the head.
func TestR8HeadIsMatchedOnTheFoldedText(t *testing.T) {
	zw := "​"
	for name, body := range map[string]string{
		"split by ZWSP":     "Verdict: DEFECT at " + headSHA[:10] + zw + headSHA[10:],
		"no sha":            "Verdict: DEFECT",
		"abbreviated 4":     "Verdict: DEFECT at " + headSHA[:4],
		"abbreviated 6":     "Verdict: DEFECT at " + headSHA[:6],
		"bold-split":        "Verdict: DEFECT at **" + headSHA + "**",
		"entity in the sha": "Verdict: DEFECT at " + headSHA[:10] + "&#" + "x" + "0;" + headSHA[10:],
	} {
		if got := gateVeto(body, headSHA); got == notAboutHead {
			t.Errorf("%s: read as not about the head", name)
		}
	}
	if got := gateVeto("Verdict: DEFECT at "+secOldSHA, headSHA); got != notAboutHead {
		t.Errorf("a body naming another commit: %d, want notAboutHead", got)
	}
	// Oversize: only the raw rule applies, so no head means not about it.
	big := "Verdict: DEFECT\n" + strings.Repeat("x", maxReviewBody)
	if got := gateVeto(big, headSHA); got != notAboutHead {
		t.Errorf("an oversize body without the head: %d, want notAboutHead", got)
	}
}

// Finding 4: a negative Reviewer-agent line in any decoration vetoes.
func TestR8DecoratedAgentLineVetoes(t *testing.T) {
	line := "Reviewer-agent: a — DEFECT on " + headSHA
	for name, body := range map[string]string{
		"heading": "# " + line,
		"bold":    "**" + line + "**",
		"list":    "- " + line,
		"star":    "* " + line,
		"ZWSP":    "​" + line,
		"quote":   "> " + line,
	} {
		if got := verdictOf(body+"\n", headSHA); got != blocks {
			t.Errorf("%s: verdictOf = %d, want blocks", name, got)
		}
		ok := summary(headSHA, "1 agent, opus", "MERGE-OK") + "\n" + body + "\n"
		if got := verdictOf(ok, headSHA); got != blocks {
			t.Errorf("%s after an approval: verdictOf = %d, want blocks", name, got)
		}
	}
}

// Finding 5: four spaces of indent is code, not a fence; a pipe alone is not a table.
func TestR8IndentedFenceAndPipes(t *testing.T) {
	ok := summary(headSHA, "1 agent, opus", "MERGE-OK")
	// An indented ``` opens nothing: the verdict is a plain, hard line.
	body := ok + "\n    ```\nVerdict: DEFECT\n    ```\n"
	if got := verdictOf(body, headSHA); got != blocks {
		t.Errorf("an indented fence hid a verdict: %d", got)
	}
	// A real three-space fence is still soft.
	body = ok + "\n   ```\nVerdict: DEFECT\n   ```\n"
	if got := verdictOf(body, headSHA); got != approves {
		t.Errorf("a three-space fence: %d, want approves", got)
	}
	// A pipe in a line is not a table.
	body = ok + "\na | Verdict: DEFECT | b\n"
	if got := verdictOf(body, headSHA); got != blocks {
		t.Errorf("a pipe made a table: %d", got)
	}
}

// Finding 6: a verdict dated as previous is history and does not veto itself.
func TestR8DatedVerdictIsHistory(t *testing.T) {
	ok := summary(headSHA, "1 agent, opus", "MERGE-OK")
	for _, line := range []string{
		"Previous verdict: DEFECT (round 6), now fixed.",
		"Earlier verdict: BLOCK",
		"Superseded verdict: DEFECT",
		"Last round verdict: DEFECT",
	} {
		if got := verdictOf(ok+"\n"+line+"\n", headSHA); got != approves {
			t.Errorf("%q: %d, want approves", line, got)
		}
		// History never approves on its own, and does not hide a live defect.
		if got := verdictOf(ok+"\n"+line+"\nVerdict: DEFECT\n", headSHA); got != blocks {
			t.Errorf("%q then a live defect: %d, want blocks", line, got)
		}
	}
}

// Finding 7: the folding is linear and the body is bounded.
func TestR8FoldIsLinear(t *testing.T) {
	cell := "| a b c d e f g h "
	for _, n := range []int{1000, 20000} {
		body := headSHA + "\n" + strings.Repeat(cell, n) + "|\n"
		start := time.Now()
		_ = gateVeto(body, headSHA)
		_ = verdictOf(body, headSHA)
		if d := time.Since(start); d > 3*time.Second {
			t.Errorf("%d cells took %v", n, d)
		}
	}
	long := headSHA + "\n" + strings.Repeat("\n", maxReviewBody/2) + "Verdict: DEFECT\n"
	start := time.Now()
	if got := gateVeto(long, headSHA); got != blocks {
		t.Errorf("many blank lines: %d, want blocks", got)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("blank lines took %v", d)
	}
}

// Mutation survivors of the round-8 sweep, each held by a test of its own.
func TestR8SweepSurvivors(t *testing.T) {
	// fold.go: a BRAILLE PATTERN BLANK renders as a blank.
	if got := foldText("a⠀b"); got != "a b" {
		t.Errorf("braille blank folded to %q", got)
	}
	// (the raw mirror of ghmerge's parser reads the blank as part of the word, so
	// only the folded reading is asked.)
	if foldVeto(headSHA+"\nVerdict: ⠀MERGE-OK\n", headSHA, false) {
		t.Errorf("a braille blank before an approving word vetoed")
	}
	// fold.go isDelimRow: a row of dashes with no pipe is no delimiter row.
	if hits := foldedVerdicts("| a |\n---\n| Verdict: DEFECT |"); len(hits) != 1 || hits[0].soft {
		t.Errorf("a pipeless dash row made a table: %+v", hits)
	}
	// fold.go isDelimRow: every cell must be a delimiter cell, not just hold a dash.
	if hits := foldedVerdicts("| a | b |\n| x-y | Verdict: DEFECT |"); len(hits) != 1 || hits[0].soft {
		t.Errorf("a row with dashes made a table: %+v", hits)
	}
	// fold.go add: a key with no value reads nothing, and so vetoes nothing.
	if hits := foldedVerdicts("Verdict:"); len(hits) != 0 {
		t.Errorf("an empty value read %+v", hits)
	}
	// merge.go verdictOf: an oversize body behind a blank line that opens with a
	// Reviewer-agent line is a veto even when the line names only 5 digits.
	pad := strings.Repeat("x", maxReviewBody)
	if got := verdictOf("\nReviewer-agent: a — DEFECT on "+headSHA[:5]+"\n"+pad, headSHA); got != blocks {
		t.Errorf("an oversize body behind a blank line: %d, want blocks", got)
	}
	// merge.go agentLineBlocks: an oversize body is not folded; only the raw rule applies.
	if got := verdictOf("x\n"+pad+"\nReviewer-agent: a — DEFECT on "+headSHA[:5]+"\n", headSHA); got != notAboutHead {
		t.Errorf("an oversize body naming 5 digits: %d, want notAboutHead", got)
	}
}
