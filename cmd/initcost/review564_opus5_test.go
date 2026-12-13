//go:build !windows

package main

// Local reviewer witnesses, opus round 5 of #564. Not pushed.

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func r5run(args ...string) (string, error) {
	var out bytes.Buffer
	c := RootCmd()
	c.SetArgs(args)
	c.SetOut(&out)
	c.SetErr(&out)
	err := c.Execute()
	return out.String(), err
}

// Round 3 finding 1: the documented step on an unchanged binary must pass
// every time, not half the time.
func TestR5StableOverRepeats(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "replystamp")
	if out, err := exec.Command("go", "build", "-o", bin, "../replystamp").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	base := filepath.Join(dir, "initcost.json")
	if out, err := r5run("check", "--baseline", base, "--write-baseline", bin, "--", "--help"); err != nil {
		t.Fatalf("write: %v\n%s", err, out)
	}
	refused := 0
	for i := 0; i < 20; i++ {
		out, err := r5run("check", "--baseline", base, bin, "--", "--help")
		if err != nil {
			refused++
			t.Logf("run %d refused: %v\n%s", i, err, out)
		}
	}
	if refused != 0 {
		t.Errorf("%d of 20 checks of an unchanged binary refused", refused)
	}
}

// buildInitProg builds a binary whose main package allocates n times in an
// init and then calls flag.Parse in that same init (a common pattern).
func buildInitProg(t *testing.T, dir string, n int) string {
	t.Helper()
	src := filepath.Join(dir, "src")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	prog := `package main

import "flag"

var sink [][]byte

func init() {
	for i := 0; i < ` + strings.Repeat("1", 1) + `N; i++ {
		sink = append(sink, make([]byte, 64))
	}
	flag.Parse()
}

func main() {}
`
	prog = strings.Replace(prog, "1N", itoa(n), 1)
	if err := os.WriteFile(filepath.Join(src, "main.go"), []byte(prog), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "go.mod"), []byte("module r5prog\n\ngo 1.22\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "prog")
	c := exec.Command("go", "build", "-o", bin, ".")
	c.Dir = src
	c.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=")
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	return bin
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

// The documented recipe passes "-- --help" so the binary exits 0. A binary
// that parses flags in an init exits 0 INSIDE init on --help (flag's
// ExitOnError exits 0 for ErrHelp), so "init main" is never printed and a
// 100x rise of main's init allocations passes the gate.
func TestR5HelpExitsInsideInitHidesMainRise(t *testing.T) {
	v1 := buildInitProg(t, filepath.Join(t.TempDir(), "v1"), 10)
	v2 := buildInitProg(t, filepath.Join(t.TempDir(), "v2"), 1000)
	base := filepath.Join(t.TempDir(), "b.json")

	// Control: without --help, the rise is refused.
	if out, err := r5run("check", "--baseline", base, "--write-baseline", v1); err != nil {
		t.Fatalf("write: %v\n%s", err, out)
	}
	if out, err := r5run("check", "--baseline", base, v2); err == nil {
		t.Fatalf("control: a 100x rise passed without --help\n%s", out)
	}

	// The documented recipe: -- --help.
	if out, err := r5run("check", "--baseline", base, "--write-baseline", v1, "--", "--help"); err != nil {
		t.Fatalf("write: %v\n%s", err, out)
	}
	out, err := r5run("check", "--baseline", base, v2, "--", "--help")
	if err == nil {
		t.Errorf("a 100x rise of init main's allocs passed the documented -- --help recipe:\n%s", out)
	}
}
