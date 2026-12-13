package main

import "testing"

// Round 9, F1: a write to a name the variable scan does not track is danger,
// whatever the name (bash evaluates a value assigned to an integer-typed
// variable as arithmetic, which can assign a name no fragment spells out).
func TestR9AnyUntrackedWriteIsDanger(t *testing.T) {
	for _, tc := range []struct {
		script string
		danger bool
	}{
		{"RANDOM=${k}VER=9", true},
		{"SECONDS=${k}VER=9", true},
		{"FOO=1", true},
		{"PATH=$PWD:$PATH", true},
		{"foo=1", false},
		{"foo=1; echo $foo", false},
		{"echo hi", false},
	} {
		_, danger := scanScript(tc.script)
		if danger != tc.danger {
			t.Errorf("scanScript(%q) danger=%v, want %v", tc.script, danger, tc.danger)
		}
	}
}
