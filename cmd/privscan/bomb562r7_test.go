//go:build unix

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// bombChildEnv names the file the child process reads; its presence makes
// TestBombChild act.
const bombChildEnv = "PRIVSCAN_BOMB_FILE"

// TestBombChild is the child of TestOverBoundInputIsRefusedBeforeItIsRead: it
// reads a file far over the bound and reports what the refusal cost.
func TestBombChild(t *testing.T) {
	p := os.Getenv(bombChildEnv)
	if p == "" {
		t.Skip("child of the bomb test")
	}
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	_, err := readBounded(p)
	runtime.ReadMemStats(&after)
	fmt.Printf("BOMB refused=%v alloc=%d\n", err != nil, after.TotalAlloc-before.TotalAlloc)
}

// The bound is on what the process HOLDS: a sparse file of 1 GiB is refused from
// its size, and the effect (bytes allocated in the process, not the error
// returned) stays far under the bound. The child runs under `ulimit -v` and
// GOMEMLIMIT, so a regression that reads the file dies there instead of taking
// the host's memory.
func TestOverBoundInputIsRefusedBeforeItIsRead(t *testing.T) {
	p := filepath.Join(t.TempDir(), "bomb")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(1 << 30); err != nil {
		f.Close()
		t.Skip("sparse files unsupported")
	}
	f.Close()

	cmd := exec.Command("sh", "-c", `ulimit -v 3145728 && exec "$0" -test.run '^TestBombChild$' -test.v`, os.Args[0])
	cmd.Env = append(os.Environ(), bombChildEnv+"="+p, "GOMEMLIMIT=64MiB")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("the child died (a refusal must not cost memory): %v\n%s", err, out)
	}
	line := ""
	for _, l := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(l, "BOMB ") {
			line = l
		}
	}
	if line == "" {
		t.Fatalf("the child did not report:\n%s", out)
	}
	var refused string
	var alloc uint64
	for _, f := range strings.Fields(line)[1:] {
		k, v, _ := strings.Cut(f, "=")
		switch k {
		case "refused":
			refused = v
		case "alloc":
			alloc, _ = strconv.ParseUint(v, 10, 64)
		}
	}
	if refused != "true" {
		t.Errorf("the over-bound input was not refused: %s", line)
	}
	if alloc > 1<<20 {
		t.Errorf("the refusal allocated %d bytes: the file was read before it was refused", alloc)
	}
}
