package main

import (
	"errors"
	"io"
	"io/fs"
	"os"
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
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Errorf("scrub(nil) panicked: %v", r)
			}
		}()
		if scrub(nil) != "" {
			t.Error("scrub(nil) must be empty")
		}
	}()
	if got := scrub(errors.New("plain")); got != "plain" {
		t.Errorf("scrub(plain) = %q", got)
	}
}

func TestReadBoundedFailsWhereAnOpenFileDoes(t *testing.T) {
	p := t.TempDir() + "/f"
	if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldStat, oldRead := statOpen, readAll
	defer func() { statOpen, readAll = oldStat, oldRead }()
	statOpen = func(*os.File) (fs.FileInfo, error) { return nil, errors.New("stat boom") }
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Errorf("a failed fstat went on to use its nil result: %v", r)
			}
		}()
		if _, err := readBounded(p); err == nil || !strings.Contains(err.Error(), "stat boom") {
			t.Errorf("a failed fstat: %v", err)
		}
	}()
	statOpen = oldStat
	readAll = func(io.Reader) ([]byte, error) { return nil, errors.New("read boom") }
	if _, err := readBounded(p); err == nil || !strings.Contains(err.Error(), "read boom") {
		t.Errorf("a failed read: %v", err)
	}
}

func TestReadBoundedRefusesADirectory(t *testing.T) {
	if _, err := readBounded(t.TempDir()); err == nil {
		t.Error("a directory was read as a file")
	}
}
