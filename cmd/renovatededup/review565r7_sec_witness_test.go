package main

import "testing"

// Security review of f1c3cf7: witnesses that FAIL while the behaviour is present.
// Each body carries a negative verdict that GitHub RENDERS as a line of its own
// (or, last group, hides) and that neither reading of gateVeto takes.

var r7Bodies = map[string]string{
	// CommonMark: four spaces under a list item are the item's content, not code.
	"A1 nested bullet, 4 spaces":       "1. Finding\n    - Verdict: DEFECT\n",
	"A2 list-item paragraph, 4 spaces": "- Finding\n\n    Verdict: DEFECT\n",
	"A3 nested bullet, tab":            "- Finding\n\t- Verdict: DEFECT\n",
	// An unclosed fence inside a list item ends with the item.
	"B1 unclosed fence in a list item": "- see\n  ```\n  code\n\nVerdict: DEFECT\n",
	// A fence opener inside a real HTML comment blinds the loose reading, a
	// comment opener in a code span blinds the strict one.
	"B2 comment-fence then code span": "<!--\n```\n-->\nIt cuts at `<!--`.\n\nVerdict: DEFECT\n",
	// Characters GitHub renders as nothing, or as the same glyphs.
	"C1 escaped colon":               "Verdict\\: DEFECT\n",
	"C2 zero-width space before key": "​Verdict: DEFECT\n",
	"C3 zero-width joiner in key":    "Ver‍dict: DEFECT\n",
	"C4 NBSP before colon":           "Verdict : DEFECT\n",
	"C5 full-width colon":            "Verdict： DEFECT\n",
	"C6 cyrillic e in key":           "Vеrdict: DEFECT\n",
	"C8 entity colon":                "Verdict&#58; DEFECT\n",
	// Inline markup around the key.
	"D1 html bold key":                "<b>Verdict</b>: DEFECT\n",
	"D2 code-span key":                "`Verdict`: DEFECT\n",
	"D3 summary of a details block":   "<details><summary>Verdict: DEFECT</summary>\n\nwhy\n\n</details>\n",
	"D4 strikethrough-free tilde key": "~Verdict~: DEFECT\n",
	"D5 heading then word":            "## Verdict\n\nDEFECT\n",
	"D6 key behind a label":           "Final verdict: DEFECT\n",
}

// W1: the body approves on line 1 and carries the negative verdict below.
func TestR7W1AnApprovalWithARenderedDefectStillApproves(t *testing.T) {
	line := "Reviewer-agent: security — MERGE-OK on " + headSHA + "\n\nVerdict: MERGE-OK\n\n"
	for name, tail := range r7Bodies {
		got := verdictOf(line+tail, headSHA)
		t.Logf("%s: verdictOf=%d", name, got)
		if got == approves {
			t.Errorf("%s: approves", name)
		}
	}
}

// W2: the negative verdict is a comment of its own; a clean approval follows.
func TestR7W2ARenderedDefectCommentIsNoVeto(t *testing.T) {
	for name, tail := range r7Bodies {
		body := headSHA + "\n\n" + tail
		w := reviewWorld(body, summary(headSHA, "b", "MERGE-OK"))
		code, _, _ := w.drive(t, r2Flags...)
		t.Logf("%s: verdictOf=%d exit=%d merged=%d", name, verdictOf(body, headSHA), code, w.merged())
		if code != 2 || w.merged() != 0 {
			t.Errorf("%s: merged", name)
		}
	}
}
