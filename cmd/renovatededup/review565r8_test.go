package main

import (
	"strings"
	"testing"
)

// Round 8 regressions (PR #565). The approval is one strict machine line; the
// veto is any negative word anywhere in the raw or the folded body, except on an
// exact approving machine line. A quotation, a fence, a table or a dating word
// never un-vetoes.

// Any decoration of the key, any value that is not exactly an approving word.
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
		"bold ok":        "**Verdict:** MERGE-OK",
		"table ok":       "| Verdict | MERGE-OK |",
		"heading ok":     "## Verdict\nMERGE-OK",
		"colon ok":       "Verdict∶ MERGE-OK",
		"braille blank":  "Verdict: ⠀MERGE-OK",
		"dash ok":        "Verdict -- MERGE-OK",
		"arrow":          "Verdict → DEFECT",
	} {
		body := headSHA + "\n" + body + "\n"
		if got := gateVeto(body, headSHA); got != blocks {
			t.Errorf("%s: gateVeto = %d, want blocks", name, got)
		}
	}
	// The exact machine lines are the only ones that may hold the word.
	for name, body := range map[string]string{
		"merge-ok":    "Verdict: MERGE-OK",
		"sound":       "Verdict: SOUND",
		"bound to us": "Verdict: MERGE-OK at " + headSHA,
	} {
		if got := gateVeto(headSHA+"\n"+body+"\n", headSHA); got == blocks {
			t.Errorf("%s: an approving machine line vetoed", name)
		}
	}
}

// Text between a literal < and a later > is not a tag.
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

// A body is about another commit only when it names a full 40-hex SHA that is
// not the head and names the head in no form; a run of digits names nothing.
func TestR8HeadIsMatchedOnTheFoldedText(t *testing.T) {
	zw := "​"
	for name, body := range map[string]string{
		"split by ZWSP":     "Verdict: DEFECT at " + headSHA[:10] + zw + headSHA[10:],
		"no sha":            "Verdict: DEFECT",
		"abbreviated 4":     "Verdict: DEFECT at " + headSHA[:4],
		"abbreviated 6":     "Verdict: DEFECT at " + headSHA[:6],
		"bold-split":        "Verdict: DEFECT at **" + headSHA + "**",
		"entity in the sha": "Verdict: DEFECT at " + headSHA[:10] + "&#" + "x" + "0;" + headSHA[10:],
		"short other":       "Verdict: DEFECT at " + secOldSHA[:12],
		"other and head":    "Verdict: DEFECT at " + secOldSHA + " " + headSHA,
		"other and prefix":  "Verdict: DEFECT at " + secOldSHA + " " + headSHA[:4],
		"other and ext":     "Verdict: DEFECT at " + secOldSHA + " " + headSHA + "00",
		"digit run":         "Verdict: DEFECT 7646511121",
	} {
		if got := gateVeto(body, headSHA); got == notAboutHead {
			t.Errorf("%s: read as not about the head", name)
		}
	}
	if got := gateVeto("Verdict: DEFECT at "+secOldSHA, headSHA, oldEverything); got != aboutOlder {
		t.Errorf("a body bound to another commit: %d, want aboutOlder", got)
	}
	// Round 12: a binding hidden behind an entity is no binding, so it vetoes.
	if got := gateVeto("Verdict: DEFECT at "+secOldSHA[:10]+"&#x200b;"+secOldSHA[10:], headSHA, oldEverything); got != blocks {
		t.Errorf("another commit split by an entity: %d, want blocks", got)
	}
	// Oversize: an unbound verdict is a veto.
	big := "Verdict: DEFECT\n" + strings.Repeat("x", maxReviewBody)
	if got := gateVeto(big, headSHA); got != blocks {
		t.Errorf("an oversize body without the head: %d, want blocks", got)
	}
}

// A negative Reviewer-agent line in any decoration vetoes.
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

// Nothing is forgiven for being fenced (indented or not, escaped or not),
// tabulated, quoted or dated: after an approval, every such negative word blocks.
func TestR8NothingIsForgivenAfterAnApproval(t *testing.T) {
	ok := summary(headSHA, "1 agent, opus", "MERGE-OK")
	for name, tail := range map[string]string{
		"indented fence":    "    ```\nVerdict: DEFECT\n    ```\n",
		"three-space fence": "   ```\nVerdict: DEFECT\n   ```\n",
		"closed fence":      "```\nVerdict: DEFECT\n```\n",
		"pipe":              "a | Verdict: DEFECT | b\n",
		"table row":         "| a | b |\n|---|---|\n| Verdict | DEFECT |\n",
		"header row":        "| Verdict | DEFECT |\n|---|---|\n| Head | " + headSHA + " |\n",
		"quote":             "> Verdict: DEFECT\n",
		"previous":          "Previous verdict: DEFECT (round 6), now fixed.\n",
		"earlier":           "Earlier verdict: BLOCK\n",
		"superseded":        "Superseded verdict: DEFECT\n",
		"last round":        "Last round verdict: DEFECT\n",
		"escaped fence":     "\\`\\`\\`\nverdict: DEFECT\n\\`\\`\\`\n",
		"entity fence":      "&#96;&#96;&#96;\nverdict: DEFECT\n&#96;&#96;&#96;\n",
		"list item fence":   "- note\n  ```\nverdict: DEFECT\n  ```\n",
		"escaped quote":     "\\> verdict: DEFECT\n",
		"two keys":          "Last round verdict: SOUND; this round verdict: DEFECT.\n",
		"dash dash":         "Verdict -- DEFECT\n",
		"arrow":             "Verdict → DEFECT\n",
		"but":               "SOUND at a glance, but DEFECT\n",
		"digits":            "Verdict: DEFECT, see #issuecomment-7646511121 and actions/runs/12345678901, 1048576 bytes\n",
		"html comment":      "<!-- Verdict: DEFECT -->\n",
		"entity letter":     "&#68;EFECT\n",
		"tag split":         "DE<b></b>FECT\n",
		"fullwidth":         "ＤＥＦＥＣＴ\n",
		"not approved":      "This is not approved.\n",
		"do not merge":      "do not merge\n",
	} {
		if got := verdictOf(ok+"\n"+tail, headSHA); got != blocks {
			t.Errorf("%s: verdictOf = %d, want blocks", name, got)
		}
	}
	if got := verdictOf(ok, headSHA); got != approves {
		t.Errorf("the plain summary: %d, want approves", got)
	}
}

// Finding 1 of round 8 (end to end form of the opus witness): a digit run beside
// a DEFECT does not make the comment about another commit.
func TestR8DigitRunsNameNoCommit(t *testing.T) {
	for _, d := range []string{"7646511121", "12345678901", "1048576", "deadbeef0", "0123456789abcdef"} {
		if got := gateVeto("Verdict: DEFECT "+d+"\n", headSHA); got != blocks {
			t.Errorf("%s: gateVeto = %d, want blocks", d, got)
		}
	}
	// ...but only 40 hex that is not the head is another commit.
	if aboutAnotherCommit("Verdict: DEFECT "+secOldSHA[:39], headSHA) {
		t.Errorf("39 hex digits are no commit")
	}
	if aboutAnotherCommit("Verdict: DEFECT "+secOldSHA+"0", headSHA) {
		t.Errorf("41 hex digits are no commit")
	}
	if !aboutAnotherCommit("Verdict: DEFECT at "+secOldSHA, headSHA, oldEverything) {
		t.Errorf("a verdict bound to a provably older head is about another commit")
	}
	if aboutAnotherCommit("Verdict: DEFECT "+secOldSHA, headSHA, oldEverything) {
		t.Errorf("round 12: a bare citation of an older head binds nothing")
	}
	// Round 11: an unknown 40-hex run proves nothing, so it is not another commit.
	if aboutAnotherCommit("Verdict: DEFECT "+secOldSHA, headSHA) {
		t.Errorf("40 hex digits that are not provably older are no other commit")
	}
	if aboutAnotherCommit(headSHA, headSHA) {
		t.Errorf("the head is not another commit")
	}
}

// The folding is linear and the body is bounded.
func TestR8FoldIsLinear(t *testing.T) {
	cell := "| a b c d e f g h "
	var works []int64
	for _, n := range []int{1000, 20000} {
		body := headSHA + "\n" + strings.Repeat(cell, n) + "|\n"
		w := workOf(func() { _ = gateVeto(body, headSHA); _ = verdictOf(body, headSHA) })
		works = append(works, w)
		if w > linearFactor*int64(len(body)) {
			t.Errorf("%d cells made the passes read %d bytes for %d", n, w, len(body))
		}
	}
	// 20 times the input reads at most 25 times the bytes: linear, not quadratic.
	if works[1] > 25*works[0] {
		t.Errorf("20x the cells read %dx the bytes (%d -> %d)", works[1]/works[0], works[0], works[1])
	}
	long := headSHA + "\n" + strings.Repeat("\n", maxReviewBody/2) + "Verdict: DEFECT\n"
	var got reviewVerdict
	w := workOf(func() { got = gateVeto(long, headSHA) })
	if got != blocks {
		t.Errorf("many blank lines: %d, want blocks", got)
	}
	if w > linearFactor*int64(len(long)) {
		t.Errorf("blank lines made the passes read %d bytes for %d", w, len(long))
	}
}

// Mutation survivors of the sweeps, each held by a test of its own.
func TestR8SweepSurvivors(t *testing.T) {
	// fold.go: a BRAILLE PATTERN BLANK renders as a blank.
	if got := foldText("a⠀b"); got != "a b" {
		t.Errorf("braille blank folded to %q", got)
	}
	// merge.go verdictOf: an oversize body behind a blank line that opens with a
	// Reviewer-agent line is a veto even when the line names only 5 digits.
	pad := strings.Repeat("x", maxReviewBody)
	if got := verdictOf("\nReviewer-agent: a — DEFECT on "+headSHA[:5]+"\n"+pad, headSHA); got != blocks {
		t.Errorf("an oversize body behind a blank line: %d, want blocks", got)
	}
	// merge.go agentLineBlocks: an oversize body is not folded; only the raw rule applies.
	if got := verdictOf("x\n"+pad+"\nReviewer-agent: a — DEFECT on "+headSHA[:5]+"\n", headSHA); got != blocks {
		t.Errorf("an oversize body naming 5 digits: %d, want blocks", got)
	}
}
