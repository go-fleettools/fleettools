package main

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// This file is named to sort first: go test runs files in name order, and a
// deleted error guard makes later tests (defect_test.go, main_test.go) crash
// on a nil result. These assertions must print their failure before any such
// crash ends the test binary, or the guard reads as held by a panic alone.

// noPanic runs f and turns a panic into a short test failure: a deleted error
// guard dereferences a nil result, and a crash is not an assertion.
func noPanic(t *testing.T, what string, f func()) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("%s panics instead of returning its error: %v", what, r)
		}
	}()
	f()
}

func TestUnparsableURLIsAnError(t *testing.T) {
	noPanic(t, "an unparsable url", func() {
		if s, ok, err := repoOf("https://github.com/%zz/r", ""); err == nil || ok || !strings.Contains(err.Error(), "invalid URL escape") {
			t.Errorf("repoOf(unparsable) = %q %v %v, want the parse error", s, ok, err)
		}
	})
}

func TestURLWithoutAColonIsNotGitHub(t *testing.T) {
	noPanic(t, "a url with no colon", func() {
		if s, ok, err := repoOf("o/r", ""); s != "" || ok || err != nil {
			t.Errorf("repoOf(o/r) = %q %v %v, want \"\" false nil", s, ok, err)
		}
	})
}

func TestConfigDirWithoutGit(t *testing.T) {
	noPanic(t, "configDir of a directory with no .git", func() {
		if d, err := configDir(t.TempDir()); !os.IsNotExist(err) {
			t.Errorf("configDir(no .git) = %q %v, want a not-exist error", d, err)
		}
	})
}

func TestOriginSlugWithoutOrigin(t *testing.T) {
	d := t.TempDir()
	os.MkdirAll(filepath.Join(d, ".git"), 0o755)
	os.WriteFile(filepath.Join(d, ".git", "config"), []byte("[core]\n\tbare = false\n"), 0o644)
	noPanic(t, "originSlug of a config with no origin", func() {
		if s, err := originSlug(d); err == nil || err.Error() != "no origin remote" {
			t.Errorf("originSlug(no origin) = %q %v, want \"no origin remote\"", s, err)
		}
	})
}

func TestParseGoModError(t *testing.T) {
	noPanic(t, "parseGoMod of a broken go.mod", func() {
		if ps, err := parseGoMod("module\nrequire (\n", "tannevaled/hextra"); err == nil || ps != nil {
			t.Errorf("parseGoMod(broken) = %+v %v, want nil and an error", ps, err)
		}
	})
}

// failingTransport fails every request, as a dropped connection does.
type failingTransport struct{}

func (failingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, fmt.Errorf("connection dropped")
}

func TestTransportErrorsAreReturned(t *testing.T) {
	rd := readerFor(t, nil)
	rd.c.HTTP = &http.Client{Transport: failingTransport{}}
	noPanic(t, "file", func() {
		if _, st, err := rd.file("o/r", ".gitmodules", "main"); err == nil || st != 0 || !strings.Contains(err.Error(), "connection dropped") {
			t.Errorf("file over a failing transport: status %d err %v, want the transport error", st, err)
		}
	})
	noPanic(t, "inspect", func() {
		if ps, why, err := rd.inspect("o/r", "tannevaled/hextra"); err == nil || why != "" || ps != nil || !strings.Contains(err.Error(), "connection dropped") {
			t.Errorf("inspect over a failing transport: %+v %q %v, want the transport error", ps, why, err)
		}
	})
	noPanic(t, "tagMap", func() {
		if err := rd.tagMap("u/s"); err == nil || !strings.Contains(err.Error(), "connection dropped") {
			t.Errorf("tagMap over a failing transport: %v, want the transport error", err)
		}
	})
}
