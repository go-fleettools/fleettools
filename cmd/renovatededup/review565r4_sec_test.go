package main

import (
	"strings"
	"testing"
)

// Security review r4 of 7c7aadb (local witnesses, not pushed).

// old5ff8e93 is verdictOf as it stood at 5ff8e93, copied to check the
// Refusal-Removed trailer of 7c7aadb.
func old5ff8e93(body, head string) reviewVerdict {
	reHexRun := reAnyHexRun // same expression, runs of 7+ filtered below
	head = strings.ToLower(head)
	line, _, _ := strings.Cut(body, "\n")
	line = strings.TrimSuffix(line, "\r")
	if !reHexSHA.MatchString(head) || !strings.HasPrefix(line, reviewerPrefix) {
		return notAboutHead
	}
	if len(body) > maxReviewBody {
		return blocks
	}
	m := reVerdictLine.FindStringSubmatch(line)
	if m == nil {
		var runs []string
		for _, r := range reHexRun.FindAllString(line, -1) {
			if len(r) >= 7 {
				runs = append(runs, r)
			}
		}
		if len(runs) == 0 {
			return blocks
		}
		for _, r := range runs {
			r = strings.ToLower(r)
			if strings.HasPrefix(head, r) || strings.HasPrefix(r, head) {
				return blocks
			}
		}
		return notAboutHead
	}
	word, sha := m[1], m[2]
	switch {
	case sha == head && approvingWord[word]:
		return approves
	case sha == head, strings.HasPrefix(head, sha) && !approvingWord[word]:
		return blocks
	}
	return notAboutHead
}

// The trailer claims the early return only MOVED: so 7c7aadb may differ from
// 5ff8e93 in one direction only, notAboutHead -> blocks. Never a new approval,
// never a lost veto.
func TestR4SecTheFixOnlyAddsVetoes(t *testing.T) {
	pool := []string{
		"", " ", headSHA, strings.ToUpper(headSHA), secOldSHA, headSHA[:7], headSHA[:4], " " + headSHA, headSHA + " ",
		"Verdict: DEFECT", "Verdict: MERGE-OK", "Verdict:", "verdict: DEFECT", "**Verdict:** DEFECT",
		"Verdict: DEFECT at " + headSHA, "Reviewed-by: 1 agent, fable",
		"Reviewer-agent: a — MERGE-OK on " + headSHA, "Reviewer-agent: a — DEFECT on " + headSHA,
		"Reviewer-agent: a — DEFECT on " + secOldSHA, "Reviewer-agent: a — MERGE-OK on " + secOldSHA,
		"Reviewer-agent: a - DEFECT on " + headSHA[:5] + " was " + secOldSHA[:8], "Reviewer-agent:",
		"Reviewer-agent: a — DEFECT on " + headSHA[:6], "Reviewer-agent: a — MERGE-OK on " + headSHA[:6],
		" Reviewer-agent: a — MERGE-OK on " + headSHA, "prose about " + headSHA,
	}
	n, widened := 0, 0
	check := func(body string) {
		n++
		was, is := old5ff8e93(body, headSHA), verdictOf(body, headSHA)
		switch {
		case was == is:
		case was == notAboutHead && is == blocks:
			widened++
		case was == approves && is == blocks && (gateVeto(body, headSHA) == blocks || agentLineBlocks(body, headSHA)):
			// Round 5: an approving line 1 whose body the gate reads as a refusal
			// (reviewgate.verdict) is a veto now; the only way an approval is lost.
			widened++
		default:
			t.Errorf("body %q: 5ff8e93 said %d, 7c7aadb says %d", body, was, is)
		}
	}
	for _, sep := range []string{"\n", "\r\n"} {
		for _, a := range pool {
			check(a)
			for _, b := range pool {
				check(a + sep + b)
				for _, c := range pool {
					check(a + sep + b + sep + c + sep)
				}
			}
		}
	}
	if n < 30000 || widened == 0 {
		t.Fatalf("%d bodies compared, %d widened: the comparison did not run as meant", n, widened)
	}
	t.Logf("%d bodies compared, %d moved notAboutHead -> blocks, none any other way", n, widened)
}

// A DEFECT on the head that gitsafe's reviewgate itself reads as a DEFECT on the
// head (reviewgate.sha: any hex run equal to the head; reviewgate.verdictRests:
// markers, emphasis and up to 3 spaces stripped, "WORD at <sha>" bound form),
// and that 52c1ab0 vetoed, must veto here too.
func TestR4SecGateFormatVariantsOfADefectVeto(t *testing.T) {
	for name, body := range map[string]string{
		"bound form, gitsafe's own":          "Verdict: DEFECT at " + headSHA + "\nReviewed-by: 1 agent, fable\n",
		"sha with a trailing space":          headSHA + " \nVerdict: DEFECT\n",
		"sha in a code span":                 "`" + headSHA + "`\nVerdict: DEFECT\n",
		"sha labelled":                       "Head: " + headSHA + "\nVerdict: DEFECT\n",
		"bold verdict":                       headSHA + "\n**Verdict:** DEFECT\n",
		"heading verdict":                    headSHA + "\n## Verdict: DEFECT\n",
		"list verdict":                       headSHA + "\n- Verdict: DEFECT\n",
		"indented verdict":                   headSHA + "\n  Verdict: DEFECT\n",
		"line 1 names an older commit":       "Reviewer-agent: security — DEFECT on " + secOldSHA + "\n" + headSHA + "\nReviewed-by: 1 agent, fable\nVerdict: DEFECT\n",
		"line 1 approves an older commit":    "Reviewer-agent: security — MERGE-OK on " + secOldSHA + "\n" + headSHA + "\nVerdict: DEFECT\n",
		"a blank line before Reviewer-agent": "\nReviewer-agent: security — DEFECT on " + headSHA + "\n",
	} {
		if got := verdictOf(body, headSHA); got != blocks {
			t.Errorf("%s: %d, want blocks (%q)", name, got, body)
		}
	}
}

// End to end: an approval, then a DEFECT in gitsafe's bound form. Nothing may merge.
func TestR4SecABoundDefectAfterAnApprovalDoesNotMerge(t *testing.T) {
	args := []string{"--orgs", "acme", "--max", "5", "--review-from-comments"}
	for name, defect := range map[string]string{
		"bound form":         "Verdict: DEFECT at " + headSHA + "\nReviewed-by: 1 agent, fable\n",
		"stale line 1":       "Reviewer-agent: security — DEFECT on " + secOldSHA + "\n" + headSHA + "\nReviewed-by: 1 agent, fable\nVerdict: DEFECT\n",
		"bold verdict":       headSHA + "\n**Verdict:** DEFECT\n",
		"leading blank line": "\nReviewer-agent: security — DEFECT on " + headSHA + "\n",
	} {
		w := reviewWorld(summary(headSHA, "a", "MERGE-OK"), defect)
		if code, out, _ := w.drive(t, args...); code != 2 || w.merged() != 0 {
			t.Errorf("%s: exit %d, merged %d, --review %q\n%s", name, code, w.merged(), reviewArg(w), out)
		}
	}
}
