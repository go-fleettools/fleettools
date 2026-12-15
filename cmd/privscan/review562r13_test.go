package main

import (
	"errors"
	"runtime"
	"strings"
	"testing"
)

// ⛔ Round 13 (M1): a path that climbs out of the home AND has an unclean prefix
// must not print the home account.
func TestTildeHomeClimbOutWithUncleanPrefixLeaksNothing(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX separators")
	}
	t.Setenv("HOME", "/Users/alicex")
	for _, p := range []string{
		"/Users//alicex/../bobby/x",
		"/Users/./alicex/../bobby/x",
		"//Users/alicex/../bobby/x",
		"/Users/bobby/../alicex/../carly/x",
		"/Users/alicex//../bobby/x",
		"/Users/alicex/./../bobby/x",
	} {
		if got := tildeHome(p); strings.Contains(got, "alicex") {
			t.Errorf("LEAK tildeHome(%q) = %q", p, got)
		}
	}
}

// ⛔ Round 13 (L2): a HOME written with a trailing slash is still scrubbed from an
// error that names the home directory itself.
func TestScrubCleansTheHome(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX separators")
	}
	t.Setenv("HOME", "/Users/alicex/")
	for _, msg := range []string{"open /Users/alicex: denied", "open /Users/alicex/x: denied"} {
		if got := scrub(errors.New(msg)); strings.Contains(got, "alicex") {
			t.Errorf("scrub(%q) = %q", msg, got)
		}
	}
}
