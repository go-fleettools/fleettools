package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const page = `[{"html_url":"u1","title":"t","body":"Timing deferred, load 248."},
{"html_url":"u2","title":"t","body":"Plain text."}]
{"items":[{"html_url":"u1","title":"t","body":"Timing deferred, load 248."},
{"html_url":"u3","title":"t","body":"Benchmarks skipped because the Mac load is 35."}]}`

func TestLoadReadsArraysAndSearchResults(t *testing.T) {
	items, err := Load(strings.NewReader(page))
	if err != nil || len(items) != 4 {
		t.Fatalf("%d items, err %v", len(items), err)
	}
	if _, err := Load(strings.NewReader(`{"items": 3}`)); err == nil {
		t.Error("a malformed page was read")
	}
	if _, err := Load(strings.NewReader(`not json`)); err == nil {
		t.Error("garbage was read")
	}
	// A page cut short is the decoder's own error, not a later one.
	if _, err := Load(strings.NewReader(`[{"html_url":"u1"`)); err == nil || !strings.Contains(err.Error(), "unexpected EOF") {
		t.Errorf("a truncated page: %v", err)
	}
}

func TestRunCountsAndDedups(t *testing.T) {
	f := filepath.Join(t.TempDir(), "p.json")
	if err := os.WriteFile(f, []byte(page), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errw bytes.Buffer
	if code := run([]string{f}, &out, &errw); code != 0 {
		t.Fatalf("code %d: %s", code, errw.String())
	}
	if !strings.Contains(out.String(), "texts 3, refused 2") || !strings.Contains(out.String(), "REFUSE u3") {
		t.Errorf("out %q", out.String())
	}
	if code := run(nil, &out, &errw); code != 64 {
		t.Errorf("no args: code %d", code)
	}
	errw.Reset()
	if code := run([]string{filepath.Join(t.TempDir(), "missing.json")}, &out, &errw); code != 1 || !strings.Contains(errw.String(), "no such file") {
		t.Errorf("missing file: code %d, %q", code, errw.String())
	}
	bad := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(bad, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := run([]string{bad}, &out, &errw); code != 1 {
		t.Errorf("bad file: code %d", code)
	}
}
