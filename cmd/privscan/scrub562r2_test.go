package main

import (
	"errors"
	"strings"
	"testing"
)

func TestScrubWritesTheHomeAsATilde(t *testing.T) {
	h := t.TempDir()
	t.Setenv("HOME", h)
	t.Setenv("USERPROFILE", h)
	got := scrub(errors.New("open " + h + "/x/y: denied; again " + h))
	if strings.Contains(got, h) || got != "open ~/x/y: denied; again ~" {
		t.Errorf("scrub = %q", got)
	}
	if scrub(nil) != "" {
		t.Error("scrub(nil) must be empty")
	}
	if got := scrub(errors.New("plain")); got != "plain" {
		t.Errorf("scrub(plain) = %q", got)
	}
}

func TestReadBoundedRefusesADirectory(t *testing.T) {
	if _, err := readBounded(t.TempDir()); err == nil {
		t.Error("a directory was read as a file")
	}
}
