package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// directCalls matches a read of the fake cloud's call counts that bypasses its
// lock: f.calls[...], range f.calls, b.f.calls and the like.
var directCalls = regexp.MustCompile(`\bf\.calls\b`)

// TestNoTestReadsFakeCallsUnlocked keeps every test on callCount, callsMatching
// and callsSnapshot. A client that gave up on a timeout can leave a request in
// flight, whose handler still writes f.calls under f.mu: a direct read raced it
// and turned CI red under -race (TestRebootWaitUnfinishedActionAndMissingRequestID).
func TestNoTestReadsFakeCallsUnlocked(t *testing.T) {
	files, err := filepath.Glob("*_test.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("no test file read: %v", err)
	}
	scanned := 0
	for _, name := range files {
		if name == "fake_test.go" || name == "fakecalls_gate_test.go" {
			continue
		}
		body, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		scanned++
		for i, line := range strings.Split(string(body), "\n") {
			if directCalls.MatchString(line) {
				t.Errorf("%s:%d reads f.calls without f.mu; use f.callCount, f.callsMatching or f.callsSnapshot", name, i+1)
			}
		}
	}
	if scanned == 0 {
		t.Fatal("no test file scanned")
	}
}

// The pattern must catch the shapes that raced and leave other fakes alone.
func TestDirectCallsPattern(t *testing.T) {
	for line, want := range map[string]bool{
		`if f.calls["GET /x"] != 1 {`: true,
		`for k, n := range f.calls {`: true,
		`b.f.calls["GET /y"]`:         true,
		`f.callCount("GET /x")`:       false,
		`n.calls != 1`:                false,
		`f.callsSnapshot()`:           false,
	} {
		if directCalls.MatchString(line) != want {
			t.Errorf("%q: match != %v", line, want)
		}
	}
}
