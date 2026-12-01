package main

import "testing"

// assistantToolUse is one entry holding a text and then a tool_use (id tu+use).
func assistantToolUse(t *testing.T, id, use, cmd, s string) string {
	return line(t, map[string]any{"type": "assistant", "uuid": id, "message": map[string]any{"role": "assistant",
		"content": []map[string]any{{"type": "text", "text": s},
			{"type": "tool_use", "id": "tu" + use, "name": "Bash", "input": map[string]any{"command": cmd}}}}})
}

// A probe excuses the claims written after it, not the one written before it.
func TestProbeExcusesOnlyWhatFollowsIt(t *testing.T) {
	u := user(t, "u1", "go")
	probe := func(id string) []string {
		return []string{toolUse(t, "a"+id, "Bash", "aiquota status </dev/null"), toolResult(t, "r"+id, "tua"+id, aiquotaAvailable)}
	}
	join := func(parts ...[]string) []string {
		out := []string{u}
		for _, p := range parts {
			out = append(out, p...)
		}
		return out
	}
	say := func(id string) []string { return []string{assistant(t, id, claim)} }
	cases := map[string]struct {
		ls      []string
		refused bool
	}{
		"claim before the probe":     {join(say("c1"), probe("0")), true},
		"claim after the probe":      {join(probe("0"), say("c1")), false},
		"before and after":           {join(say("c1"), probe("0"), say("c2")), true},
		"two probes, claim between":  {join(probe("0"), say("c1"), probe("2")), false},
		"claim, then two probes":     {join(say("c1"), probe("0"), probe("2")), true},
		"later probe, early claim":   {join(probe("0"), say("c1")), false},
		"claim in the probe's entry": {join([]string{assistantToolUse(t, "c1", "a0", "aiquota status </dev/null", claim), toolResult(t, "r0", "tua0", aiquotaAvailable)}), true},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if got := refused(t, c.ls...); got != c.refused {
				t.Fatalf("refused = %v, want %v", got, c.refused)
			}
		})
	}
}
