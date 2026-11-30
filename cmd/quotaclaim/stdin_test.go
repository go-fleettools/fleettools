package main

import "testing"

// Seen live on v0.205.0 (session ec604290, 2026-11-30 19:50): the assistant ran
// `aiquota status </dev/null` (verdict AVAILABLE), then wrote a text citing the
// figures, and the Stop hook refused twice. The program is recognised from
// whole words, and the closed-stdin suffix was one word too many.
func TestProbeWithClosedStdinIsAProbe(t *testing.T) {
	u := user(t, "u1", "go")
	probe := func(cmd, out string) []string {
		return []string{u, toolUse(t, "a0", "Bash", cmd), toolResult(t, "r0", "tua0", out), assistant(t, "a1", claim)}
	}
	cases := map[string]struct {
		ls      []string
		refused bool
	}{
		"aiquota status </dev/null, AVAILABLE": {probe("aiquota status </dev/null", aiquotaAvailable), false},
		"aiquota status </dev/null, EXHAUSTED": {probe("aiquota status </dev/null", aiquotaOK), false},
		"aiquota status < /dev/null":           {probe("aiquota status < /dev/null", aiquotaAvailable), false},
		"quotapace pace </dev/null":            {probe("quotapace pace </dev/null", quotapaceOK), false},
		"</dev/null alone is not a probe":      {probe("</dev/null", aiquotaAvailable), true},
		"< alone":                              {probe("aiquota status <", aiquotaAvailable), true},
		"output hidden stays no probe":         {probe("aiquota status > /dev/null </dev/null", aiquotaAvailable), true},
		"stdin from a file reads other input":  {probe("aiquota status <notes.md", aiquotaAvailable), true},
		"redirect then more":                   {probe("aiquota status </dev/null; true", aiquotaAvailable), true},
		"closed stdin, wrong shape":            {probe("aiquota status </dev/null", "usage: aiquota status"), true},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if got := refused(t, c.ls...); got != c.refused {
				t.Fatalf("refused = %v, want %v", got, c.refused)
			}
		})
	}
}

func TestStdinClosed(t *testing.T) {
	for _, tc := range []struct {
		in   []string
		want int
	}{
		{nil, 0},
		{[]string{"a"}, 1},
		{[]string{"</dev/null"}, 0},
		{[]string{"a", "</dev/null"}, 1},
		{[]string{"<", "/dev/null"}, 0},
		{[]string{"a", "b", "<", "/dev/null"}, 2},
		{[]string{"a", "<"}, 2},
		{[]string{"<", "x"}, 2},
	} {
		if got := len(stdinClosed(tc.in)); got != tc.want {
			t.Errorf("stdinClosed(%q) has %d words, want %d", tc.in, got, tc.want)
		}
	}
}
