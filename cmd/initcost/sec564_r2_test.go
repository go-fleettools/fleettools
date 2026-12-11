package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A --deny pattern with an empty, "." or ".." element equals no import path.
func TestSec564DenyRefusesEmptyAndDotElements(t *testing.T) {
	for _, p := range []string{"regexp/", "/regexp", "a//b", "./x", "a/./b", "a/..", "../x", "regexp/.../", "a//..."} {
		if _, err := parseDeny(p); err == nil {
			t.Errorf("parseDeny(%q) accepted a pattern that matches nothing", p)
		}
	}
	for _, p := range []string{"regexp", "regexp/...", "a/b/c", "a.b/c,d/..."} {
		if _, err := parseDeny(p); err != nil {
			t.Errorf("parseDeny(%q) refused a good pattern: %v", p, err)
		}
	}
	_, err := parseDeny("a//b")
	if err == nil || !strings.Contains(err.Error(), "path element") {
		t.Errorf("the refusal must name the cause: %v", err)
	}
}

// FuzzReadBaseline drives the real readBaseline; what it accepts is one valid
// JSON value without duplicate keys and with a packages object.
func FuzzReadBaseline(f *testing.F) {
	dir := f.TempDir()
	path := filepath.Join(dir, "baseline.json")
	for _, s := range []string{
		`{"packages":{"a":1},"total_allocs":2}`,
		`{"packages":{"a":1,"A":2}}`,
		`{"packages":{"a":1}} {"x":1}`,
		`null`,
		strings.Repeat("[", 5000),
		`{"packages":{"K":1,"` + "K" + `":2}}`,
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		b, err := readBaseline(path)
		if err != nil {
			return
		}
		if !json.Valid(data) {
			t.Fatalf("accepted invalid JSON %q", data)
		}
		if err := noDuplicateKeys(data); err != nil {
			t.Fatalf("accepted a duplicate key: %v", err)
		}
		if b.Packages == nil {
			t.Fatalf("accepted a baseline without packages: %q", data)
		}
	})
}
