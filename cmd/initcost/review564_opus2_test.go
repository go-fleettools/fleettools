package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The documented CI step of longHelp, run as documented: every `initcost check`
// line of its example, from the repository root, with only the binary and the
// baseline path replaced by files in a temporary directory. (An earlier
// version of this test passed `-- --help` itself and ran one line; the
// documentation now carries the arguments, and the test reads it.)
func TestR564Opus2DocumentedExampleExitsZero(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "replystamp")
	t.Chdir("../..")
	b := exec.Command("go", "build", "-o", bin, "./cmd/replystamp")
	if out, err := b.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	base := filepath.Join(dir, "initcost.json")
	_, ex, ok := strings.Cut(longHelp, "Example")
	if !ok {
		t.Fatal("no example in longHelp")
	}
	ex, _, _ = strings.Cut(ex, "The measured binary")
	ex = strings.ReplaceAll(ex, "\\\n", " ")
	ran := 0
	for _, line := range strings.Split(ex, "\n") {
		f := strings.Fields(line)
		if len(f) == 0 || f[0] != "initcost" {
			continue
		}
		for i := range f {
			switch f[i] {
			case "./replystamp":
				f[i] = bin
			case "cmd/replystamp/initcost.json":
				f[i] = base
			}
		}
		var out bytes.Buffer
		c := RootCmd()
		c.SetArgs(f[1:])
		c.SetOut(&out)
		c.SetErr(&out)
		if err := c.Execute(); err != nil {
			t.Fatalf("documented line %q refused: %v\n%s", line, err, out.String())
		}
		ran++
	}
	if ran != 2 {
		t.Fatalf("ran %d documented initcost lines, want 2", ran)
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
