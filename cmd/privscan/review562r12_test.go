package main

import (
	"runtime"
	"strings"
	"testing"
)

// ⛔ Review 562 (dossier ee11008): neither the raw nor the cleaned prefix test is
// safe alone. 5 spellings of HOME x 11 paths: no output may hold the account.
func TestTildeHomeLeaksNoAccountOverFiftyFiveInputs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX separators")
	}
	homes := []string{"/Users/alicex", "/Users/alicex/", "/Users//alicex", "/Users/./alicex", "/Users/alicex/."}
	paths := []string{
		"/Users/alicex/secret", "/Users/alicex//secret", "/Users/alicex/./secret", "/Users//alicex/secret",
		"/Users/./alicex/secret", "/Users/bob/../alicex/secret", "/Users/alicex/", "///Users/alicex/secret",
		"/Users/alicex/../bob/secret", "/Users/alicex/a/../../bob/secret", "/Users/alicex",
	}
	leaks, n := 0, 0
	for _, h := range homes {
		t.Setenv("HOME", h)
		for _, p := range paths {
			n++
			if got := tildeHome(p); strings.Contains(got, "alicex") {
				leaks++
				t.Errorf("LEAK home=%q p=%q -> %q", h, p, got)
			}
		}
	}
	if n != 55 || leaks != 0 {
		t.Errorf("%d leaks of %d inputs, want 0 of 55", leaks, n)
	}
}

// A climb out of the home is still tilded (the raw fallback), and the home
// itself is "~".
func TestTildeHomeClimbOutAndHomeItself(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX separators")
	}
	t.Setenv("HOME", "/Users/alicex")
	for p, want := range map[string]string{
		"/Users/alicex/../bob/x": "~/../bob/x",
		"/Users/alicex":          "~",
		"/Users/alicex/":         "~",
	} {
		if got := tildeHome(p); got != want {
			t.Errorf("tildeHome(%q) = %q, want %q", p, got, want)
		}
	}
}

// Kills the deletion of the empty-home and home "/" guards on Unix.
func TestTildeHomeEmptyAndRootHomeRewriteNothingSpurious(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX separators")
	}
	t.Setenv("HOME", "")
	if got := tildeHome("./x"); got != "./x" {
		t.Errorf("empty HOME: tildeHome(./x) = %q, want it unchanged", got)
	}
	// An empty home cleans to "." — the path "." or "" must not become "~".
	for _, p := range []string{".", "", "./", "x"} {
		if got := tildeHome(p); got != p {
			t.Errorf("empty HOME: tildeHome(%q) = %q, want it unchanged", p, got)
		}
	}
	t.Setenv("HOME", "/")
	for p, want := range map[string]string{"//etc/x": "//etc/x", "/etc/x": "/etc/x", "/": "/"} {
		if got := tildeHome(p); got != want {
			t.Errorf("HOME=/: tildeHome(%q) = %q, want %q", p, got, want)
		}
	}
}
