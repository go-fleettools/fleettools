//go:build !windows

package main

// Security review of go-fleettools/fleettools#564. Each TestR564Sec* test that
// FAILS is a finding; TestR564SecBomb* is the bound the PR claims, verified.

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"syscall"
	"testing"
	"time"
)

// F1. parseLine (parse.go:73) keeps f[1] verbatim and printTable (main.go:255)
// and the REFUSED lines (main.go:361,363,382) print it with %s. The child's
// stderr is the ONLY channel it has to the caller's log (stdout is discarded),
// and a package field may carry ESC and other control bytes: the binary under
// test can erase or repaint initcost's own "REFUSED" line in a terminal or a
// CI log.
func TestR564SecControlBytesInAPackageNameReachTheOutput(t *testing.T) {
	evil := "init \x1b[2K\x1b[1Ginitcost:\x1b[1Cok\x07 @1 ms, 1 ms clock, 1 bytes, 1 allocs"
	in, ok, err := parseLine(evil)
	if err != nil {
		return // refused: fixed
	}
	if !ok {
		t.Fatal("the line was ignored, neither refused nor read")
	}
	var b bytes.Buffer
	printTable(&b, []Row{{Pkg: in.Pkg, Allocs: in.Allocs}}, Row{Pkg: "total"}, nil)
	if strings.ContainsAny(b.String(), "\x1b\x07") {
		t.Errorf("control bytes from the child's stderr are printed raw: %q", b.String())
	}
}

// F2. writeBaseline (main.go:291) is os.WriteFile: it follows a symlink and
// truncates in place. A checkout whose baseline path is a symlink makes
// --write-baseline overwrite the link's target, and an interrupted write
// leaves a truncated baseline.
func TestR564SecWriteBaselineFollowsASymlink(t *testing.T) {
	skipWindows(t)
	d := t.TempDir()
	victim := filepath.Join(d, "victim")
	if err := os.WriteFile(victim, []byte("precious\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(d, "initcost.json")
	if err := os.Symlink(victim, link); err != nil {
		t.Fatal(err)
	}
	bin := script(t, lines(fooLine))
	code, _, _ := run(t, "check", "--baseline", link, "--write-baseline", "--rounds", "1", bin)
	got, err := os.ReadFile(victim)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "precious\n" {
		t.Errorf("exit %d: the symlink's target was overwritten with %q", code, got)
	}
}

// F3. parse.go:17 says "more is refused, not truncated", but once() never
// reads capped.over (main.go:216-228) and parseStderr counts len(line)+1 per
// line (parse.go:119) while a CRLF line is len+2 bytes: a stream over
// maxStderr made of CRLF lines is cut at the cap and accepted, and whatever
// followed the cut is silently dropped.
func TestR564SecOversizedCRLFStderrIsTruncatedNotRefused(t *testing.T) {
	body := "echo '" + fooLine + "' >&2\n" +
		"awk 'BEGIN{for(i=0;i<60000;i++) printf \"%0100d\\r\\n\", 0}' >&2\n" + // ~6.1 MiB
		"echo '" + barLine + "' >&2\n"
	bin := script(t, body)
	code, out, errOut := run(t, "run", "--rounds", "1", "--timeout", "2m", bin)
	if code == 0 {
		t.Errorf("more than %d bytes of stderr accepted (bar seen: %v): %q", maxStderr, strings.Contains(out, "bar"), out)
	} else if !strings.Contains(errOut, "bytes of stderr") {
		t.Errorf("exit %d for another reason: %q", code, errOut)
	}
}

// F4. readBaseline (main.go:308-310) decodes ONE value: bytes after it are
// never read, and a duplicated key silently takes the last value. A baseline
// that shows one number to a reader and gates on another is accepted.
func TestR564SecBaselineTrailingDataAndDuplicateKeys(t *testing.T) {
	d := t.TempDir()
	for name, body := range map[string]string{
		"trailing value":   `{"total_allocs":1,"packages":{}}` + "\n" + `{"total_allocs":999999,"packages":{}}`,
		"trailing garbage": `{"total_allocs":1,"packages":{}} garbage`,
		"duplicate key":    `{"total_allocs":1,"total_allocs":999999,"packages":{}}`,
	} {
		p := filepath.Join(d, strings.ReplaceAll(name, " ", "-"))
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if b, err := readBaseline(p); err == nil {
			t.Errorf("%s: accepted, total_allocs=%d", name, b.TotalAllocs)
		}
	}
}

// F5. readBaseline (main.go:295) opens the path before anything bounds it: a
// FIFO blocks in open(2) forever, with no timeout and no regular-file check.
func TestR564SecBaselineFIFOBlocksForever(t *testing.T) {
	skipWindows(t)
	p := filepath.Join(t.TempDir(), "fifo.json")
	if err := syscall.Mkfifo(p, 0o600); err != nil {
		t.Skip(err)
	}
	done := make(chan error, 1)
	go func() { _, err := readBaseline(p); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Error("a FIFO was read as a baseline")
		}
	case <-time.After(3 * time.Second):
		t.Error("readBaseline is still blocked on a FIFO after 3s")
		// unblock the goroutine so the test binary can end
		if w, err := os.OpenFile(p, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			w.Close()
		}
		<-done
	}
}

// F6. goList (main.go:432-439) sets a context deadline but no WaitDelay (once
// does, main.go:214): when `go` exits or is killed while a process it started
// still holds the stdout pipe, Run waits for that process, past the deadline.
func TestR564SecGoListOutlivesItsDeadline(t *testing.T) {
	skipWindows(t)
	d := t.TempDir()
	fake := "#!/bin/sh\nsleep 20 &\necho example.com/x\n"
	if err := os.WriteFile(filepath.Join(d, "go"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", d+string(os.PathListSeparator)+os.Getenv("PATH"))
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	start := time.Now()
	_, err := goList(ctx, d, "example.com/x")
	if el := time.Since(start); el > 8*time.Second {
		t.Errorf("goList returned after %v with a 2s deadline (err %v)", el.Round(time.Second), err)
	}
}

// The claimed bound, verified: 64 MiB on stderr and on stdout is a REFUSAL,
// and the heap stays near the 4 MiB cap. Runs under a memory limit.
func TestR564SecBombStderrAndStdoutAreRefused(t *testing.T) {
	old := debug.SetMemoryLimit(96 << 20)
	defer debug.SetMemoryLimit(old)
	body := "echo '" + fooLine + "' >&2\n" +
		"yes | head -c 67108864\n" +
		"yes | head -c 67108864 >&2\n"
	bin := script(t, body)
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	code, out, errOut := run(t, "run", "--rounds", "1", "--timeout", "3m", bin)
	runtime.ReadMemStats(&after)
	if code != 2 || !strings.Contains(errOut, "unreadable stderr") {
		t.Errorf("exit %d out %q err %q", code, out, errOut)
	}
	if grew := after.TotalAlloc - before.TotalAlloc; grew > 48<<20 {
		t.Errorf("allocated %d MiB reading a 64 MiB stderr", grew>>20)
	}
}
