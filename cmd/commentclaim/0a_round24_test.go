package main

import "testing"

// These two run before every other test, and turn a panic of the code under test
// into an assertion failure: a guard that only prevents a crash is still held.

func TestR24CarriedQuoteStaysOpen(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("flowScan panicked on a carried quote that does not close: %v", r)
		}
	}()
	s := newYamlCont()
	s.flowScan(`k: ["a`)
	s.flowScan("still open ] }")
	if s.flow != 1 || s.q != '"' {
		t.Errorf("flow %d q %q after a line that does not close the quote, want 1 '\"'", s.flow, s.q)
	}
	s.flowScan(`end" ]`)
	if s.flow != 0 || s.q != 0 {
		t.Errorf("flow %d q %q after the closing line, want 0 and no quote", s.flow, s.q)
	}
}

func TestR24BlockScalarStartEmptyPrefix(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("blockScalarStart panicked on a blank prefix: %v", r)
		}
	}()
	for _, pre := range []string{"  ", "\t", " \t "} {
		if !blockScalarStart(pre) {
			t.Errorf("blockScalarStart(%q) = false, want true", pre)
		}
	}
}
