package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// cloneWith builds a one-commit clone whose origin is a GitHub URL, and points
// the checker at an httptest server answering handler.
func cloneWith(t *testing.T, handler http.HandlerFunc) string {
	t.Helper()
	srv := httptest.NewServer(handler)
	tok := filepath.Join(t.TempDir(), "tok")
	if err := os.WriteFile(tok, []byte("t0k\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldBase, oldTok := apiBase, tokenPath
	apiBase, tokenPath = srv.URL, tok
	t.Cleanup(func() { srv.Close(); apiBase, tokenPath = oldBase, oldTok })

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte("package a\n\n// Hello says hi.\nfunc Hello() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init", "-q"}, {"remote", "add", "origin", "https://github.com/o/r.git"},
		{"add", "."}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "x"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	return dir
}

func runVerbs(t *testing.T, args ...string) string {
	t.Helper()
	var out, errb bytes.Buffer
	run(args, &out, &errb)
	return out.String()
}

func TestStaleCloneIsCurrent(t *testing.T) {
	dir := cloneWith(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"status":"identical","ahead_by":0,"behind_by":0}`))
	})
	got := runVerbs(t, "--match", "hello", dir)
	if !strings.Contains(got, "current:") || strings.Contains(got, "STALE") || strings.Contains(got, "UNREAD") {
		t.Fatalf("want a current line only:\n%s", got)
	}
}

func TestStaleCloneBehindSaysSoOnTheZero(t *testing.T) {
	dir := cloneWith(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/repos/o/r/compare/") || !strings.HasSuffix(r.URL.Path, "...HEAD") {
			t.Errorf("path %s", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer t0k" {
			t.Errorf("token not sent from the file")
		}
		w.Write([]byte(`{"status":"ahead","ahead_by":7,"behind_by":0}`))
	})
	got := runVerbs(t, "--match", "nothingmatches", dir)
	for _, want := range []string{"STALE -- ", "7 commit(s) behind o/r", "ALSO: a clone read above is STALE"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q:\n%s", want, got)
		}
	}
	head, _ := gitRead(dir, "rev-parse", "HEAD")
	if !strings.Contains(got, head[:12]) {
		t.Fatalf("HEAD %s not named:\n%s", head[:12], got)
	}
}

func TestStaleCloneUnreadableIsNeverSilent(t *testing.T) {
	dir := cloneWith(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "rate limited", http.StatusForbidden)
	})
	got := runVerbs(t, "--match", "nothingmatches", dir)
	if !strings.Contains(got, "UNREAD") || !strings.Contains(got, "HTTP 403") || strings.Contains(got, "current:") {
		t.Fatalf("want UNREAD, never current:\n%s", got)
	}
	if !strings.Contains(got, "ALSO:") {
		t.Fatalf("the zero must carry the warning:\n%s", got)
	}
	// Not a clone at all: also UNREAD.
	if got := runVerbs(t, t.TempDir()); !strings.Contains(got, "UNREAD") {
		t.Fatalf("a non-clone must say UNREAD:\n%s", got)
	}
}

func TestStaleEveryUnreadReasonIsNamed(t *testing.T) {
	ok := func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"status":"identical"}`)) }
	git := func(dir string, args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	cases := []struct {
		name  string
		setup func(dir string)
		want  string
	}{
		{"not a clone", func(dir string) { os.RemoveAll(filepath.Join(dir, ".git")) }, "not a git clone"},
		{"no origin", func(dir string) { git(dir, "remote", "remove", "origin") }, "no origin remote"},
		{"not github", func(dir string) { git(dir, "remote", "set-url", "origin", "https://example.org/o/r") }, "not a GitHub repository"},
		{"no token", func(dir string) { tokenPath = filepath.Join(dir, "absent") }, "no usable token file"},
		{"bad base", func(dir string) { apiBase = "://bad" }, "missing protocol scheme"},
		{"no server", func(dir string) { apiBase = "http://127.0.0.1:1" }, "refused"},
		{"bad json", func(dir string) {}, "unreadable answer"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := http.HandlerFunc(ok)
			if c.name == "bad json" {
				h = func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("{")) }
			}
			dir := cloneWith(t, h)
			c.setup(dir)
			f := checkFreshness(dir)
			if !f.alert || !strings.Contains(f.line, "UNREAD") || !strings.Contains(f.line, c.want) {
				t.Fatalf("want UNREAD with %q, got alert=%v %q", c.want, f.alert, f.line)
			}
		})
	}
}

func TestStaleShortCutsAt12(t *testing.T) {
	if short("0123456789abc") != "0123456789ab" || short("0123456789ab") != "0123456789ab" || short("abc") != "abc" {
		t.Fatal("short")
	}
}
