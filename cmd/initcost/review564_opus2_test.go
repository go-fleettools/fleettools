package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The documented CI step runs `initcost check ... ./replystamp` with no
// arguments; replystamp with no arguments exits 2, which initcost now refuses.
func TestR564Opus2DocumentedExampleExitsZero(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "replystamp")
	b := exec.Command("go", "build", "-o", bin, "../replystamp")
	if out, err := b.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	base := filepath.Join(dir, "initcost.json")
	var out bytes.Buffer
	c := RootCmd()
	c.SetArgs([]string{"check", "--baseline", base, "--write-baseline", "--rounds", "1", bin, "--", "--help"})
	c.SetOut(&out)
	c.SetErr(&out)
	err := c.Execute()
	if err != nil {
		t.Fatalf("documented example refused: %v\n%s", err, out.String())
	}
}

// encoding/json matches struct fields case-insensitively; the duplicate-key
// check compares keys exactly.
func TestR564Opus2CaseFoldedDuplicateKey(t *testing.T) {
	p := filepath.Join(t.TempDir(), "b.json")
	if err := os.WriteFile(p, []byte(`{"total_allocs":100,"TOTAL_ALLOCS":1,"packages":{}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	b, err := readBaseline(p)
	if err == nil {
		t.Fatalf("case-folded duplicate accepted, total_allocs=%d", b.TotalAllocs)
	}
	if !strings.Contains(err.Error(), "duplicate") {
		t.Logf("refused for another reason: %v", err)
	}
}

// json.Valid refuses data after the first value, so the removed io.EOF
// check is unreachable.
func TestR564Opus2TrailingRefusedByValid(t *testing.T) {
	for _, s := range []string{`{"total_allocs":1,"packages":{}} {}`, `{"total_allocs":1,"packages":{}}x`, `{"total_allocs":1,"packages":{}}}`} {
		if noDuplicateKeys([]byte(s)) == nil {
			t.Errorf("accepted %q", s)
		}
	}
	if err := noDuplicateKeys([]byte("{\"total_allocs\":1,\"packages\":{}}\n \t")); err != nil {
		t.Errorf("trailing whitespace refused: %v", err)
	}
}
