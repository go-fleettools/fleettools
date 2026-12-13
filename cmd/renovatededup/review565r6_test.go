package main

import "testing"

// The identity line is gitsafe's shape and nothing that carries a verdict or
// names the head: those stay vetoes.
func TestIsAgentLineIsStrict(t *testing.T) {
	short := headSHA[:7]
	cases := []struct {
		name string
		line string
		want bool
	}{
		{"plain identity", "Reviewer-agent: opus-1 (claude-opus-4)", true},
		{"colon in the model", "Reviewer-agent: opus-1 (claude:opus-4)", true},
		{"another commit in the model", "Reviewer-agent: opus-1 (" + secOldSHA + ")", true},
		{"DEFECT in the model", "Reviewer-agent: reviewer (DEFECT:x)", false},
		{"lower-case defect", "Reviewer-agent: reviewer (defect)", false},
		{"BLOCK in the id", "Reviewer-agent: block (opus)", false},
		{"CHANGES in the model", "Reviewer-agent: reviewer (changes)", false},
		{"a word that only contains a veto word", "Reviewer-agent: blocker (unblocked)", true},
		{"the head in the model", "Reviewer-agent: reviewer (m:" + headSHA + ")", false},
		{"a prefix of the head", "Reviewer-agent: reviewer (m:" + short + ")", false},
		{"an extension of the head", "Reviewer-agent: reviewer (m:" + headSHA + "0)", false},
		{"not the shape", "Reviewer-agent: opus-1", false},
	}
	for _, c := range cases {
		if got := isAgentLine(c.line, headSHA); got != c.want {
			t.Errorf("%s: isAgentLine = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestAnAgentLineNamingTheHeadOrADefectVetoesInAnyShape(t *testing.T) {
	for _, line := range []string{
		"Reviewer-agent: reviewer (DEFECT:" + headSHA + ")",
		"Reviewer-agent: reviewer (m:" + headSHA[:8] + ")",
		"Reviewer-agent: reviewer (DEFECT)",
	} {
		if got := verdictOf(line+"\n", headSHA); got != blocks {
			t.Errorf("%q: %d, want blocks", line, got)
		}
	}
}
