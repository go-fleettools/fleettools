package main

import (
	"errors"
	"runtime"
	"strings"
	"testing"
	"time"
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

// ⛔ Round 13 (review c, M2): the LAST point where the path is the home again
// decides, so nothing after the `~` spells the home a second time.
func TestTildeHomeTakesTheLastHomeInThePath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX separators")
	}
	t.Setenv("HOME", "/Users/alicex")
	for p, want := range map[string]string{
		"/Users/alicex/../../Users/alicex/../bobby/x": "~/../bobby/x",
		"/Users/alicex/../alicex/../bobby/x":          "~/../bobby/x",
		"/Users/alicex/../bobby/x":                    "~/../bobby/x",
		"/Users//alicex/../../Users/alicex/../bobby":  "~/../bobby",
	} {
		if got := tildeHome(p); got != want {
			t.Errorf("tildeHome(%q) = %q, want %q", p, got, want)
		}
	}
}

// ⛔ Round 13 (review c, M1): the walk over the path is linear. Quadruple the
// path: linear takes about 4 times as long, the Clean-per-separator version 16.
func TestTildeHomeIsLinear(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX separators")
	}
	t.Setenv("HOME", "/Users/alicex")
	mk := func(n int) string { return "/Users/bobby/" + strings.Repeat("a/", n) }
	best := func(p string) time.Duration {
		b := time.Duration(1 << 62)
		for i := 0; i < 9; i++ {
			t0 := time.Now()
			tildeHome(p)
			if d := time.Since(t0); d < b {
				b = d
			}
		}
		return b
	}
	small, large := best(mk(4000)), best(mk(16000))
	if ratio := float64(large) / float64(small+1); ratio > 9 {
		t.Errorf("4x the path took %.1fx the time (%v -> %v): not linear", ratio, small, large)
	}
}

// A home that is the root, or is empty, names nothing private: scrub leaves the text.
func TestScrubLeavesTextWhenHomeIsRootOrEmpty(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX separators")
	}
	for _, h := range []string{"/", "//", ""} {
		t.Setenv("HOME", h)
		for _, in := range []string{"open /x/y: denied", "open ./x: denied", "open x"} {
			if got := scrub(errors.New(in)); got != in {
				t.Errorf("HOME=%q: scrub(%q) = %q, want it unchanged", h, in, got)
			}
		}
	}
}

// ⛔ Round 13 (review c, M3 and L1): scrub finds the home in its unclean
// spellings, and does not cut another directory that merely starts with it.
func TestScrubUncleanSpellingsAndNameBoundary(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX separators")
	}
	t.Setenv("HOME", "/Users/alicex")
	for in, want := range map[string]string{
		"open /Users//alicex/x: denied":          "open ~/x: denied",
		"open /Users/./alicex/x: denied":         "open ~/x: denied",
		"open /Users/./alicex/../bobby: denied":  "open ~/../bobby: denied",
		"open /Users/alicex: denied":             "open ~: denied",
		"open /Users/alicex2/x: denied":          "open /Users/alicex2/x: denied",
		"open /Users/alicex.log: denied":         "open /Users/alicex.log: denied",
		"open /Users/alicex-old/x":               "open /Users/alicex-old/x",
		"stat /Users/alicex. then /Users/alicex": "stat ~. then ~",
	} {
		if got := scrub(errors.New(in)); got != want {
			t.Errorf("scrub(%q) = %q, want %q", in, got, want)
		}
	}
}
