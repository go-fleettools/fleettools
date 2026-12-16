package main

import (
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

// oldEventRe is the pattern validEvent replaced (fleettools#555).
var oldEventRe = regexp.MustCompile(`^[A-Za-z]{1,40}$`)

func eventCases() []string {
	return []string{
		"", "a", "Z", "PreToolUse", "Stop", "pre_tool", "pre-tool", "x1", " a", "a ", "a\n",
		"é", "aé", "\x00", "@", "[", "`", "{", "/", ":", "A@", "z{",
		strings.Repeat("a", 39), strings.Repeat("a", 40), strings.Repeat("a", 41),
		strings.Repeat("Z", 40), strings.Repeat("Z", 41) + "\n",
	}
}

func TestValidEventMatchesRegexp(t *testing.T) {
	for _, s := range eventCases() {
		if got, want := validEvent(s), oldEventRe.MatchString(s); got != want {
			t.Errorf("validEvent(%q) = %v, regexp says %v", s, got, want)
		}
	}
	// every single byte, alone and doubled
	for b := 0; b < 256; b++ {
		for _, s := range []string{string([]byte{byte(b)}), "a" + string([]byte{byte(b)})} {
			if got, want := validEvent(s), oldEventRe.MatchString(s); got != want {
				t.Errorf("validEvent(%q) = %v, regexp says %v", s, got, want)
			}
		}
	}
}

func FuzzValidEvent(f *testing.F) {
	for _, s := range eventCases() {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if got, want := validEvent(s), oldEventRe.MatchString(s); got != want {
			t.Fatalf("validEvent(%q) = %v, regexp says %v", s, got, want)
		}
	})
}

// TestHookBinaryLinksNoNetHTTP: the hook paths run before every tool call, and
// net/http drags crypto/tls, x509 and ~80 package inits into the binary
// (fleettools#555).
func TestHookBinaryLinksNoNetHTTP(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", ".").Output()
	if err != nil {
		t.Skipf("go list unavailable: %v", err)
	}
	for _, p := range strings.Fields(string(out)) {
		if p == "net/http" || p == "crypto/tls" || strings.HasSuffix(p, "internal/fleet") {
			t.Errorf("replystamp links %s", p)
		}
	}
}
