package main

import (
	"strings"
	"testing"
)

// linearFactor bounds the bytes (and lines) the veto passes read per byte of a
// comment: the raw and the folded text, a few passes each, the fold expanding at
// most 18-fold (U+FDFA). Counted by scanWork, so it holds under any load.
const linearFactor = 64

// workOf returns what f made the veto passes read.
func workOf(f func()) int64 {
	before := scanWork.Load()
	f()
	return scanWork.Load() - before
}

// Round 9 (security review of the round-8 head). Every body here names the head
// and renders a negative verdict; none may leave a merge standing.
var r9Bodies = map[string]string{
	"control":                  "Final verdict: DEFECT\n",
	"control table row":        "| Item | Result |\n|---|---|\n| Verdict | DEFECT |\n",
	"column table":             "| Reviewer | Verdict |\n|---|---|\n| security | DEFECT |\n",
	"column table, 1 col":      "| Verdict |\n|---|\n| DEFECT |\n",
	"column table, centred":    "| Round | Verdict |\n|:-:|:-:|\n| 8 | BLOCK |\n",
	"parenthesis":              "Verdict (round 8): DEFECT\n",
	"for the head":             "Verdict for this head: DEFECT\n",
	"plural":                   "Verdicts: DEFECT\n",
	"equals":                   "Verdict = DEFECT\n",
	"arrow":                    "Verdict → DEFECT\n",
	"is":                       "Final verdict is: DEFECT\n",
	"comma":                    "Verdict, security: DEFECT\n",
	"bold + paren":             "**Verdict** (security): DEFECT\n",
	"slash":                    "Verdict/decision: DEFECT\n",
	"five closers":             "Verdict \"\"\"\"\": DEFECT\n",
	"hyphen U+2010":            "Verdict ‐ DEFECT\n",
	"approving word negated":   "Final verdict: MERGE at " + headSHA[:8] + " is refused, DEFECT\n",
	"defect bound to an older": "Final verdict: DEFECT at " + secOldSHA[:8] + ", and still present at this head\n",
	"soft break negation":      "Final verdict: MERGE-OK\ncannot be given: DEFECT\n",
	"approving then more":      "Final verdict: MERGE-OK at " + headSHA + " -- NOT. DEFECT.\n",
	"entity-written tag":       "&lt;review verdict=\"Final verdict: DEFECT\"&gt;\n",
	"escaped tag":              "\\<r v=\"Final verdict: DEFECT\">\n",
	"tag in a code span":       "`<r v=\"Final verdict: DEFECT\">`\n",
	"tag in a code line":       "    <r v=\"Final verdict: DEFECT\">\n",
	"U+2065":                   "Ver⁥dict: DEFECT\n",
	"U+E0080":                  "Ver\U000E0080dict: DEFECT\n",
	"U+FFF0":                   "Ver￰dict: DEFECT\n",
	"U+007F":                   "Ver\u007fdict: DEFECT\n",
	"U+0001":                   "Ver\u0001dict: DEFECT\n",
	"word split by U+2065":     "Ver⁥dict: MERGE-OK\nDE⁥FECT\n",
}

func TestR9ARenderedDefectCommentIsAVeto(t *testing.T) {
	for name, tail := range r9Bodies {
		body := "Review of " + headSHA + "\n\n" + tail
		if got := verdictOf(body, headSHA); got != blocks {
			t.Errorf("%s: verdictOf = %d, want blocks", name, got)
		}
		w := reviewWorld(body, summary(headSHA, "b", "MERGE-OK"))
		code, _, _ := w.drive(t, r2Flags...)
		if code != 2 || w.merged() != 0 {
			t.Errorf("%s: exit %d merged %d", name, code, w.merged())
		}
	}
}

// foldText drops what renders as nothing.
func TestR9FoldDropsDefaultIgnorables(t *testing.T) {
	for name, r := range map[string]rune{
		"U+2065": 0x2065, "U+FFF0": 0xFFF0, "U+FFF8": 0xFFF8, "U+E0080": 0xE0080,
		"U+E0FFF": 0xE0FFF, "DEL": 0x7F, "C1": 0x85, "SOH": 0x01, "NUL": 0,
	} {
		if got := foldText("a" + string(r) + "b"); got != "ab" {
			t.Errorf("%s: %q", name, got)
		}
	}
	for _, r := range []rune{'\n', '\r', 'x'} {
		if got := foldText("a" + string(r) + "b"); got != "a"+string(r)+"b" {
			t.Errorf("%U was dropped: %q", r, got)
		}
	}
}

// Survivors of the round-9 mutsweep: each folding step and the agent-line
// reading is held by a body that only it can veto.
func TestR9EachFoldStepIsHeld(t *testing.T) {
	for name, tail := range map[string]string{
		"cyrillic e in defect":      "dеfect",
		"greek letters in refused":  "rεfusεd",
		"tab in do not merge":       "do\tnot\tmerge",
		"braille blank":             "do⠀not⠀merge",
		"line separator":            "do not merge",
		"unrecognised agent line":   "> Reviewer-agent: nonsense " + headSHA,
		"lower-case agent line":     "> reviewer-agent: nonsense " + headSHA,
		"short agent line, no head": "> Reviewer-agent:",
	} {
		body := "Notes on " + headSHA + "\n\n" + tail + "\n"
		if got := verdictOf(body, headSHA); got != blocks {
			t.Errorf("%s: verdictOf = %d, want blocks", name, got)
		}
	}
	// agentLineBlocks alone, so that the veto beside it cannot be what holds it.
	for _, tail := range []string{"> Reviewer-agent: nonsense " + headSHA, "- reviewer-agent: nonsense " + headSHA} {
		if !agentLineBlocks("x\n"+tail+"\n", headSHA) {
			t.Errorf("agentLineBlocks missed %q", tail)
		}
	}
	if agentLineBlocks("Reviewer\n", headSHA) || agentLineBlocks("", headSHA) {
		t.Error("agentLineBlocks on a short line")
	}
	// An oversize body names the head only as a whole hex run.
	pad := strings.Repeat(" ", maxReviewBody)
	if gateVeto(headSHA[:6]+pad, headSHA) != notAboutHead {
		t.Error("an oversize body with 6 hex of the head is not about it")
	}
	if gateVeto(headSHA+pad, headSHA) != blocks || gateVeto(headSHA[:7]+pad, headSHA) != blocks {
		t.Error("an oversize body naming the head (or 7 hex of it) must veto")
	}
}

// A decimal number, a date or a head split by markup is no other commit.
func TestR9ADecimalNumberIsNotAnotherCommit(t *testing.T) {
	for name, extra := range map[string]string{
		"no number":    "see the earlier comment",
		"comment url":  "see https://github.com/o/r/pull/565#issuecomment-7646511121",
		"run url":      "CI: https://github.com/o/r/actions/runs/19876543210",
		"date":         "reviewed 20261212",
		"byte count":   "a body of 1048576 bytes",
		"head in bold": headSHA[:3] + "**" + headSHA[3:] + "**",
		"head italic":  headSHA[:2] + "*" + headSHA[2:] + "*",
	} {
		body := "Verdict: DEFECT\n\n" + extra + "\n"
		w := reviewWorld(body, summary(headSHA, "b", "MERGE-OK"))
		code, _, _ := w.drive(t, r2Flags...)
		if code != 2 || w.merged() != 0 {
			t.Errorf("%s: exit %d merged %d", name, code, w.merged())
		}
	}
}

// One body at the cap, shapes chosen against each pass: each stays fast.
func TestR9BodiesAtTheCapStayFast(t *testing.T) {
	fill := func(unit string) string {
		n := (maxReviewBody - len(headSHA) - 1) / len(unit)
		return headSHA + "\n" + strings.Repeat(unit, n)
	}
	ok := summary(headSHA, "1 agent, opus", "MERGE-OK") + "\n"
	for name, body := range map[string]string{
		"quote markers":       fill("> "),
		"entities":            fill("&lt;"),
		"open tags":           fill("<a b=c "),
		"verdict keys":        fill("verdict: "),
		"verdict cells":       fill("verdict|"),
		"table rows":          fill("|a|b|\n|-|-|\nx\n"),
		"fences":              fill("```\n"),
		"stars":               fill("*"),
		"combining marks":     fill("á̂̃"),
		"wide expansions":     fill("ﷺ"),
		"hex runs":            fill("abcdef0 "),
		"agent lines":         fill("Reviewer-agent: a — DEFECT on 1234567\n"),
		"approving + history": ok + strings.Repeat("previous verdict: X\n", 12000),
		"backslashes":         fill("\\:"),
		"ignorables":          fill("⁥"),
	} {
		if len(body) > maxReviewBody {
			t.Fatalf("%s: %d bytes is over the bound", name, len(body))
		}
		if w := workOf(func() { verdictOf(body, headSHA) }); w > linearFactor*int64(len(body)) {
			t.Errorf("%s: one comment of %d bytes made the passes read %d", name, len(body), w)
		}
	}
}

// The cap boundary: a DEFECT at the cap vetoes; one byte over vetoes when it
// names the head.
func TestR9CapBoundary(t *testing.T) {
	tail := "\nVerdict: DEFECT\n"
	at := "x" + strings.Repeat(" ", maxReviewBody-1-len(tail)) + tail
	if len(at) != maxReviewBody {
		t.Fatalf("len %d", len(at))
	}
	if verdictOf(at, headSHA) != blocks {
		t.Errorf("a DEFECT at the cap is not a veto")
	}
	over := headSHA + strings.Repeat(" ", maxReviewBody) + tail
	if verdictOf(over, headSHA) != blocks {
		t.Errorf("an oversize DEFECT naming the head is not a veto")
	}
	zw := headSHA[:3] + "​" + headSHA[3:]
	over = zw + strings.Repeat(" ", maxReviewBody) + tail
	if verdictOf(over, headSHA) != blocks {
		t.Errorf("an oversize DEFECT whose head needs folding is not a veto")
	}
}

// Fuzz target. The corpus is committed under testdata/fuzz/FuzzVerdictOf.
func FuzzVerdictOf(f *testing.F) {
	for _, s := range r9Bodies {
		f.Add(s)
	}
	f.Add(summary(headSHA, "b", "MERGE-OK"))
	f.Fuzz(func(t *testing.T, body string) {
		if len(body) > 4096 {
			return
		}
		v := verdictOf(body, headSHA)
		line, _, _ := strings.Cut(body, "\n")
		if v == approves && !reVerdictLine.MatchString(strings.TrimSuffix(line, "\r")) {
			t.Fatalf("approves without the line: %q", body)
		}
		// A DEFECT bound to the head appended to anything never leaves an
		// approval standing.
		if got := verdictOf(body+"\n\nVerdict: DEFECT at "+headSHA+"\n", headSHA); got == approves {
			t.Fatalf("approves with a DEFECT bound to the head appended: %q", body)
		}
	})
}
