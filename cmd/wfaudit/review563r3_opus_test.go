package main

import "testing"

// Opus review of PR #563 at 98ad518: assignments that reach GOVER without the
// token GOVER and without a command in assignCmdRE.
func TestReview563r3AssignmentsTheScanMisses(t *testing.T) {
	use := "          go install " + secPkg + "@$GOVER\n"
	cases := []struct{ name, script string }{
		{"declare -n nameref", "          k=GO; declare -n r=\"${k}VER\"; r=v9.9.9\n"},
		{"mapfile of a computed name", "          k=GO; mapfile -t \"${k}VER\" <<< v9.9.9\n"},
		{"readarray of a computed name", "          k=GO; readarray -t \"${k}VER\" <<< v9.9.9\n"},
		{"unset of a computed name", "          k=GO; unset \"${k}VER\"\n"},
		{"let arithmetic", "          k=GO; let \"${k}VER=9\"\n"},
		{"backslash-quoted dot", "          \\. ./versions.env\n"},
		{"backslash-quoted eval", "          k=GO; e\\val \"${k}VER=v9.9.9\"\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gets, out, _ := secFix(t, review563r2Head+"      - run: |\n"+tc.script+use)
			if len(gets) != 0 {
				t.Errorf("pinned %v from env.GOVER while the script sets GOVER itself\n%s", gets, out)
			}
		})
	}
}
