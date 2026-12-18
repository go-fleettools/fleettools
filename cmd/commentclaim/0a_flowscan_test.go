package main

import "testing"

// TestR23FlowScanUnclosedQuote is named to run before every other test: a mutant
// that lets flowScan read past an unclosed quote panics, and the first test to
// reach it must say so by an assertion, not by crashing the suite.
func TestR23FlowScanUnclosedQuote(t *testing.T) {
	for _, c := range []struct {
		name string
		line string
		flow int
		q    byte
	}{
		{"outside flow the quote is text and ends the scan", "k: 'a [", 0, 0},
		{"inside flow the quote is carried", "k: [ 'a", 1, '\''},
		{"inside flow the brackets after it are not counted", "k: [ 'a [", 1, '\''},
	} {
		s := newYamlCont()
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("%s: flowScan panicked: %v", c.name, r)
				}
			}()
			s.flowScan(c.line)
		}()
		if s.flow != c.flow || s.q != c.q {
			t.Errorf("%s: flow=%d q=%q, want flow=%d q=%q", c.name, s.flow, s.q, c.flow, c.q)
		}
	}
}
