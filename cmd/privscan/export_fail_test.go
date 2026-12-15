package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// flaky wraps a real file and fails where a disk fails.
type flaky struct {
	*os.File
	failWrite, failClose bool
}

func (f flaky) Write(b []byte) (int, error) {
	if f.failWrite {
		return 0, errors.New("disk full")
	}
	return f.File.Write(b)
}

func (f flaky) Close() error {
	f.File.Close()
	if f.failClose {
		return errors.New("close failed")
	}
	return nil
}

func exportWith(t *testing.T, args ...string) (code int, out, errOut string) {
	t.Helper()
	var o, e bytes.Buffer
	code = run(append([]string{"export", "--no-self"}, args...), &o, &e)
	return code, o.String(), e.String()
}

func TestWriteNewRemovesWhatItCouldNotFinish(t *testing.T) {
	old := openNew
	t.Cleanup(func() { openNew = old })
	for _, c := range []struct {
		name string
		f    flaky
		want string
	}{
		{"write", flaky{failWrite: true}, "disk full"},
		{"close", flaky{failClose: true}, "close failed"},
	} {
		p := filepath.Join(t.TempDir(), "o")
		openNew = func(p string, mode os.FileMode) (io.WriteCloser, error) {
			f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
			c.f.File = f
			return c.f, err
		}
		if err := writeNew(p, []byte("x"), 0o644); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err %v", c.name, err)
		}
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s: a half-written file was left", c.name)
		}
	}
	// And a real refusal: it never overwrites.
	openNew = old
	p := write(t, "exists", "keep")
	if err := writeNew(p, []byte("x"), 0o644); !errors.Is(err, fs.ErrExist) {
		t.Errorf("overwrite: %v", err)
	}
}

func TestReadBoundedSaysWhyItFailed(t *testing.T) {
	if _, err := readBounded(filepath.Join(t.TempDir(), "absent")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing file: %v", err)
	}
	if _, err := readBounded(t.TempDir()); err == nil {
		t.Error("a directory was read as an empty file")
	}
}

func TestExportOperandCountSaysSo(t *testing.T) {
	machine(t)
	for _, args := range [][]string{{"a"}, {"a", "b", "c"}} {
		code, _, errOut := exportWith(t, args...)
		if code != 2 || !strings.Contains(errOut, "want SRC OUT") {
			t.Errorf("%v: exit %d %q", args, code, errOut)
		}
	}
}

func TestExportExistingOutIsNamedAndSrcIsNotRead(t *testing.T) {
	machine(t)
	src := write(t, "s", "plain\n")
	for name, dst := range map[string]string{"another file": write(t, "o", "keep"), "SRC itself": src} {
		code, out, errOut := exportWith(t, src, dst)
		if code != 2 || !strings.Contains(errOut, "refusing to overwrite") || out != "" {
			t.Errorf("%s: exit %d out=%q err=%q", name, code, out, errOut)
		}
	}
}

func TestExportMissingParentStopsBeforeTheTable(t *testing.T) {
	machine(t)
	src := write(t, "s", "plain\n")
	code, out, errOut := exportWith(t, src, filepath.Join(t.TempDir(), "no", "such", "o"))
	if code != 2 || strings.Contains(out, "REPLACED") || errOut == "" {
		t.Errorf("exit %d out=%q err=%q", code, out, errOut)
	}
}

func TestExportReadBackFailureRemovesOut(t *testing.T) {
	machine(t)
	old := readBack
	t.Cleanup(func() { readBack = old })
	readBack = func(string) ([]byte, error) { return nil, errors.New("read back failed") }
	src := write(t, "s", "plain\n")
	dst := filepath.Join(t.TempDir(), "o")
	code, _, errOut := exportWith(t, src, dst)
	if code != 2 || !strings.Contains(errOut, "read back failed") {
		t.Errorf("exit %d err=%q", code, errOut)
	}
	if _, err := os.Stat(dst); !os.IsNotExist(err) {
		t.Error("OUT was left although it could not be checked")
	}
}

func TestExportMarkerFailuresNameTheirCause(t *testing.T) {
	sum := sha256.Sum256([]byte("plain\n"))
	name := hex.EncodeToString(sum[:])
	for _, c := range []struct {
		name  string
		setup func(t *testing.T) func() (string, error)
		want  string
	}{
		{"no config dir", func(t *testing.T) func() (string, error) {
			return func() (string, error) { return "", errors.New("no config home") }
		}, "no config home"},
		{"a file where the directory goes", func(t *testing.T) func() (string, error) {
			b := write(t, "blocker", "x")
			return func() (string, error) { return b, nil }
		}, "mkdir"},
		{"a directory where the marker goes", func(t *testing.T) func() (string, error) {
			base := t.TempDir()
			if err := os.MkdirAll(filepath.Join(base, "fleettools", "privscan", "exports", name), 0o700); err != nil {
				t.Fatal(err)
			}
			return func() (string, error) { return base, nil }
		}, "is a directory"},
	} {
		machine(t)
		configDir = c.setup(t)
		src := write(t, "s", "plain\n")
		dst := filepath.Join(t.TempDir(), "o")
		code, out, errOut := exportWith(t, src, dst)
		if code != 2 || !strings.Contains(errOut, c.want) || strings.Contains(out, "wrote") {
			t.Errorf("%s: exit %d out=%q err=%q", c.name, code, out, errOut)
		}
		if _, err := os.Stat(dst); !os.IsNotExist(err) {
			t.Errorf("%s: OUT was left without a marker", c.name)
		}
	}
}
