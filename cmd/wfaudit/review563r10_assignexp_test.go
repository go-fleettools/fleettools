package main

import "testing"

// Round 10: `${NAME=w}` and `${NAME:=w}` assign NAME exactly as `NAME=w` does
// (and with `set -a` export it), so they carry the verdict of a standalone
// assignment: impure and a write for a name the scan does not track.
func TestR10AssigningExpansionIsAWrite(t *testing.T) {
	for _, tc := range []struct {
		script string
		write  bool
	}{
		{"set -a; : ${GOFLAGS:=-toolexec=./x}; go install example.com/t@v1.0.0", true},
		{"set -o allexport; : ${GOFLAGS=-toolexec=./x}; go version", true},
		{"set -a; GOFLAGS=x; go version", true}, // control: the plain spelling
		{": ${GIT_EXTERNAL_DIFF:=./x}; git diff", true},
		{": ${PATH:=x}", true},
		{": ${FOO=}", true},
		{": ${foo:=x}", false}, // a name the scan tracks
		{": ${GOFLAGS:-x}", false},
		{": ${GOFLAGS:+x}", false},
		{"go version", false},
	} {
		safe, v := scanVerdict(tc.script)
		if !safe {
			t.Errorf("scanVerdict(%q) is unreadable; the case must stay a read script", tc.script)
			continue
		}
		if v.writes != tc.write || (tc.write && !v.impure) {
			t.Errorf("scanVerdict(%q) writes=%v impure=%v, want writes=%v", tc.script, v.writes, v.impure, tc.write)
		}
		if _, danger := scanScript(tc.script); danger != tc.write {
			t.Errorf("scanScript(%q) danger=%v, want %v", tc.script, danger, tc.write)
		}
	}
}
