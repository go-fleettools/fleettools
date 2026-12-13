package main

import (
	"testing"
	"time"
)

// within runs f and fails the test when it does not return in time: a guard
// whose removal makes the lexer loop forever must fail an assertion, not hang
// the suite (mutsweep reads a hang as an unheld guard).
func r9Within(t *testing.T, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { f(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s did not return: the failure path no longer ends the scan", what)
	}
}

// word() must leave the position at the end of the script when a word fails,
// so that a caller ignoring the failure can neither loop nor index past it.
func TestR9WordFailureEndsTheScan(t *testing.T) {
	for _, s := range []string{"a\\\nb c", "a\\", "'abc d", "$(echo", "\"$(echo\"", "a`b c"} {
		l := &lexer{s: s}
		var ok bool
		r9Within(t, "word("+s+")", func() { ok = l.word() })
		if ok {
			t.Errorf("word(%q) = true, want false", s)
		}
		if l.i != len(s) {
			t.Errorf("word(%q) left i=%d, want %d", s, l.i, len(s))
		}
	}
}

// word0() on a failing expansion must return false at once rather than
// retry the same position.
func TestR9Word0ExpansionFailureReturns(t *testing.T) {
	for _, s := range []string{"$(echo", "x$(echo", "${", "\"$(echo\"", "`echo"} {
		l := &lexer{s: s}
		var ok bool
		r9Within(t, "word0("+s+")", func() { ok = l.word0() })
		if ok {
			t.Errorf("word0(%q) = true, want false", s)
		}
	}
}
