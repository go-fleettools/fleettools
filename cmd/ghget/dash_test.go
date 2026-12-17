package main

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
)

// "-" means stdout (POSIX), not a file named "-" (peer report 2026-12-17).
func TestDownloadDashWritesStdoutNotAFile(t *testing.T) {
	api, _, _ := twoHosts(t, func(w http.ResponseWriter, q *http.Request) { fmt.Fprint(w, "LOG BODY") })
	dir := t.TempDir()
	t.Chdir(dir)
	code, o, e := do(t, "--base", api, "--token-file", tokFile(t, 0o600), "--output", "-", "x")
	if code != 0 {
		t.Fatalf("code %d: %s", code, e)
	}
	if o != "LOG BODY" {
		t.Fatalf("stdout %q", o)
	}
	if got := entries(t, dir); len(got) != 0 {
		t.Fatalf("files left in the working directory: %v", got)
	}
	if strings.Contains(e, tok) || !strings.Contains(e, "8 bytes to stdout") {
		t.Fatalf("stderr %q", e)
	}
}

// An existing file named "-" is irrelevant to "-": --force is not needed and
// the file is left alone.
func TestDownloadDashIgnoresExistingFileNamedDash(t *testing.T) {
	api, _, _ := twoHosts(t, func(w http.ResponseWriter, q *http.Request) { fmt.Fprint(w, "B") })
	t.Chdir(t.TempDir())
	if err := os.WriteFile("-", []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, force := range [][]string{nil, {"--force"}} {
		args := append([]string{"--base", api, "--token-file", tokFile(t, 0o600), "--output", "-", "x"}, force...)
		if code, o, e := do(t, args...); code != 0 || o != "B" {
			t.Fatalf("code %d stdout %q: %s", code, o, e)
		}
	}
	if b, _ := os.ReadFile("-"); string(b) != "old" {
		t.Fatalf("file - overwritten: %q", b)
	}
}

func TestDownloadDashCapAndRefusals(t *testing.T) {
	api, _, _ := twoHosts(t, func(w http.ResponseWriter, q *http.Request) { fmt.Fprint(w, strings.Repeat("a", 300)) })
	t.Chdir(t.TempDir())
	f := tokFile(t, 0o600)
	code, o, _ := do(t, "--base", api, "--token-file", f, "--output", "-", "--max-bytes", "100", "x")
	if code != exitCap || len(o) != 100 {
		t.Fatalf("code %d, %d bytes on stdout", code, len(o))
	}
	for _, extra := range []string{"--paginate", "--field=a"} {
		if code, o, _ := do(t, "--base", api, "--token-file", f, "--output", "-", extra, "x"); code != 2 || o != "" {
			t.Fatalf("%s: code %d stdout %q", extra, code, o)
		}
	}
}

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errors.New("closed pipe") }

func TestCopyCapped(t *testing.T) {
	if n, err := copyCapped(&strings.Builder{}, strings.NewReader(strings.Repeat("a", 10)), 10); n != 10 || err != nil {
		t.Fatalf("body exactly at the cap: %d %v", n, err)
	}
	var sb strings.Builder
	if n, err := copyCapped(&sb, strings.NewReader(strings.Repeat("a", 11)), 10); n != 10 || err == nil || sb.Len() != 10 {
		t.Fatalf("one byte over: %d %v, wrote %d", n, err, sb.Len())
	}
	if _, err := copyCapped(failWriter{}, strings.NewReader("x"), 10); err == nil {
		t.Fatal("a failing stdout was not reported")
	}
}
