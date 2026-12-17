package main

import (
	"strings"
	"testing"
)

const rvHead = "go test -coverprofile=cover.out ./...\n"
const rvSet = "t=$(go tool cover -func=cover.out | tail -1 | awk '{print $3}')\n"
const rvGate = "go tool cover -func=cover.out | grep '^total:' | awk '{ if ($3+0 < 100) exit 1 }'\n"

func rvPlan(t *testing.T, name, s string) {
	t.Helper()
	plan, why := planGate(s, coverTotalLines(s), "")
	if why == "" {
		t.Errorf("ACCEPTED %s: lines %v", name, plan.lines)
	} else {
		t.Logf("refused %s: %s", name, why)
	}
}

func TestCdVariantsRefused609b(t *testing.T) {
	for name, pre := range map[string]string{
		"builtin cd":   "builtin cd sub\n",
		"command cd":   "command cd sub\n",
		"backslash cd": "\\cd sub\n",
		"quoted cd":    "\"cd\" sub\n",
		"eval cd":      "eval cd sub\n",
		"popd":         "popd\n",
		"source":       ". ./env.sh\n",
		"func cd":      "f() { cd sub; }\nf\n",
		"cd in subst":  "x=$(cd sub)\n",
		"then cd":      "if true; then cd sub; fi\n",
		"CDPATH":       "export CDPATH=/x\n",
	} {
		rvPlan(t, name, rvHead+pre+rvGate)
	}
}

func TestWarnOnlyNotCountedFailing609b(t *testing.T) {
	for name, body := range map[string]string{
		"exit in pipeline":       rvSet + "[ \"$t\" = \"100.0%\" ] || exit 1 | tr -d x\n",
		"test piped to true":     rvSet + "[ \"$t\" = \"100.0%\" ] | true\n",
		"test inside echo subst": rvSet + "echo \"$([ \"$t\" = \"100.0%\" ])\"\n",
		"exit inside echo subst": rvSet + "echo \"$([ \"$t\" = \"100.0%\" ] || exit 1)\"\n",
		"exit in backticks":      rvSet + "echo `[ \"$t\" = \"100.0%\" ] || exit 1`\n",
	} {
		rvPlan(t, name, rvHead+body)
	}
}

func TestWriteOutsideGateRefused609b(t *testing.T) {
	for name, body := range map[string]string{
		"override assignment":  rvSet + "t=100.0%\n[ \"$t\" = \"100.0%\" ] || exit 1\n",
		"conditional override": rvSet + "[ -n \"$SKIP_COVER\" ] && t=100.0%\n[ \"$t\" = \"100.0%\" ] || exit 1\n",
		"read override":        rvSet + "read t <<< 100.0%\n[ \"$t\" = \"100.0%\" ] || exit 1\n",
	} {
		rvPlan(t, name, rvHead+body)
	}
}

func TestHiddenCommandsRefused609b(t *testing.T) {
	for name, body := range map[string]string{
		"check in ${0:+$()}":  "t=\"$(go tool cover -func=cover.out | tail -1 | awk '{print $3}')${0:+$(./scripts/check.sh >/dev/null)}\"\n[ \"$t\" = \"100.0%\" ] || exit 1\n",
		"write in ${t#$()}":   rvSet + "[ \"${t#$(echo \"$t\" >coverage.txt)}\" = \"100.0%\" ] || exit 1\n",
		"awk func shadow":     "awk() { ./scripts/check.sh || exit 1; command awk \"$@\"; }\n" + rvSet + "[ \"$t\" = \"100.0%\" ] || exit 1\n",
		"tail func shadow 1l": "tail() { ./scripts/check.sh || exit 1; command tail \"$@\"; }\n" + rvGate,
	} {
		rvPlan(t, name, rvHead+body)
	}
}

// a function definition is refused for itself, with no hazard word in its body
func TestFunctionDefinitionRefusedAlone609b(t *testing.T) {
	for name, body := range map[string]string{
		"name()":        "awk() { ./scripts/check.sh || exit 1; }\n",
		"name ( )":      "awk ( ) { ./scripts/check.sh || exit 1; }\n",
		"function name": "function awk { ./scripts/check.sh || exit 1; }\n",
	} {
		if why := stepHazard(codeLines(rvHead + body + rvSet)); !strings.Contains(why, "defines a function") {
			t.Errorf("%s: %q", name, why)
		}
	}
	for _, ok := range []string{"x=$(echo a)", "echo functional"} {
		if why := stepHazard([]string{ok}); why != "" {
			t.Errorf("%q refused: %s", ok, why)
		}
	}
}

// The refusal is by default: a construct nobody named is refused because it is not
// on the allow-list, and a name on the list, quoted or escaped, is read as what it is.
func TestUnlistedConstructRefusedByDefault609b(t *testing.T) {
	for name, pre := range map[string]string{
		"trap":          "trap 'cd sub' DEBUG\n",
		"exec fd":       "exec 3<&0\n",
		"alias":         "alias go=./scripts/check.sh\n",
		"here-doc":      "cat <<EOF\nx\nEOF\n",
		"coproc":        "coproc ./scripts/check.sh\n",
		"proc subst":    "cat <(./scripts/check.sh)\n",
		"enable":        "enable -n test\n",
		"hash":          "hash -p ./x go\n",
		"time":          "time go version\n",
		"unlisted cmd":  "zzunlisted --flag\n",
		"var as cmd":    "$X sub\n",
		"quoted listed": "\"go\" version\n",
		"${ } form":     "echo ${X:-$(true)}\n",
		"${ } any":      "echo ${X/a/$(true)}\n",
	} {
		s := rvHead + pre + rvSet + "[ \"$t\" = \"100.0%\" ] || exit 1\n"
		if why := stepHazard(codeLines(s)); why == "" {
			t.Errorf("%s: accepted", name)
		} else if !strings.Contains(why, "allow-list") && !strings.Contains(why, "${ }") {
			t.Errorf("%s: refused for another reason: %s", name, why)
		}
	}
	// what is on the list is accepted, with a GitHub expression and a plain ${name}
	ok := rvHead + "echo ${{ matrix.go }} ${HOME} ${1} ${X:-y} ${total##* }\n./scripts/check.sh\n" + rvSet + "[ \"$t\" = \"100.0%\" ] || exit 1\n"
	if why := stepHazard(codeLines(ok)); why != "" {
		t.Errorf("an allowed step was refused: %s", why)
	}
}

// rvBalancedOK names the shapes whose rewrite is correct when it balances: the
// e2e test compares their exit status with the original's.
var rvBalancedOK = map[string]bool{
	"outer if fi":              true,
	"brace close in gate line": true,
	"subshell group lines":     true,
}

func TestRewriteStructure609b(t *testing.T) {
	for name, body := range map[string]string{
		"while do multi":           rvSet + "while [ \"$t\" != \"100.0%\" ]; do\necho low\nexit 1\ndone\n",
		"for do multi":             rvSet + "for x in 1; do\n[ \"$t\" = \"100.0%\" ] || exit 1\ndone\n",
		"fi fi":                    rvSet + "if [ -n x ]; then\nif [ \"$t\" != \"100.0%\" ]; then\nexit 1\nfi; fi\n",
		"outer if fi":              "if [ -f cover.out ]; then\n" + rvSet + "[ \"$t\" = \"100.0%\" ] || exit 1\nfi\n",
		"brace close in gate line": "{ echo start\n" + rvSet + "[ \"$t\" = \"100.0%\" ] || exit 1; }\n",
		"subshell group lines":     "(\n" + rvSet + "[ \"$t\" = \"100.0%\" ] || exit 1\n) || echo low\n",
	} {
		s := rvHead + body
		plan, why := planGate(s, coverTotalLines(s), "")
		if why == "" {
			code := codeLines(s)
			drop := map[int]bool{}
			for _, l := range plan.lines {
				drop[l] = true
			}
			var rest []string
			for i, c := range code {
				if drop[i] && i != plan.first {
					continue
				}
				if i == plan.first {
					c = "covblocks --max 0 " + plan.profile
				}
				rest = append(rest, c)
			}
			// a group wholly inside the gate, or wholly around it, is cut
			// whole: accepted only if what the rewrite leaves still balances
			joined := strings.Join(rest, "\n")
			if !rvBalancedOK[name] {
				t.Errorf("ACCEPTED %s:\n%s", name, joined)
			} else if _, deep, unbal := rawSegmentsChecked(joined); deep || unbal || ifDepth(joined) != 0 {
				t.Errorf("rewrite of %s is not balanced:\n%s", name, joined)
			}
		} else {
			t.Logf("refused %s: %s", name, why)
		}
	}
}

func TestPlanGateIsLinear609b(t *testing.T) {
	for name, gen := range map[string]func(int) string{
		"if chain": func(k int) string {
			return rvHead + rvSet + strings.Repeat("if [ \"$t\" -lt 100 ]; then\n", k) + "exit 1\n" + strings.Repeat("fi\n", k)
		},
		"flat ifs": func(k int) string {
			return rvHead + rvSet + strings.Repeat("if [ \"$t\" != \"100.0%\" ]; then exit 1; fi\n", k)
		},
		"many vars": func(k int) string {
			var b strings.Builder
			b.WriteString(rvHead + rvSet)
			for i := 0; i < k; i++ {
				b.WriteString("t=$t$t\n")
			}
			return b.String()
		},
		"many backticks": func(k int) string { return rvHead + rvSet + strings.Repeat("echo `echo `", k) + "\n" },
		"subshells line": func(k int) string {
			return rvHead + strings.Repeat("( ", 60) + rvSet + strings.Repeat(") ", 60) + "\n" + strings.Repeat("[ \"$t\" = \"100.0%\" ] || exit 1\n", k)
		},
		"dquote nest": func(k int) string {
			return rvHead + rvSet + "echo " + strings.Repeat("\"$(echo ", 60) + strings.Repeat(")\"", 60) + "\n" + strings.Repeat("x=1\n", k)
		},
	} {
		// allocation counts are exact under load; 4x the input may cost about 4x
		// (linear), a quadratic step would cost 16x. No absolute byte bound.
		cost := func(k int) uint64 {
			s := gen(k)
			return allocOf(func() { planGate(s, coverTotalLines(s), "") })
		}
		cost(100)
		if a1, a4 := cost(1000), cost(4000); a4 > 6*a1 {
			t.Errorf("%s: k=1000 allocated %d KB, k=4000 %d KB: not linear", name, a1>>10, a4>>10)
		}
	}
}
