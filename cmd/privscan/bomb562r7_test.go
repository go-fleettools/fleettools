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
	"time"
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
	// The child's own bound, for platforms whose `ulimit -v` is refused (darwin):
	// a regression that reads the file is killed when the heap passes 256 MiB,
	// instead of taking the host's memory.
	done := make(chan struct{})
	defer close(done)
	go func() {
		var m runtime.MemStats
		for {
			select {
			case <-done:
				return
			case <-time.After(time.Millisecond):
			}
			runtime.ReadMemStats(&m)
			if m.HeapAlloc > 256<<20 {
				fmt.Println("BOMB killed: heap over its own bound")
				os.Exit(3)
			}
		}
	}()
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

	// `ulimit -v` is refused on darwin ("Invalid argument"): there the bound is
	// the child's own heap watchdog (TestBombChild) plus GOMEMLIMIT.
	script := `ulimit -v 3145728 && exec "$0" -test.run '^TestBombChild$' -test.v`
	if runtime.GOOS == "darwin" {
		script = `exec "$0" -test.run '^TestBombChild$' -test.v`
	}
	cmd := exec.Command("sh", "-c", script, os.Args[0])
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
