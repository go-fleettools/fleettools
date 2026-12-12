package main

import "testing"

func TestFoldedVerdictsReadEachFoldStep(t *testing.T) {
	for name, c := range map[string]struct {
		body, word, bound string
		soft              bool
	}{
		"plain":            {"Verdict: DEFECT", "DEFECT", "", false},
		"label word":       {"Final verdict: BLOCK", "BLOCK", "", false},
		"bound":            {"Verdict: DEFECT at ABCDEF1", "DEFECT", "abcdef1", false},
		"lower-case word":  {"verdict: defect", "DEFECT", "", false},
		"upper-case word":  {"verdict: WEIRD", "WEIRD", "", false},
		"approving word":   {"verdict: merge-ok", "MERGE-OK", "", false},
		"heading":          {"## Verdict\n\nDEFECT\n", "DEFECT", "", false},
		"heading, bold":    {"**Verdict**\nBLOCKED", "BLOCKED", "", false},
		"quote":            {"> Verdict: DEFECT", "DEFECT", "", true},
		"nested quote":     {"> > Verdict: DEFECT", "DEFECT", "", true},
		"table":            {"| a | b |\n|---|---|\n| a | Verdict: DEFECT |", "DEFECT", "", true},
		"no delimiter row": {"| a | Verdict: DEFECT |", "DEFECT", "", false},
		"closed fence":     {"```\nVerdict: DEFECT\n```", "DEFECT", "", true},
		"tilde fence":      {"~~~\nVerdict: DEFECT\n~~~", "DEFECT", "", true},
		"unclosed fence":   {"```\nVerdict: DEFECT", "DEFECT", "", false},
		"entity colon":     {"Verdict&#58; DEFECT", "DEFECT", "", false},
		"escaped colon":    {"Verdict\\: DEFECT", "DEFECT", "", false},
		"zero width":       {"Ver​dict: DEFECT", "DEFECT", "", false},
		"soft hyphen":      {"Ver­dict: DEFECT", "DEFECT", "", false},
		"full-width":       {"Verdict： DEFECT", "DEFECT", "", false},
		"nbsp":             {"Verdict : DEFECT", "DEFECT", "", false},
		"cyrillic":         {"Vеrdict: DEFECT", "DEFECT", "", false},
		"greek":            {"Vεrdιct: DΕFΕCT", "DEFECT", "", false},
		"html key":         {"<b>Verdict</b>: DEFECT", "DEFECT", "", false},
		"code span":        {"`Verdict`: DEFECT", "DEFECT", "", false},
		"tildes":           {"~Verdict~: DEFECT", "DEFECT", "", false},
		"summary":          {"<details><summary>Verdict: DEFECT</summary>", "DEFECT", "", false},
		"in a comment":     {"<!-- Verdict: DEFECT -->", "DEFECT", "", false},
		"indented":         {"    - Verdict: DEFECT", "DEFECT", "", false},
		"tab":              {"- x\n\t- Verdict: DEFECT", "DEFECT", "", false},
		"form feed":        {"Verdict\f: DEFECT", "DEFECT", "", false},
		"vertical tab":     {"Verdict:\vDEFECT", "DEFECT", "", false},
		"next line":        {"Verdict\u0085: DEFECT", "DEFECT", "", false},
		"ogham space":      {"Verdict : DEFECT", "DEFECT", "", false},
		"cr heading":       {"## Verdict\r\rDEFECT\r", "DEFECT", "", false},
		"cr quote":         {"x\r> Verdict: DEFECT", "DEFECT", "", true},
		"cr fence":         {"```\rVerdict: DEFECT\r```", "DEFECT", "", true},
	} {
		hits := foldedVerdicts(c.body)
		if len(hits) != 1 || hits[0].word != c.word || hits[0].bound != c.bound || hits[0].soft != c.soft {
			t.Errorf("%s: foldedVerdicts = %+v, want {%s %q soft=%v}", name, hits, c.word, c.bound, c.soft)
		}
	}
	for name, body := range map[string]string{
		"no key":       "Verdictive: DEFECT",
		"bare heading": "## Verdict",
	} {
		if hits := foldedVerdicts(body); len(hits) != 0 {
			t.Errorf("%s: read %+v", name, hits)
		}
	}
	// Round 8: a value that is not an approving word is a hit whatever it
	// says; foldVeto then vetoes it, because only an approving word is let go.
	for name, body := range map[string]string{
		"prose":          "verdict: the round-5 finding is gone",
		"short word":     "verdict: ok",
		"heading, prose": "## Verdict\n\nthe round-5 finding is gone",
	} {
		if hits := foldedVerdicts(body); len(hits) != 1 || hits[0].soft {
			t.Errorf("%s: read %+v, want one hard hit", name, hits)
		}
	}
}

func TestFoldVetoOlderRoundsAndFailClosed(t *testing.T) {
	approving := summary(headSHA, "1 agent, opus", "MERGE-OK")
	for name, c := range map[string]struct {
		body      string
		approving bool
		want      bool
	}{
		"older full sha":              {"Verdict: DEFECT at " + secOldSHA, false, false},
		"older prefix":                {"Verdict: DEFECT at " + secOldSHA[:7], false, false},
		"head full sha":               {"Verdict: DEFECT at " + headSHA, false, true},
		"head prefix":                 {"Verdict: DEFECT at " + headSHA[:7], false, true},
		"head extended":               {"Verdict: DEFECT at " + headSHA + "0", false, true},
		"short hex naming nothing":    {"Verdict: DEFECT at dead", false, true},
		"approving word, head":        {"Verdict: MERGE-OK at " + headSHA, false, false},
		"approving word, no bound":    {"Verdict: MERGE-OK", false, false},
		"unbound quote, plain":        {"> Verdict: DEFECT", false, true},
		"unbound quote, approving":    {"> Verdict: DEFECT", true, false},
		"quote bound to head":         {"> Verdict: DEFECT at " + headSHA, true, true},
		"quote bound to older":        {"> Verdict: DEFECT at " + secOldSHA, false, false},
		"plain line, approving":       {"Verdict: DEFECT", true, true},
		"table, approving":            {"| r | v |\n|---|---|\n| 5 | Verdict: DEFECT |", true, false},
		"table, plain":                {"| r | v |\n|---|---|\n| 5 | Verdict: DEFECT |", false, true},
		"pipes, no table, approving":  {"| 5 | Verdict: DEFECT |", true, true},
		"a soft then a plain defect":  {"> Verdict: DEFECT\nVerdict: DEFECT", true, true},
		"a plain approval, then soft": {"Verdict: MERGE-OK\n> Verdict: DEFECT", true, false},
	} {
		if got := foldVeto(c.body, headSHA, c.approving); got != c.want {
			t.Errorf("%s: foldVeto = %v, want %v", name, got, c.want)
		}
	}
	if got := verdictOf(approving+"\n> Verdict: DEFECT at "+secOldSHA+"\n", headSHA); got != approves {
		t.Errorf("an approval quoting an older defect: %d, want approves", got)
	}
}

func TestNamesHead(t *testing.T) {
	for run, want := range map[string]bool{
		"abc":             true,
		headSHA[:6]:       true,
		headSHA[:7]:       true,
		headSHA:           true,
		headSHA + "f":     true,
		secOldSHA[:7]:     false,
		"1234567":         false,
		headSHA[:6] + "f": false,
	} {
		if got := namesHead(run, headSHA); got != want {
			t.Errorf("namesHead(%q) = %v, want %v", run, got, want)
		}
	}
}
