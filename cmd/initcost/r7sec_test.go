//go:build !windows

package main

// Witnesses of the security review, round 7 of #564.

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A trace line glued behind an unterminated stderr write is read, not dropped.
func TestR7GluedTraceLineIsRead(t *testing.T) {
	for _, prefix := range []string{"warming up... ", "\r", "x", "\x1b[0m", " ", "  "} {
		in := prefix + "init foo @1 ms, 0.500 ms clock, 100 bytes, 9999 allocs\n" + barLine + "\n"
		got, err := parseStderr(strings.NewReader(in))
		if err != nil {
			t.Errorf("prefix %q: %v", prefix, err)
			continue
		}
		if len(got) == 0 || got[0].Pkg != "foo" || got[0].Allocs != 9999 {
			t.Errorf("prefix %q: rows %v, want foo with 9999 allocs", prefix, got)
		}
	}
}

// A line with the trace's marker and no readable record is refused, never dropped.
func TestR7TraceMarkerWithoutRecordIsRefused(t *testing.T) {
	for _, line := range []string{
		"junk init foo @1 ms, 0.500 ms clock, -1 bytes, 9 allocs",
		"junk init foo @1 ms, 0.500 ms clock, 100 bytes, 9 allocs extra allocs",
		"junk 0.500 ms clock, 100 bytes, 9 allocs",
	} {
		if _, ok, err := parseLine(line); err == nil || ok {
			t.Errorf("%q: ok=%v err=%v, want an error", line, ok, err)
		}
	}
	// Somebody else's output without the marker is still ignored.
	if _, ok, err := parseLine("re-init cache, 3 allocs"); ok || err != nil {
		t.Errorf("chatter: ok=%v err=%v", ok, err)
	}
}

func TestR7GluedTraceLineIsGatedByCheck(t *testing.T) {
	base := filepath.Join(t.TempDir(), "b.json")
	if err := writeBaseline(base, baseline{TotalAllocs: 13, Packages: map[string]uint64{"foo": 3, "bar": 10}}); err != nil {
		t.Fatal(err)
	}
	risen := "init foo @1 ms, 0.500 ms clock, 100 bytes, 9999 allocs"
	bin := script(t, "printf 'warming up... ' >&2\n"+lines(risen, barLine))
	if code, out, e := run(t, "check", "--baseline", base, bin); code != 1 {
		t.Errorf("exit %d, want 1\n%s%s", code, out, e)
	}
}

// An execute-only binary cannot be read: the "init main" refusal stays on.
func TestR7ExecuteOnlyBinaryIsRefused(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads any mode")
	}
	v := buildInitProg(t, filepath.Join(t.TempDir(), "v"), 10)
	base := filepath.Join(t.TempDir(), "b.json")
	if code, out, e := run(t, "check", "--baseline", base, "--write-baseline", v, "--", "--help"); code != 0 {
		t.Fatalf("write: exit %d\n%s%s", code, out, e)
	}
	if code, out, e := run(t, "check", "--baseline", base, v, "--", "--help"); code != 2 || !strings.Contains(out+e, "init main") {
		t.Fatalf("control: exit %d\n%s%s", code, out, e)
	}
	if err := os.Chmod(v, 0o111); err != nil {
		t.Fatal(err)
	}
	if _, err := os.ReadFile(v); err == nil {
		t.Skip("still readable")
	}
	code, out, e := run(t, "check", "--baseline", base, v, "--", "--help")
	if code != 2 || !strings.Contains(out+e, "cannot read") {
		t.Errorf("execute-only: exit %d\n%s%s", code, out, e)
	}
}

func TestR7IsGoBinary(t *testing.T) {
	if ok, err := isGoBinary(script(t, lines(fooLine))); ok || err != nil {
		t.Errorf("script: ok=%v err=%v", ok, err)
	}
	if ok, err := isGoBinary(buildInitProg(t, filepath.Join(t.TempDir(), "v"), 1)); !ok || err != nil {
		t.Errorf("go binary: ok=%v err=%v", ok, err)
	}
	if _, err := isGoBinary(filepath.Join(t.TempDir(), "absent")); err == nil {
		t.Errorf("absent: want an error")
	}
}

// No raw control byte of a baseline file reaches an error message.
func TestR7BaselineErrorsCarryNoControlByte(t *testing.T) {
	bin := script(t, lines(fooLine))
	for _, body := range []string{
		`{"total_allocs":1,"packages":{"a\u001b[2J":-1}}`,
		`{"total_allocs":1,"packages":{"a\u001b[2J":1.5}}`,
		`{"total_allocs":1,"packages":{"\u001b[31mX\u0007":"s"}}`,
		"{\"total_allocs\":1,\"packages\":{\"a\x1b[31m\":\"s\"}}",
	} {
		p := filepath.Join(t.TempDir(), "b.json")
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		code, out, e := run(t, "check", "--baseline", p, bin)
		if code != 2 {
			t.Errorf("%q: exit %d, want 2", body, code)
		}
		if strings.ContainsAny(out+e, "\x1b\x07") {
			t.Errorf("%q: a raw control byte reached the output: %q", body, out+e)
		}
	}
}

// Environment names are case-insensitive on Windows.
func TestR7GodebugNameFoldsWhereTheOSDoes(t *testing.T) {
	old := envFold
	defer func() { envFold = old }()
	in := []string{"godebug=gctrace=1,inittrace=0", "A=b"}
	envFold = true
	got := strings.Join(withInittrace(in), " ")
	if got != "A=b GODEBUG=gctrace=1,inittrace=1" {
		t.Errorf("folded: %q", got)
	}
	envFold = false
	got = strings.Join(withInittrace(in), " ")
	if got != "godebug=gctrace=1,inittrace=0 A=b GODEBUG=inittrace=1" {
		t.Errorf("unfolded: %q", got)
	}
}

// With every stop signal ignored at start, signalCtx subscribes to nothing, so
// the context is live at birth and only stop cancels it. (No signal is sent:
// a signal to a process that is not subscribed would kill the test binary.)
func TestR7SignalCtxAllIgnoredIsPlainCancel(t *testing.T) {
	old := sigIgnored
	defer func() { sigIgnored = old }()
	sigIgnored = func(os.Signal) bool { return true }
	ctx, stop := signalCtx(context.Background())
	if ctx.Err() != nil {
		t.Fatal("cancelled at birth")
	}
	stop()
	if ctx.Err() == nil {
		t.Errorf("stop did not cancel")
	}
}
