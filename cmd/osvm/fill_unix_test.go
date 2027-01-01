//go:build linux || darwin || freebsd || netbsd || openbsd || dragonfly

package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// The open itself refuses a symlink and does not block on a FIFO, whatever the
// name pointed at when it was looked at.
func TestOpenFillFlags(t *testing.T) {
	dir := t.TempDir()
	link, fifo := filepath.Join(dir, "link"), filepath.Join(dir, "fifo")
	if err := os.Symlink(writeTemp(t, secretValue, 0o600), link); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	if f, err := openFill(link); !errors.Is(err, syscall.ELOOP) {
		t.Errorf("symlink opened: %v %v", f, err)
	}
	f, err := openFill(fifo)
	if err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
}

func TestFillValueOpenedFileIsJudged(t *testing.T) {
	prevOpen, prevUID := openFill, fillUID
	t.Cleanup(func() { openFill, fillUID = prevOpen, prevUID })
	refused := func(path, want string) {
		t.Helper()
		b, err := fillValue(path)
		if b != nil || err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), path) {
			t.Errorf("want %q, got %q %v", want, b, err)
		}
	}

	good := writeTemp(t, secretValue, 0o600)
	fillUID = func() int { return os.Geteuid() + 1 }
	refused(good, "belongs to another user")
	fillUID = prevUID

	// Made readable by others between the look and the open.
	openFill = func(p string) (*os.File, error) {
		if err := os.Chmod(p, 0o644); err != nil {
			t.Fatal(err)
		}
		return prevOpen(p)
	}
	refused(writeTemp(t, secretValue, 0o600), "the opened file is not")

	// A failure that wraps nothing is still a failure, and says neither the
	// path nor what the error said.
	openFill = func(string) (*os.File, error) { return nil, errors.New(secretValue) }
	out, err := fillUserData([]byte("@A@"), []string{"A=" + good})
	if out != nil || err == nil || !strings.Contains(err.Error(), "cannot read the value file") ||
		strings.Contains(err.Error(), good) || strings.Contains(err.Error(), secretValue) {
		t.Errorf("%q %v", out, err)
	}

	// A descriptor that cannot be looked at.
	openFill = func(p string) (*os.File, error) {
		f, err := prevOpen(p)
		if err == nil {
			err = f.Close()
		}
		return f, err
	}
	refused(good, "file already closed")

	openFill = prevOpen
	refused(writeTemp(t, strings.Repeat("a", maxUserData+2), 0o600), "the file exceeds 49149 bytes")
}
