package main

import "testing"

// noPanic runs f and reports a crash as a failed assertion, so that a guard whose
// removal makes the code index out of range fails the test by what it says, not by
// a stack trace.
func noPanic(t *testing.T, what string, f func()) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("%s: the guard is gone, the function crashed: %v", what, r)
		}
	}()
	f()
}

// A guard that only keeps an index in range is held by the value it returns at the
// edge, and by there being no crash.
func TestR14EdgeGuardsReturnTheirValue(t *testing.T) {
	// clex.go charLit: a quote that ends the line is not a character literal.
	noPanic(t, "charLit at the end of a line", func() {
		if n, ok := charLit("x'", 1); ok || n != 0 {
			t.Errorf("charLit(x', 1) = %d, %v, want 0, false", n, ok)
		}
	})
	// clex.go regexStart: a / with nothing before it begins a regex.
	noPanic(t, "regexStart at the start of a line", func() {
		forAt := -2
		for _, l := range []string{"/a/", "  \t/a/"} {
			forAt = -2
			if !regexStart(l, len(l)-3, &forAt, false, -1) {
				t.Errorf("regexStart(%q) = false, want true: nothing precedes the /", l)
			}
		}
	})
	// clex.go afterMemberDot: a word at the start of a line is a member name only
	// when the line before ended in a dot.
	noPanic(t, "afterMemberDot at the start of a line", func() {
		if !afterMemberDot("if(a)", 0, true) {
			t.Error("afterMemberDot(start, prevDot) = false, want true")
		}
		if afterMemberDot("if(a)", 0, false) {
			t.Error("afterMemberDot(start, !prevDot) = true, want false")
		}
		if afterMemberDot("  if(a)", 2, false) {
			t.Error("afterMemberDot(blanks, !prevDot) = true, want false")
		}
	})
	// clex.go indexWord: a word that is absent is -1.
	noPanic(t, "indexWord of an absent word", func() {
		for _, c := range []struct {
			s, w string
			want int
		}{{"abc", "x", -1}, {"ab xy", "x", -1}, {"ab x", "x", 3}, {"", "x", -1}} {
			if got := indexWord(c.s, c.w); got != c.want {
				t.Errorf("indexWord(%q, %q) = %d, want %d", c.s, c.w, got, c.want)
			}
		}
	})
}
