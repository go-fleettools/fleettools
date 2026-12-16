package main

import (
	"strings"
	"testing"
)

// Round 4 of the review of #593: each case was accepted before the fix.
func TestFixCoverGateReview593r4Refusals(t *testing.T) {
	step := func(s string) string { return "          " + s + "\n" }
	ok := "[ " + pctExpr + " = \"100.0%\" ] || exit 1; "
	cases := []struct{ name, body, reason string }{
		{"1a quoted -a -f", step(ok + "[ \"$t\" = x '-a' '-f' build/ok ] || exit 1"), "not one comparison"},
		{"1b quoted -o -f", step(ok + "[ \"$t\" = x \"-o\" \"-f\" .allow-low ] || exit 1"), "not one comparison"},
		{"2a < redirection", step(ok + "true | grep -q PASS <results.txt || exit 1"), "< redirection"},
		{"2b < redirection nested", step(ok + "[ \"$t$(true | grep -c FAIL <test.log)\" = x ] || exit 1"), "< redirection"},
		{"3 grep --regexp", step(ok + "true | grep -q --regexp=PASS results.txt || exit 1"), "option --regexp=PASS"},
		{"4 BEGIN then a main rule", step(ok + "awk 'BEGIN{FS=\":\"} /FAIL/{exit 1}' test.log"), "none of the known gate templates"},
		{"5 ARGV[ARGC++]", step(ok + "true | awk 'BEGIN{ARGV[ARGC++]=\"test.log\"} /FAIL/{exit 1}'"), "ARGV"},
		{"6a print piped after ||", step(ok + "go tool cover -func=cover.out | awk '{print $1 || 0 | \"sh\"}'"), "writes a file or runs a command"},
		{"6b gawk --source", step(ok + "go tool cover -func=cover.out | gawk --source='BEGIN{system(\"touch x\")}'"), "is not one the check understands"},
		{"6c sed program in a variable", step("p='w out.txt'") + step(ok+"go tool cover -func=cover.out | sed -n \"$p\""), "single-quoted word"},
		{"7a sed -f", step(ok + "go tool cover -func=cover.out | sed -f prog.sed"), "option -f"},
		{"7b set +eu", step("set +eu") + step("[ "+pctExpr+" = \"100.0%\" ]"), "set +e"},
		{"7c ; inside an awk string", step("go tool cover -func=cover.out | awk '{print \"a;b\" > \"out.txt\"; if ($3+0 < 100) exit 1}'"), "none of the known gate templates"},
		{"8 tr reads a file", step(ok + "true | tr -d x <want.txt || exit 1"), "< redirection"},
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

func TestAwkProgramWhy593r4(t *testing.T) {
	for _, c := range []struct {
		p     string
		want  bool // refused
		begin bool
	}{
		{`{print $3}`, false, false},
		{`BEGIN{x=1}`, false, true},
		{`BEGIN{x=1} BEGIN{y=2}`, false, true},
		{`BEGIN{x=1} {print}`, false, false},
		{`BEGIN{x=1} END{print x}`, false, false},
		{`BEGIN{print "a" > "/dev/stderr"}`, false, true},
		{`BEGIN{print "a" >> "/dev/null"; x=1}`, true, false},
		{`BEGIN{print "a" > "x.txt"}`, true, false},
		{`{print "a;b" > "x.txt"}`, true, false},
		{`{print > "/dev/stderrx"}`, true, false},
		{`{print > "/dev/stderr" "x"}`, true, false},
		{`{print | "sh"}`, true, false},
		{`{print $1 || 0 | "sh"}`, true, false},
		{`{print $1 || 0}`, true, false},
		{`{"date" | getline}`, true, false},
		{`{system("x")}`, true, false},
		{`BEGIN{ARGV[ARGC++]="f"}`, true, false},
		{`{x = ENVIRON["A"]}`, true, false},
		{`{@load "x"}`, true, false},
		{`/a;b/ {print}`, true, false},
		{`{print "a|b"}`, true, false},
		{`{print $1 / 2 > 1}`, true, false},
		{`{x = 1 # | "sh"` + "\n}", true, false},
		{`{print "open`, true, false},
		{`/open`, true, false},
	} {
		why, begin := awkProgramWhy(c.p)
		if (why != "") != c.want || (why == "" && begin != c.begin) {
			t.Errorf("awkProgramWhy(%q) = %q, begin=%v; want refused=%v begin=%v", c.p, why, begin, c.want, c.begin)
		}
	}
}

func TestSedProgramWhy593r4(t *testing.T) {
	for _, c := range []struct {
		p    string
		want bool // refused
	}{
		{`p`, false}, {`1p`, false}, {`$p`, false}, {`/a/p`, false}, {`/a/,/b/d`, false},
		{`s/a/b/g`, false}, {`s|a|b|2p`, false}, {`y/abc/xyz/`, false}, {`1!d`, false},
		{`{p;d}`, false}, {`2q5`, false}, {`s/[/]/x/`, true}, {`s/a/b/w out`, true},
		{`s/a/b/e`, true}, {`w out.txt`, true}, {`r f`, true}, {`e date`, true},
		{`1~2p`, false}, {`a text`, true}, {`s/a`, true}, {`s a b `, true},
	} {
		if got := sedProgramWhy(c.p) != ""; got != c.want {
			t.Errorf("sedProgramWhy(%q) refused=%v, want %v", c.p, got, c.want)
		}
	}
}

func TestLwords593r4(t *testing.T) {
	for _, c := range []struct {
		src      string
		n        int
		dyn, bad bool
	}{
		{`grep -q 'a b' "c d" e`, 5, false, false},
		{`x "$a" y`, 3, true, false},
		{"x `a b` y", 3, true, false},
		{`x $(a "b)" c) y`, 3, true, false},
		{`x ${a} y`, 3, true, false},
		{`x \- y`, 0, false, true},
		{`x 'a`, 0, false, true},
		{`x "a`, 0, false, true},
		{`x $(a`, 0, false, true},
		{"x \\\ny", 2, false, false},
		{`x <(a b) y`, 3, true, false},
	} {
		ws, why := lwords(c.src)
		if (why != "") != c.bad || (!c.bad && len(ws) != c.n) {
			t.Errorf("lwords(%q) = %d words, %q; want %d bad=%v", c.src, len(ws), why, c.n, c.bad)
			continue
		}
		if c.dyn {
			any := false
			for _, w := range ws {
				any = any || w.dyn
			}
			if !any {
				t.Errorf("lwords(%q): no dynamic word", c.src)
			}
		}
	}
	if !setPlusE.MatchString("+eu") || !setPlusE.MatchString("+e") || setPlusE.MatchString("-e") || setPlusE.MatchString("+u") {
		t.Errorf("setPlusE misreads an option cluster")
	}
}
