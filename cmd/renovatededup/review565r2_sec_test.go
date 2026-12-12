package main

// Security review, round 2, of PR #565 (head fa311764046c0b974570c6c67d49ee486d3c8c5f).
// Each test states the behaviour a merge authorization should have and FAILS on
// the reviewed head. Not part of the branch: a reviewer's witness only.

import (
	"strings"
	"testing"
)

var r2Args = []string{"--orgs", "acme", "--max", "5", "--review-from-comments"}

// R2-1. verdictOf answers notAboutHead for any body over maxReviewBody BYTES
// before it looks at anything. GitHub bounds a comment at 65536 CHARACTERS, so
// a long DEFECT report with non-ASCII text (the mandated first line already
// holds an em dash) passes 64 KiB and stops being a veto: the sibling approval
// merges.
func TestSecR2AnOversizeDefectOnTheHeadStillVetoes(t *testing.T) {
	defect := agentVerdict("security", headSHA, "DEFECT") + strings.Repeat("—", 30000) // 30000 chars, 90000 bytes
	if n := len([]rune(defect)); n > 65536 {
		t.Fatalf("the witness must be a comment GitHub accepts: %d characters", n)
	}
	for name, comments := range map[string][]string{
		"defect after the approval":  {summary(headSHA, "a", "MERGE-OK"), defect},
		"defect before the approval": {defect, summary(headSHA, "a", "MERGE-OK")},
	} {
		w := reviewWorld(comments...)
		code, out, _ := w.drive(t, r2Args...)
		if w.merged() != 0 || code != 2 {
			t.Errorf("%s: merged %d (exit %d) although the account posted a DEFECT on this head (%d bytes)\n%s",
				name, w.merged(), code, len(defect), out)
		}
	}
	if got := verdictOf(defect, headSHA); got != blocks {
		t.Errorf("verdictOf(oversize DEFECT naming the head) = %d, want blocks (%d)", got, blocks)
	}
}

// R2-2. visibleLines toggles on any line that starts with ``` or ~~~ once
// trimmed. CommonMark closes a fence only with the SAME character, at least as
// long, indented at most 3 spaces; and 4 spaces of indentation are a code
// block. A quoted example of the format therefore reads as the comment's own
// statement.
func TestSecR2AQuotedExampleIsNotAnApproval(t *testing.T) {
	approve := headSHA + "\nReviewed-by: a\nVerdict: MERGE-OK\n"
	for name, body := range map[string]string{
		"four-backtick fence holding a three-backtick one": "No review yet. It must look like:\n````\n```\n" + approve + "```\n````\n",
		"tilde line inside a backtick fence":               "No review yet. It must look like:\n```\n~~~\n" + approve + "```\n",
		"backtick line inside a tilde fence":               "~~~\n```\n" + approve + "~~~\n",
		"indented closing fence is content":                "```\n    ```\n" + approve + "```\n",
		"indented code block":                              "No review yet. It must look like:\n\n    " + headSHA + "\n    Reviewed-by: a\n    Verdict: MERGE-OK\n",
	} {
		if isApproval(body, headSHA) {
			t.Errorf("%s: text GitHub renders as a code block counts as an approval", name)
		}
	}
}

// R2-3. A negative verdict is recognised only when the ASCII letters of the
// line hold "rdict". A lookalike for r, d, i, c or t (TR39 confusables), the
// full-width form the function's own comment claims, or a character reference
// GitHub renders as the letter: not negative, and the approving line wins.
func TestSecR2ANegativeVerdictInALookalikeFormIsStillNegative(t *testing.T) {
	approve := headSHA + "\nReviewed-by: a\nVerdict: MERGE-OK\n"
	for name, neg := range map[string]string{
		"cyrillic es for c (U+0441)":       "Verdiсt: DEFECT",
		"cyrillic i (U+0456)":              "Verdіct: DEFECT",
		"cyrillic komi de (U+0501)":        "Verԁict: DEFECT",
		"full-width letters":               "Ｖｅｒｄｉｃｔ: DEFECT",
		"mathematical bold":                "\U0001d415\U0001d41e\U0001d42b\U0001d41d\U0001d422\U0001d41c\U0001d42d: DEFECT",
		"numeric character reference":      "Verd&#105;ct: DEFECT",
		"empty inline tag inside the word": "Verd<b></b>ict: DEFECT",
	} {
		if isApproval(approve+neg+"\n", headSHA) {
			t.Errorf("%s: a body that also states %q counts as an approval", name, neg)
		}
	}
	// The mandated first line states the verdict too; it is never read.
	contradiction := "Reviewer-agent: security — DEFECT on " + headSHA + "\n" + approve
	if isApproval(contradiction, headSHA) {
		t.Error("a summary whose Reviewer-agent line says DEFECT on this head counts as an approval")
	}
}

// R2-4. "Unedited" is created_at == updated_at, which also holds when NEITHER
// was read (absent or null in the answer): an answer not obtained reads as
// "never edited".
func TestSecR2MissingTimestampsAreNotProofTheCommentWasNeverEdited(t *testing.T) {
	w := &secWorld{mergeWorld: &mergeWorld{prs: []mergePR{green("acme/a", 7)}}}
	c := secComment(0, "me", summary(headSHA, "a", "MERGE-OK"), "", "")
	delete(c, "created_at")
	delete(c, "updated_at")
	w.comments = []map[string]any{c}
	code, out := w.drive(t, r2Args...)
	if w.merged() != 0 {
		t.Errorf("merged (exit %d) on a comment with no created_at/updated_at\n%s", code, out)
	}
}

// Controls: these PASS on the reviewed head (round-1 findings that are closed).
func TestSecR2ControlsThatHold(t *testing.T) {
	ok, defect := summary(headSHA, "a", "MERGE-OK"), agentVerdict("security", headSHA, "DEFECT")
	for name, comments := range map[string][]string{"after": {ok, defect}, "before": {defect, ok}} {
		if w := reviewWorld(comments...); func() bool { w.drive(t, r2Args...); return w.merged() != 0 }() {
			t.Errorf("F1 %s: a DEFECT on the head did not veto", name)
		}
	}
	// A blockquoted or prefixed approving line is a negative, not an approval.
	for name, body := range map[string]string{
		"blockquote":                    headSHA + "\nReviewed-by: a\n> Verdict: MERGE-OK\n",
		"NBSP colon":                    headSHA + "\nReviewed-by: a\nVerdict: MERGE-OK\n",
		"two SHAs, head only mentioned": secOldSHA + "\nsee " + headSHA + "\nReviewed-by: a\nVerdict: MERGE-OK\n",
	} {
		if isApproval(body, headSHA) {
			t.Errorf("%s: counted as an approval", name)
		}
	}
}
