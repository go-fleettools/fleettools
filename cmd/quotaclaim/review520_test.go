package main

import "testing"

// Review of #520: probe ordering across blocks. A claim of the previous turn
// must not be excused by a probe of that turn; the same-entry order (tool_use
// then text) is reported, not asserted.
func TestReview520ProbeOrder(t *testing.T) {
	u := user(t, "u1", "go")
	after := line(t, map[string]any{"type": "assistant", "uuid": "c1", "message": map[string]any{"role": "assistant",
		"content": []map[string]any{
			{"type": "tool_use", "id": "tua0", "name": "Bash", "input": map[string]any{"command": "aiquota status </dev/null"}},
			{"type": "text", "text": claim}}}})
	if !refused(t, u, after, toolResult(t, "r0", "tua0", aiquotaAvailable)) {
		t.Log("tool_use then text in one entry: excused")
	} else {
		t.Log("tool_use then text in one entry: refused (conservative)")
	}
	// claim, probe, then a NEW user turn: the probe of the prior turn must not excuse
	if !refused(t, user(t, "u0", "a"), toolUse(t, "a0", "Bash", "aiquota status </dev/null"), toolResult(t, "r0", "tua0", aiquotaAvailable), u, assistant(t, "c1", claim)) {
		t.Error("a probe of the previous turn excused this turn's claim")
	}
}
