package main

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-fleettools/fleettools/internal/privpath"
)

// stepFails wraps a real temporary file and fails one named step, after doing
// the real work of Close so no descriptor leaks.
type stepFails struct {
	tempFile
	step string
}

func (s stepFails) Write(b []byte) (int, error) {
	if s.step == "write" {
		return 0, errors.New("write refused")
	}
	return s.tempFile.Write(b)
}

func (s stepFails) Chmod(m os.FileMode) error {
	if s.step == "chmod" {
		return errors.New("chmod refused")
	}
	return s.tempFile.Chmod(m)
}

func (s stepFails) Sync() error {
	if s.step == "sync" {
		return errors.New("sync refused")
	}
	return s.tempFile.Sync()
}

func (s stepFails) Close() error {
	err := s.tempFile.Close()
	if s.step == "close" {
		return errors.New("close refused")
	}
	return err
}

func failStep(t *testing.T, step string) {
	t.Helper()
	swapSeam(t, &createTemp, func(dir, pat string) (tempFile, error) {
		f, err := os.CreateTemp(dir, pat)
		if err != nil {
			return nil, err
		}
		return stepFails{f, step}, nil
	})
}

func TestReplaceFileFailsAtEachStepAndLeavesTheOriginalWhole(t *testing.T) {
	for _, step := range []string{"write", "chmod", "sync", "close"} {
		p := write(t, "f", "original")
		failStep(t, step)
		err := replaceFile(p, []byte("new"))
		if err == nil || !strings.Contains(err.Error(), step+" refused") {
			t.Errorf("%s: err = %v", step, err)
		}
		if got, _ := os.ReadFile(p); string(got) != "original" {
			t.Errorf("%s: the original changed: %q", step, got)
		}
		if ents, _ := os.ReadDir(filepath.Dir(p)); len(ents) != 1 {
			t.Errorf("%s: a temporary file was left: %v", step, ents)
		}
	}
}

func TestWriteTempFailsAtEachStepAndLeavesNothing(t *testing.T) {
	for _, step := range []string{"write", "chmod", "sync", "close"} {
		dir := t.TempDir()
		failStep(t, step)
		name, err := writeTemp(filepath.Join(dir, "o"), []byte("x"))
		if err == nil || !strings.Contains(err.Error(), step+" refused") || name != "" {
			t.Errorf("%s: name %q err = %v", step, name, err)
		}
		if ents, _ := os.ReadDir(dir); len(ents) != 0 {
			t.Errorf("%s: a temporary file was left: %v", step, ents)
		}
	}
}

func TestWriteTempNamesAFailedRemovalToo(t *testing.T) {
	failStep(t, "write")
	swapSeam(t, &removeFile, func(string) error { return errors.New("remove refused") })
	_, err := writeTemp(filepath.Join(t.TempDir(), "o"), []byte("x"))
	if err == nil || !strings.Contains(err.Error(), "write refused") || !strings.Contains(err.Error(), "remove refused") {
		t.Errorf("err = %v", err)
	}
}

func TestTemporaryFileCreationFailureIsReported(t *testing.T) {
	// The fake hands back a WORKING file beside the error, so a caller that
	// ignores the error carries on and returns success, which the assertions
	// below catch by value, not by a nil dereference.
	swapSeam(t, &createTemp, func(dir, pat string) (tempFile, error) {
		f, err := os.CreateTemp(dir, pat)
		if err != nil {
			return nil, err
		}
		t.Cleanup(func() { os.Remove(f.Name()) })
		return f, errors.New("no temp")
	})
	p := write(t, "f", "original")
	if err := replaceFile(p, []byte("n")); err == nil || !strings.Contains(err.Error(), "no temp") {
		t.Errorf("replaceFile: %v", err)
	}
	if _, err := writeTemp(filepath.Join(t.TempDir(), "o"), nil); err == nil || !strings.Contains(err.Error(), "no temp") {
		t.Errorf("writeTemp: %v", err)
	}
}

func TestReplaceFileReportsAFailedStat(t *testing.T) {
	swapSeam(t, &statFile, func(n string) (os.FileInfo, error) {
		fi, _ := os.Stat(n) // a usable value beside the error: ignoring the error must show as a wrong result
		return fi, errors.New("stat refused")
	})
	p := write(t, "f", "original")
	if err := replaceFile(p, []byte("n")); err == nil || !strings.Contains(err.Error(), "stat refused") {
		t.Errorf("err = %v", err)
	}
	if got, _ := os.ReadFile(p); string(got) != "original" {
		t.Errorf("the original changed: %q", got)
	}
}

func TestReplaceFileNamesTheMissingFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "gone.md")
	err := replaceFile(p, nil)
	if !errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), "gone.md") {
		t.Errorf("err = %v", err)
	}
}

func TestBackupPathReportsAFailedAbs(t *testing.T) {
	swapSeam(t, &absPath, func(string) (string, error) { return "", errors.New("abs refused") })
	if _, err := backupPath("x"); err == nil || !strings.Contains(err.Error(), "abs refused") {
		t.Errorf("err = %v", err)
	}
}

func TestPublishKeepsTheTemporaryWhenOutExistsWithoutTryingARename(t *testing.T) {
	dir := t.TempDir()
	tmp := filepath.Join(dir, "t")
	os.WriteFile(tmp, []byte("new"), 0o644)
	swapSeam(t, &linkFile, func(a, b string) error { return fmt.Errorf("link: %w", fs.ErrExist) })
	swapSeam(t, &renameFile, func(a, b string) error { t.Error("a rename was tried after the link said OUT exists"); return nil })
	if err := publish(tmp, filepath.Join(dir, "d")); !errors.Is(err, fs.ErrExist) {
		t.Errorf("err = %v", err)
	}
}

func TestExportRefusesAMalformedRepoBeforeAnyRead(t *testing.T) {
	machine(t)
	called := false
	swapSeam(t, &ghAPI, func(...string) ([]byte, error) { called = true; return []byte(`{"tree":[]}`), nil })
	src := write(t, "s", "plain\n")
	dst := filepath.Join(t.TempDir(), "o")
	code, _, errOut := exportWith(t, "--repo", "noslash", src, dst)
	if code != 2 || !strings.Contains(errOut, "--repo") || called {
		t.Errorf("exit %d called=%v err=%q", code, called, errOut)
	}
	if _, err := os.Lstat(dst); err == nil {
		t.Error("OUT exists")
	}
}

func TestExportReportsAFailureToGiveTheCheckedFileItsName(t *testing.T) {
	machine(t)
	swapSeam(t, &linkFile, func(a, b string) error { return errors.New("no links") })
	swapSeam(t, &renameFile, func(a, b string) error { return errors.New("no rename") })
	src := write(t, "s", "plain\n")
	dir := t.TempDir()
	dst := filepath.Join(dir, "o")
	code, out, errOut := exportWith(t, src, dst)
	if code != 2 || !strings.Contains(errOut, "cannot give the checked file its name") || strings.Contains(out, "wrote") {
		t.Errorf("exit %d out=%q err=%q", code, out, errOut)
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 0 {
		t.Errorf("files left: %v", ents)
	}
}

func TestRollIgnoresAnEmptyAccountAndCountsEachTextOnce(t *testing.T) {
	var r roll
	r.add("", "x#1")
	if len(r.order) != 0 || r.texts != nil {
		t.Errorf("an empty account was recorded: %v %v", r.order, r.texts)
	}
	r.add("a", "x#1")
	r.add("a", "x#1")
	r.add("a", "x#2")
	if got := len(r.texts["a"]); got != 2 {
		t.Errorf("texts = %v, want 2 distinct", r.texts["a"])
	}
}

func TestRollReportSortsByCountThenName(t *testing.T) {
	var r roll
	r.add("b", "1")
	r.add("b", "2")
	r.add("c", "1")
	r.add("c", "2")
	r.add("a", "1")
	var out bytes.Buffer
	r.report(&out, "", "")
	got := out.String()
	ib, ic, ia := strings.Index(got, "  b "), strings.Index(got, "  c "), strings.Index(got, "  a ")
	if !(ib >= 0 && ib < ic && ic < ia) {
		t.Errorf("order wrong (b=%d c=%d a=%d):\n%s", ib, ic, ia, got)
	}
}

func TestSelfAccountIsTheFirstSelfName(t *testing.T) {
	n := privpath.SelfNames()
	if len(n) == 0 {
		t.Skip("this machine names no account")
	}
	if got := selfAccount(); got != n[0] || got == "" {
		t.Errorf("selfAccount = %q, want %q", got, n[0])
	}
}

func TestForgeTextReportsAFailedRead(t *testing.T) {
	swapSeam(t, &ghAPI, func(...string) ([]byte, error) { return nil, errors.New("api refused") })
	if _, err := forgeText("o/r"); err == nil || !strings.Contains(err.Error(), "api refused") {
		t.Errorf("err = %v", err)
	}
}

func TestForgeTextReportsUndecodableOutput(t *testing.T) {
	swapSeam(t, &ghAPI, func(...string) ([]byte, error) { return []byte("{not json"), nil })
	if _, err := forgeText("o/r"); err == nil || !strings.Contains(err.Error(), "o/r") {
		t.Errorf("err = %v", err)
	}
}

func TestDecodeItemsRefusesGarbageAndNamesWhatItWasReading(t *testing.T) {
	type result struct {
		got []item
		err error
	}
	done := make(chan result, 1)
	go func() {
		g, e := decodeItems([]byte(`[{"number":1,"body":"a"}] garbage`), "o/r", "comment")
		done <- result{g, e}
	}()
	var res result
	select {
	case res = <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("decodeItems did not return on undecodable input")
	}
	got, err := res.got, res.err
	if err == nil || !strings.Contains(err.Error(), "o/r comment") || !strings.Contains(err.Error(), "invalid character") {
		t.Errorf("err = %v", err)
	}
	if len(got) != 1 {
		t.Errorf("the page read before the garbage was dropped: %v", got)
	}
}

func TestReportSaysCleanOnlyWhenNothingWasFound(t *testing.T) {
	var out bytes.Buffer
	report(&out, options{}, "f.md", nil)
	if got := out.String(); got != "f.md: clean\n" {
		t.Errorf("clean: %q", got)
	}
	out.Reset()
	report(&out, options{}, "f.md", privpath.Scan("see /Users/alicia/x"))
	if got := out.String(); !strings.HasPrefix(got, "f.md: 1 finding(s)\n") {
		t.Errorf("dirty: %q", got)
	}
}
