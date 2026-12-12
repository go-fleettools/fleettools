//go:build linux

package main

// Local reviewer tests (security round 5 of #564). Not pushed.
// A test that FAILS reproduces a finding; a test that passes is a witness that
// a fix holds.

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// r5tool starts `once` in a helper process (the tool), in a group of its own,
// on a binary that records its pid and the pid of a background child.
func r5tool(t *testing.T) (tool *exec.Cmd, binPid, childPid int) {
	t.Helper()
	dir := t.TempDir()
	pidfile, childfile := filepath.Join(dir, "pid"), filepath.Join(dir, "child")
	bin := script(t, `sleep 120 >/dev/null 2>&1 &
echo $! > "`+childfile+`"
echo $$ > "$PIDFILE"
wait`)
	tool = exec.Command(os.Args[0], "-test.run=^TestR3HelperOnce$")
	tool.Env = append(os.Environ(), "R3_HELPER=once", "R3_BIN="+bin, "PIDFILE="+pidfile)
	tool.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := tool.Start(); err != nil {
		t.Fatal(err)
	}
	binPid = r3pid(t, pidfile)
	childPid = r3pid(t, childfile)
	t.Cleanup(func() {
		_ = syscall.Kill(-binPid, syscall.SIGKILL)
		_ = syscall.Kill(childPid, syscall.SIGKILL)
		_ = syscall.Kill(tool.Process.Pid, syscall.SIGKILL)
	})
	return tool, binPid, childPid
}

// Every catchable signal that ends the tool must stop the measured binary and
// its children: they sit in a group of their own, so nothing else will.
func TestR5SignalThatEndsTheToolStopsTheBinary(t *testing.T) {
	for _, c := range []struct {
		name string
		sig  syscall.Signal
	}{
		{"SIGINT", syscall.SIGINT},
		{"SIGTERM", syscall.SIGTERM},
		{"SIGHUP", syscall.SIGHUP},
		{"SIGQUIT", syscall.SIGQUIT},
	} {
		t.Run(c.name, func(t *testing.T) {
			tool, binPid, childPid := r5tool(t)
			// The signal goes to the tool's group only, as a terminal or a
			// supervisor sends it; the binary is in another group.
			if err := syscall.Kill(-tool.Process.Pid, c.sig); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- tool.Wait() }()
			select {
			case err := <-done:
				t.Logf("tool ended: %v", err)
			case <-time.After(20 * time.Second):
				t.Fatalf("the tool did not end on %s", c.name)
			}
			if !r3gone(binPid) {
				t.Errorf("%s ended the tool; the measured binary %d still runs", c.name, binPid)
			}
			if !r3gone(childPid) {
				t.Errorf("%s ended the tool; the binary's child %d still runs", c.name, childPid)
			}
		})
	}
}

// Information only: SIGKILL of the tool cannot be caught.
func TestR5InfoHardKillOfTheTool(t *testing.T) {
	tool, binPid, _ := r5tool(t)
	_ = syscall.Kill(tool.Process.Pid, syscall.SIGKILL)
	_ = tool.Wait()
	t.Logf("info: after SIGKILL of the tool, measured binary gone=%v", r3gone(binPid))
}

// Witness of round 3 finding 2: a round that returns normally kills the
// background child, including one that detached its stdio.
func TestR5WitnessNormalRoundKillsBackgroundChildren(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	bin := script(t, `sleep 60 >/dev/null 2>&1 &
echo $! > "`+a+`"
( ( sleep 60 >/dev/null 2>&1 & echo $! > "`+b+`" ) & )
while [ ! -s "`+b+`" ]; do sleep 0.05; done
echo '`+fooLine+`' >&2
exit 0`)
	in, err := once(context.Background(), bin, nil, 10*time.Second)
	if err != nil || len(in) != 1 {
		t.Fatalf("once: %v %v", in, err)
	}
	for _, f := range []string{a, b} {
		pid := r3pid(t, f)
		t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
		if !r3gone(pid) {
			t.Errorf("background process %d outlived a normal round", pid)
		}
	}
}

// Hunt: baseline values that are not counts.
func TestR5BaselineOddValues(t *testing.T) {
	for _, body := range []string{
		`{"total_allocs":5,"packages":{"foo":-1}}`,
		`{"total_allocs":5,"packages":{"foo":1.5}}`,
		`{"total_allocs":5,"packages":{"foo":"3"}}`,
		`{"total_allocs":5,"packages":{"foo":18446744073709551616}}`,
		`{"total_allocs":5,"packages":[]}`,
		`{"total_allocs":5,"packages":null}`,
		`{"total_allocs":5}`,
		`[]`,
		`null`,
		`{"total_allocs":5,"packages":{"foo":3}} {}`,
		`{"total_allocs":5,"packages":{"foo":3},"x":1}`,
	} {
		if b, err := readBaseline(r2write(t, body)); err == nil {
			t.Errorf("accepted %q as %+v", body, b)
		} else if strings.ContainsAny(err.Error(), "\x1b\x07\r") {
			t.Errorf("control bytes in %q", err)
		}
	}
	// A null count decodes as 0: fails closed (any alloc exceeds it).
	b, err := readBaseline(r2write(t, `{"total_allocs":null,"packages":{"foo":null}}`))
	t.Logf("info: null counts -> %+v err=%v", b, err)
	if err == nil && (b.TotalAllocs != 0 || b.Packages["foo"] != 0) {
		t.Errorf("a null count became non-zero: %+v", b)
	}
}

// Hunt: stderr shapes around the parser's bounds and separators.
func TestR5StderrShapes(t *testing.T) {
	good := fooLine + "\n"
	for name, in := range map[string]string{
		"cr-only separators": fooLine + "\r" + barLine + "\n",
		"nul in name":        "init fo\x00o @1 ms, 0.5 ms clock, 1 bytes, 1 allocs\n",
		"esc in name":        "init fo\x1b[2Jo @1 ms, 0.5 ms clock, 1 bytes, 1 allocs\n",
		"rtl override":       "init fo" + string(rune(0x202E)) + "o @1 ms, 0.5 ms clock, 1 bytes, 1 allocs\n",
		"bom in name":        "init " + string(rune(0xFEFF)) + "foo @1 ms, 0.5 ms clock, 1 bytes, 1 allocs\n",
		"hex count":          "init foo @1 ms, 0.5 ms clock, 0x10 bytes, 1 allocs\n",
		"plus count":         "init foo @1 ms, 0.5 ms clock, +1 bytes, 1 allocs\n",
		"underscore count":   "init foo @1 ms, 0.5 ms clock, 1_0 bytes, 1 allocs\n",
		"inf clock":          "init foo @1 ms, Inf ms clock, 1 bytes, 1 allocs\n",
		"hex float clock":    "init foo @1 ms, 0x1p-2 ms clock, 1 bytes, 1 allocs\n",
		"line too long":      strings.Repeat("x", maxLine+1) + "\n" + good,
		"too many bytes":     strings.Repeat(strings.Repeat("y", 1000)+"\n", maxStderr/1001+2),
	} {
		out, err := parseStderr(strings.NewReader(in))
		if name == "hex float clock" {
			t.Logf("info: %s -> %v err=%v", name, out, err)
			continue
		}
		if err == nil {
			t.Errorf("%s: accepted as %+v", name, out)
		} else if strings.ContainsAny(err.Error(), "\x00\x1b\r"+string(rune(0x202E))+string(rune(0xFEFF))) {
			t.Errorf("%s: raw control bytes in the error %q", name, err)
		}
	}
}
