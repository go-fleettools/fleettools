package main

import (
	"strings"
	"testing"
)

// Each refusal of planGate is asserted by its own message, so that a check
// another one backs up (the allow-list at the end) cannot hide a deleted guard.
func TestPlanGateRefusalReasons609c(t *testing.T) {
	check := "[ \"$t\" = \"100.0%\" ] || exit 1\n"
	for name, c := range map[string]struct{ script, want string }{
		"loop": {rvHead + rvSet + "for x in 1; do\necho $x\ndone\n" + check, "loop or a case"},
		"declare a gate variable": {rvHead + rvSet + "declare t=100.0%\n" + check,
			"assigns $t"},
		"printf -v a gate variable": {rvHead + rvSet + "printf -v t 100.0%%\n" + check,
			"assigns $t"},
		"gate closes an if": {rvHead + "if true; then\n" + strings.TrimSuffix(rvSet, "\n") + "; fi\n" + check,
			"opens or closes an if"},
		"stray fi":        {rvHead + "fi\n" + rvSet + check, "an fi of the step closes an if"},
		"unbalanced rest": {rvHead + "( echo a\n" + rvSet + check, "not balanced"},
		"gate opens a group": {rvHead + rvSet + "( " + check + "echo x )\n",
			"opens or closes a ( ) or { } group"},
	} {
		_, why := planGate(c.script, coverTotalLines(c.script), "")
		if !strings.Contains(why, c.want) {
			t.Errorf("%s: refused with %q, want a message holding %q", name, why, c.want)
		}
	}
	// stepHazard on its own: an allowed command word does not excuse a step that
	// does not balance, nor one nested too deep
	for name, s := range map[string]string{
		"unbalanced":  "echo a )\n",
		"unclosed":    "echo $(echo a\n",
		"nested deep": "echo " + strings.Repeat("$(echo ", 300) + strings.Repeat(")", 300) + "\n",
	} {
		if why := stepHazard(codeLines(s)); !strings.Contains(why, "too deep or does not balance") {
			t.Errorf("stepHazard %s: %q", name, why)
		}
	}
}
