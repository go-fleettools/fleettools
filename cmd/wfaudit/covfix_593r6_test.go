package main

import (
	"strings"
	"testing"
)

// Round 6 of the review of #593: each case was rewritten before the fix.
func TestFixCoverGateReview593r6Refusals(t *testing.T) {
	step := func(s string) string { return "          " + s + "\n" }
	ok := "[ " + pctExpr + " = \"100.0%\" ] || exit 1; "
	pAwk := "awk -v p=\"$(go tool cover -func=cover.out | tail -1 | awk '{print $3+0}')\" "
	const tmpl = "not one of the gate shapes"
	const exitOdd = "not one of the gate shapes"
	cases := []struct{ name, body, reason string }{
		{"1 grep file glued to >", step(ok + "true | grep -q FAIL build.log>/dev/null && exit 1"), "glued to a file name"},
		{"1c awk file glued to >", step(ok + "true | awk '/FAIL/ {exit 1}' build.log>/dev/null"), "glued to a file name"},
		{"3 awk string comparison", step(ok + "go tool cover -func=cover.out | awk '{if ($3 < 100) exit 1}'"), tmpl},
		{"4 awk exit1 variable", step(pAwk + "'BEGIN { if (p < 100) exit1 = 1 }'"), exitOdd},
		{"5 awk exit and 1 on two lines", step(pAwk + "'BEGIN { if (p < 100) exit\n          1 }'"), exitOdd},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			wf := covWorkflow(covStep(c.body))
			_, out, got := fixCov593(t, wf)
			if !strings.Contains(out, "not rewritten: ") || !strings.Contains(out, c.reason) {
				t.Errorf("output lacks a refusal naming %q:\n%s", c.reason, out)
			}
			if got != wf {
				t.Errorf("a refused gate changed the file:\n%s", got)
			}
		})
	}
}

// [[ ]] does not split or expand its words: a variable there is one word.
func TestFixCoverGateReview593r6DoubleBracketIsRewritten(t *testing.T) {
	for _, body := range []string{
		"          t=" + pctExpr + "; [[ $t == \"100.0%\" ]] || exit 1\n",
		"          [[ $(go tool cover -func=cover.out | tail -1 | awk '{print $3}') == \"100.0%\" ]] || exit 1\n",
	} {
		wf := covWorkflow(covStep(body))
		_, out, got := fixCov593(t, wf)
		if strings.Contains(out, "not rewritten: ") || got == wf {
			t.Errorf("the gate was not rewritten (changed=%v):\n%s", got != wf, out)
		}
	}
}

func TestOperandsIn593r6(t *testing.T) {
	for _, c := range []struct {
		src   string
		dbl   bool
		why   string
		nargs int
	}{
		{`x build.log>/dev/null`, false, "glued to a file name", 0},
		{`x a>f`, false, "glued to a file name", 0},
		{`x 2>f`, false, "", 1},
		{`x &>f`, false, "", 1},
		{`x "a">f`, false, "glued to a file name", 0},
		{`x $a`, false, "unquoted expansion or glob", 0},
		{`x $a`, true, "", 2},
		{`x == $a`, true, "unquoted expansion or glob", 0},
		{`x != $a`, true, "unquoted expansion or glob", 0},
		{`x = *.log`, true, "unquoted expansion or glob", 0},
		{`$a == "x"`, true, "", 3},
	} {
		ws, why := lwords(c.src)
		if why != "" {
			t.Fatalf("lwords(%q): %q", c.src, why)
		}
		args, _, why := operandsIn(ws, c.dbl)
		if (c.why == "") != (why == "") || !strings.Contains(why, c.why) || (why == "" && len(args) != c.nargs) {
			t.Errorf("operandsIn(%q, %v) = %d args, %q; want %d, %q", c.src, c.dbl, len(args), why, c.nargs, c.why)
		}
	}
}

func TestAwkProgramWhy593r6(t *testing.T) {
	for _, c := range []struct {
		p    string
		okay bool
	}{
		{"{if ($3+0 < 100) exit 1}", true},
		{"{if ($NF+0 < 100) exit 1}", true},
		{"BEGIN { if (p < 100) { print p; exit 1 } }", false},
		{"{if ($3 < 100) exit 1}", false},
		{"{if ($NF < 100) exit 1}", false},
		{"{if (100 > $3) exit 1}", false},
		{"{if ($3+0 < 100) exit1 = 1}", false},
		{"{exit_code = 1}", false},
		{"{if ($3+0 < 100) exit\n1}", false},
		{"{if ($3+0 < 100) exit \n 1}", false},
		{"{if ($3+0 < 100) exit 1\n}", true},
	} {
		why, _ := awkProgramWhy(c.p, awkCall{})
		if (why == "") != c.okay {
			t.Errorf("awkProgramWhy(%q) = %q; want accepted=%v", c.p, why, c.okay)
		}
	}
}

// A command that follows a quoted assignment is not read by the check: the gate
// is refused, by the test branch and by the filter branch of foreignCheck alike.
func TestFixCoverGateReview593r6QuotedCommandWord(t *testing.T) {
	step := func(s string) string { return "          " + s + "\n" }
	cases := []struct{ name, body, reason string }{
		{"quoted assignment before [", step("t=" + pctExpr + "; A=\"$x\" [ \"$t\" = \"100.0%\" ] || exit 1"), "the gate holds a [ test the check cannot read (the command word cannot be read)"},
		{"quoted assignment before grep", step("[ " + pctExpr + " = \"100.0%\" ] || exit 1; true | A=\"x y\" grep -q FAIL && exit 1"), "the gate holds a grep the check cannot read (the command word cannot be read)"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			wf := covWorkflow(covStep(c.body))
			_, out, got := fixCov593(t, wf)
			if !strings.Contains(out, "not rewritten: ") || !strings.Contains(out, c.reason) {
				t.Errorf("output lacks a refusal naming %q:\n%s", c.reason, out)
			}
			if got != wf {
				t.Errorf("a refused gate changed the file:\n%s", got)
			}
		})
	}
}
