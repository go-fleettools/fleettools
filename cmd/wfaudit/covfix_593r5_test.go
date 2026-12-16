package main

import (
	"strings"
	"testing"
)

// Round 5 of the review of #593: each refusal case was accepted before the
// fix (an awk program outside the fixed templates, a quoted redirection, a
// `read` from a file, an unquoted expansion in an operand position).
func TestFixCoverGateReview593r5Refusals(t *testing.T) {
	step := func(s string) string { return "          " + s + "\n" }
	ok := "[ " + pctExpr + " = \"100.0%\" ] || exit 1; "
	const tmpl = "none of the known gate templates"
	cases := []struct{ name, body, reason string }{
		{"1 awk n++ / 1 then system", step(ok + "go tool cover -func=cover.out | awk '{n++ / 1; system(\"touch x\"); n / 1}'"), "(system)"},
		{"1b awk n++ / 1 then a file write", step(ok + "go tool cover -func=cover.out | awk '{n++ / 1; print \"w\" > \"out.txt\"; n / 1}'"), "writes a file or runs a command"},
		{"2 awk if (1) /\"/ ", step(ok + "go tool cover -func=cover.out | awk '{if (1) /\"/; x = \"\\\"\"}'"), tmpl},
		{"2b awk regexp then a write", step(ok + "go tool cover -func=cover.out | awk '{if (1) /\"/; print \"a\" > \"out.txt\"; x = \"\\\"\"}'"), "writes a file or runs a command"},
		{"3 read from a file", step("t=" + pctExpr + "; read s <build/status; [ \"$t$s\" = \"100.0%ok\" ] || exit 1"), "< redirection"},
		{"4a quoted redirection", step(ok + "true | tr -d x <\"want.txt\" || exit 1"), "< redirection"},
		{"4b digit and quoted redirection", step(ok + "true | tr -d x 0<'want.txt' || exit 1"), "< redirection"},
		{"5a unquoted $s in a test", step("t=" + pctExpr + "; s=\"100.0% -a -f build/ok\"; [ \"$t\" = $s ] || exit 1"), "unquoted expansion or glob"},
		{"5b unquoted $p in grep", step(ok + "p=\"FAIL test.log\"; true | grep -q $p && exit 1"), "unquoted expansion or glob"},
		{"5c unquoted $p with an option", step(ok + "p=\"-r FAIL\"; true | grep -q $p && exit 1"), "unquoted expansion or glob"},
		{"5d glob operand", step(ok + "true | grep -q PASS *.log || exit 1"), "unquoted expansion or glob"},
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

// A double-quoted $( ) that holds a single-quoted awk program is one gate, not a
// refusal (withoutSingles used to drop the quote that closed the double quote).
func TestFixCoverGateReview593r5QuotedSubstitutionIsRewritten(t *testing.T) {
	body := "          [ \"$(go tool cover -func=cover.out | tail -1 | awk '{print $NF}')\" = \"100.0%\" ] || exit 1\n"
	wf := covWorkflow(covStep(body))
	_, out, got := fixCov593(t, wf)
	if strings.Contains(out, "not rewritten: ") || got == wf {
		t.Errorf("the gate was not rewritten (changed=%v):\n%s", got != wf, out)
	}
}

func TestWithoutSingles593r5(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{`a 'b c' d`, `a   d`},
		{`"$(x | awk '{print $NF}')" = y`, `"$(x | awk  )" = y`},
		{`"a 'b' c"`, `"a 'b' c"`},
		{`"a\"b" 'c'`, `"a\"b"  `},
	} {
		if got := withoutSingles(c.in); got != c.want {
			t.Errorf("withoutSingles(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestWordRedirs593r5(t *testing.T) {
	for _, c := range []struct {
		src     string
		in, out bool
	}{
		{`x`, false, false}, {`<f`, true, false}, {`<"f"`, true, false}, {`0<'f'`, true, false},
		{`>f`, false, true}, {`2>&1`, false, true}, {`&>f`, false, true}, {`<<<`, true, false},
		{`"a<b"`, false, false}, {`'a>b'`, false, false}, {`"$(x <f)"`, false, false},
		{"`x <f`", false, false}, {`$(x >f)`, false, false}, {`a\<b`, false, false},
		// a word the scan cannot close is read as both, never as neither
		{`'a`, true, true}, {`"a`, true, true}, {"`a", true, true}, {`$(a`, true, true},
	} {
		in, out := wordRedirs(c.src)
		if in != c.in || out != c.out {
			t.Errorf("wordRedirs(%q) = %v,%v; want %v,%v", c.src, in, out, c.in, c.out)
		}
	}
}

func TestOperandsRefuseSplitAndInput593r5(t *testing.T) {
	for _, c := range []struct {
		src, why string
		nargs    int
	}{
		{`x "a" 'b'`, "", 3},
		{`x $a`, "unquoted expansion or glob", 0},
		{`x *.log`, "unquoted expansion or glob", 0},
		{`x [a]`, "unquoted expansion or glob", 0},
		{`x "$a"`, "", 2},
		{`x <f`, "< redirection", 0},
		{`x <"f"`, "< redirection", 0},
		{`x 0<'f'`, "< redirection", 0},
		{`x >f`, "", 1},
		{`x > f`, "", 1},
		{`x <<< "$a"`, "", 1},
	} {
		ws, why := lwords(c.src)
		if why != "" {
			t.Fatalf("lwords(%q): %q", c.src, why)
		}
		args, _, why := operands(ws)
		if (c.why == "") != (why == "") || !strings.Contains(why, c.why) || (why == "" && len(args) != c.nargs) {
			t.Errorf("operands(%q) = %d args, %q; want %d, %q", c.src, len(args), why, c.nargs, c.why)
		}
	}
}
