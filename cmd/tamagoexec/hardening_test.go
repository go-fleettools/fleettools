package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"runtime"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

func noBreak() error { return nil }

// bg is a context that ends: a pump that fails to stop turns into a failed
// assertion, not a hung suite.
func bg(t *testing.T) context.Context {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)

	return ctx
}

// A failing Example prints its got/want unindented: a "PASS" there is a false green.
func TestExampleFailIsNotAFalseGreen(t *testing.T) {
	code, out, _ := runFake(t, `--- FAIL: ExampleX (0.00s)\ngot:\nPASS\nwant:\nfoo\nFAIL\n`, nil, nil, 3*time.Second)
	if code != ExitFail {
		t.Fatalf("failing example reported exit %d, want %d; output %q", code, ExitFail, out)
	}
}

func TestLastVerdictWins(t *testing.T) {
	for _, tc := range []struct {
		name, script string
		code         int
	}{
		{"pass then fail", `PASS\nmore\nFAIL\n`, ExitFail},
		{"fail line then pass", `--- FAIL: T\nPASS\n`, ExitFail},
		{"indented fail then pass", `    --- FAIL: T/sub\nPASS\n`, ExitFail},
		{"pass then fail line", `PASS\n--- FAIL: T\n`, ExitFail},
		{"pass then panic", `PASS\npanic: boom\n`, ExitPanic},
		{"panic then pass", `panic: boom\nPASS\n`, ExitPanic},
		{"panic then fail", `panic: boom\nFAIL\n`, ExitPanic},
		{"pass twice", `PASS\nPASS\n`, ExitPass},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, out, _ := runFake(t, tc.script, nil, nil, 3*time.Second)
			if code != tc.code {
				t.Fatalf("exit %d, want %d, output %q", code, tc.code, out)
			}
		})
	}
}

func TestRequireLineAfterLastVerdictRule(t *testing.T) {
	t.Setenv("FAKE_QEMU_SCRIPT", `PASS\nSENTINEL\nPASS\n`)

	exe, _ := os.Executable()
	o := opts(exe)
	o.Require = []string{"SENTINEL"}

	if code, err := Run(context.Background(), o, "kernel", io.Discard); code != ExitPass || err != nil {
		t.Fatalf("sentinel printed inside the quiet period: exit %d, err %v", code, err)
	}

	t.Setenv("FAKE_QEMU_SCRIPT", `PASS\nFAIL\nSENTINEL\n`)

	if code, _ := Run(context.Background(), o, "kernel", io.Discard); code != ExitFail {
		t.Fatalf("failure with the sentinel: exit %d", code)
	}
}

// pipePump runs pump over a reader the test feeds and never closes.
func pipePump(t *testing.T, settle time.Duration, feed func(w io.Writer)) (int, time.Duration) {
	t.Helper()

	old := passSettle
	passSettle = settle

	t.Cleanup(func() { passSettle = old })

	pr, pw := io.Pipe()

	t.Cleanup(func() { pw.Close() })

	go feed(pw)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	start := time.Now()
	code, _ := pump(ctx, pr, io.Discard, nil, io.Discard, noBreak)

	return code, time.Since(start)
}

func TestPassNeedsQuiet(t *testing.T) {
	// the guest hangs after PASS, as a bare-metal guest does
	code, took := pipePump(t, 100*time.Millisecond, func(w io.Writer) {
		io.WriteString(w, "PASS\n")
	})
	if code != ExitPass || took < 100*time.Millisecond {
		t.Fatalf("exit %d after %v, want a pass after the quiet period", code, took)
	}

	// more output restarts the quiet period, and a failure in it wins
	code, _ = pipePump(t, 400*time.Millisecond, func(w io.Writer) {
		io.WriteString(w, "PASS\n")
		time.Sleep(200 * time.Millisecond)
		io.WriteString(w, "noise\n")
		time.Sleep(300 * time.Millisecond)
		io.WriteString(w, "FAIL\n")
	})
	if code != ExitFail {
		t.Fatalf("exit %d, want %d", code, ExitFail)
	}

	// a failure announced after the PASS cancels it even with no final FAIL line
	code, _ = pump(bg(t), strings.NewReader("PASS\n--- FAIL: T\n"), io.Discard, nil, io.Discard, noBreak)
	if code != ExitFail {
		t.Fatalf("exit %d, want %d (the PASS was cancelled)", code, ExitFail)
	}

	// and the quiet period of the cancelled PASS does not end the run
	code, took = pipePump(t, 100*time.Millisecond, func(w io.Writer) {
		io.WriteString(w, "PASS\n--- FAIL: T\n")
		time.Sleep(400 * time.Millisecond)
		io.WriteString(w, "FAIL\n")
	})
	if code != ExitFail || took < 400*time.Millisecond {
		t.Fatalf("exit %d after %v, want %d once the guest says so", code, took, ExitFail)
	}
}

func TestFailureWithoutVerdictIsAFailure(t *testing.T) {
	code, err := pump(bg(t), strings.NewReader("--- FAIL: T\n"), io.Discard, nil, io.Discard, noBreak)
	if code != ExitFail || err == nil {
		t.Fatalf("exit %d, err %v", code, err)
	}
}

// memReader serves total bytes of chunk and records the peak heap.
type memReader struct {
	left, peak uint64
	chunk      []byte
}

func (m *memReader) Read(b []byte) (int, error) {
	if m.left == 0 {
		return 0, io.EOF
	}

	if m.left%(1<<22) == 0 {
		var ms runtime.MemStats

		runtime.ReadMemStats(&ms)

		m.peak = max(m.peak, ms.HeapAlloc)
	}

	n := copy(b, m.chunk)
	m.left -= uint64(n)

	return n, nil
}

func heapNow() uint64 {
	runtime.GC()

	var ms runtime.MemStats

	runtime.ReadMemStats(&ms)

	return ms.HeapAlloc
}

// The memory the runner holds does not grow with the guest output, whether it
// is short lines, one endless line, or output that never matches a marker.
func TestGuestOutputIsBounded(t *testing.T) {
	short := bytes.Repeat([]byte("0123456789abcde\n"), 256)
	endless := bytes.Repeat([]byte("x"), 4096)

	for _, tc := range []struct {
		name    string
		chunk   []byte
		actions []Action
	}{
		{"short lines", short, nil},
		{"short lines, marker never printed", short, []Action{{Marker: "NEVER-PRINTED", Send: "x"}}},
		{"one endless line", endless, nil},
		{"one endless line, marker never printed", endless, []Action{{Marker: "NEVER-PRINTED", Send: "x"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := heapNow()
			r := &memReader{left: 128 << 20, chunk: tc.chunk}

			code, _ := pump(bg(t), r, io.Discard, tc.actions, io.Discard, noBreak)
			if code != ExitStopped {
				t.Fatalf("exit %d", code)
			}

			if r.peak > base && r.peak-base > 32<<20 {
				t.Fatalf("heap grew by %d MiB while pumping 128 MiB of guest output", (r.peak-base)>>20)
			}
		})
	}
}

func TestMarkerSplitAcrossReads(t *testing.T) {
	var sent bytes.Buffer

	r := iotest.OneByteReader(strings.NewReader("xxgo-now yy\nPASS\n"))
	code, _ := pump(bg(t), r, io.Discard, []Action{{Marker: "go-now", Send: "A"}, {Marker: "yy", Send: "B"}}, &sent, noBreak)

	if code != ExitPass || sent.String() != "AB" {
		t.Fatalf("exit %d, sent %q", code, sent.String())
	}
}

func TestLongLineNotJudged(t *testing.T) {
	const notice = "were passed through without being judged"

	for _, tc := range []struct {
		name   string
		length int
		cut    bool
	}{
		{"at the limit", maxLine, false},
		{"over the limit", maxLine + 1, true},
		{"far over", 3 * maxLine, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer

			in := strings.Repeat("x", tc.length) + "\nPASS\n"
			code, _ := pump(bg(t), strings.NewReader(in), &out, nil, io.Discard, noBreak)

			if code != ExitPass {
				t.Fatalf("exit %d: the line after a long one is judged", code)
			}

			if got := strings.Contains(out.String(), notice); got != tc.cut {
				t.Fatalf("notice printed: %v, want %v", got, tc.cut)
			}

			if !strings.HasPrefix(out.String(), strings.Repeat("x", tc.length)) {
				t.Fatal("the long line was not passed through whole")
			}
		})
	}
}

func TestLongLineIsNotAVerdict(t *testing.T) {
	// a line over the limit that starts like a verdict stays no verdict
	in := "FAIL" + strings.Repeat(" ", maxLine) + "\n"
	if code, _ := pump(bg(t), strings.NewReader(in), io.Discard, nil, io.Discard, noBreak); code != ExitStopped {
		t.Fatalf("exit %d, want %d", code, ExitStopped)
	}
}

func TestKeepTail(t *testing.T) {
	acts := []Action{{Marker: "ab"}, {Marker: "wxyz"}}

	if got := string(keepTail([]byte("12"), acts)); got != "12" {
		t.Fatalf("shorter than the longest marker minus one: %q", got)
	}

	if got := string(keepTail([]byte("123"), acts)); got != "123" {
		t.Fatalf("as long as it: %q", got)
	}

	if got := string(keepTail([]byte("0123456789"), acts)); got != "789" {
		t.Fatalf("longer: %q", got)
	}

	if got := keepTail([]byte("0123456789"), nil); len(got) != 0 {
		t.Fatalf("no marker left: %q", got)
	}

	// with no marker left nothing is kept at all: the buffer is released,
	// even an empty one
	if got := keepTail([]byte{}, nil); got != nil {
		t.Fatalf("no marker left: kept %#v", got)
	}
}

func TestJudgeLineAcrossFeeds(t *testing.T) {
	j := &judge{}

	j.feed([]byte("PA"))

	if j.decided {
		t.Fatal("half a line decided")
	}

	j.feed([]byte("SS\r\n"))

	if !j.decided || j.code != ExitPass {
		t.Fatalf("decided %v, code %d", j.decided, j.code)
	}
}

func TestJudgeKeepsNothingOfALineItGaveUp(t *testing.T) {
	j := &judge{}

	if cut := j.feed([]byte(strings.Repeat("x", maxLine+1))); cut != 0 {
		t.Fatalf("cut %d before the line ended", cut)
	}

	j.feed([]byte("tail"))

	if len(j.line) != 0 {
		t.Fatalf("judge keeps %d bytes of a line it gave up on", len(j.line))
	}

	if cut := j.feed([]byte("FAIL\n")); cut != 1 || j.decided {
		t.Fatalf("cut %d, decided %v: the tail of a long line is no verdict", cut, j.decided)
	}
}

func TestRecorderBounds(t *testing.T) {
	long := strings.Repeat("s", 2*maxLine)
	r := newRecorder([]string{"SHORT", long})

	r.Write([]byte("SHO"))
	r.Write([]byte("RT\r\n"))
	r.Write([]byte(strings.Repeat("z", 3*maxLine)))

	if len(r.part) > r.max {
		t.Fatalf("recorder holds %d bytes, bound %d", len(r.part), r.max)
	}

	r.Write([]byte("\n" + long + "\n"))

	if m := r.missing([]string{"SHORT", long}); len(m) != 0 {
		t.Fatalf("missing %d lines", len(m))
	}

	// a line over the bound that is not wanted never matches a short want
	r = newRecorder([]string{"SHORT"})
	r.Write([]byte(strings.Repeat("a", maxLine+1) + "SHORT\n"))

	if m := r.missing([]string{"SHORT"}); len(m) != 1 {
		t.Fatal("a line over the bound matched")
	}

	// nor does the tail of one, which arrives in a later read
	r = newRecorder([]string{"SHORT"})
	r.Write([]byte(strings.Repeat("a", maxLine+1)))
	r.Write([]byte("more"))

	if len(r.part) != 0 {
		t.Fatalf("recorder keeps %d bytes of a line it gave up on", len(r.part))
	}

	r.Write([]byte("SHORT\n"))

	if m := r.missing([]string{"SHORT"}); len(m) != 1 {
		t.Fatal("the tail of a line over the bound matched")
	}

	// the bound is the want's own length when that is longer
	r = newRecorder([]string{long})
	if r.max != len(long)+1 {
		t.Fatalf("bound %d", r.max)
	}
}

type blockWriter struct{ release chan struct{} }

func (b blockWriter) Write(p []byte) (int, error) {
	<-b.release

	return len(p), nil
}

// A send to a guest console nobody reads must not hang the runner.
func TestSendCannotBlockForEver(t *testing.T) {
	w := blockWriter{make(chan struct{})}

	defer close(w.release)

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	start := time.Now()
	code, err := pump(ctx, strings.NewReader("go\n"), io.Discard, []Action{{Marker: "go", Send: "x"}}, w, noBreak)

	if code != ExitTimeout || err == nil || time.Since(start) > 5*time.Second {
		t.Fatalf("exit %d, err %v after %v", code, err, time.Since(start))
	}
}

func TestSendToAGuestThatDoesNotRead(t *testing.T) {
	big := strings.Repeat("A", 1<<20)
	o := opts(mustExe(t))
	o.Timeout = time.Second
	o.Actions = []Action{{Marker: "go", Send: big}}

	t.Setenv("FAKE_QEMU_SCRIPT", `go\n`)
	t.Setenv("FAKE_QEMU_HANG", "1")

	start := time.Now()
	code, _ := Run(context.Background(), o, "kernel", io.Discard)

	if code != ExitTimeout || time.Since(start) > 10*time.Second {
		t.Fatalf("exit %d after %v", code, time.Since(start))
	}
}

func TestQEMUStderrGoesToStderr(t *testing.T) {
	t.Setenv("FAKE_QEMU_SCRIPT", `PASS\n`)
	t.Setenv("FAKE_QEMU_STDERR", "qemu complains\n")

	var out, errw bytes.Buffer

	o := opts(mustExe(t))
	o.Stderr = &errw

	if code, _ := Run(context.Background(), o, "kernel", &out); code != ExitPass {
		t.Fatalf("exit %d", code)
	}

	if strings.Contains(out.String(), "qemu complains") || !strings.Contains(errw.String(), "qemu complains") {
		t.Fatalf("stdout %q, stderr %q", out.String(), errw.String())
	}
}

func TestBreakReachesTheMonitor(t *testing.T) {
	code, out, err := runFake(t, `go\n`, map[string]string{"FAKE_QEMU_MON": "1"}, []Action{{Marker: "go", Break: true}}, 3*time.Second)
	if code != ExitPass || err != nil || !strings.Contains(out, "mon:chardev-send-break con") {
		t.Fatalf("exit %d, err %v, output %q", code, err, out)
	}
}

func TestBreakWithNoMonitorIsATimeout(t *testing.T) {
	code, _, _ := runFake(t, `go\n`, map[string]string{"FAKE_QEMU_HANG": "1"}, []Action{{Marker: "go", Break: true}}, 500*time.Millisecond)
	if code != ExitTimeout {
		t.Fatalf("exit %d, want %d", code, ExitTimeout)
	}
}

func TestPanicGraceEnds(t *testing.T) {
	start := time.Now()

	code, _, _ := runFake(t, `panic: boom\n`, map[string]string{"FAKE_QEMU_HANG": "1"}, nil, 30*time.Second)
	if code != ExitPanic || time.Since(start) > 10*time.Second {
		t.Fatalf("exit %d after %v", code, time.Since(start))
	}
}

func TestInterruptedRunIsNotAVerdict(t *testing.T) {
	t.Setenv("FAKE_QEMU_SCRIPT", `PASS\n`)
	t.Setenv("FAKE_QEMU_HANG", "1")

	ctx, cancel := context.WithCancel(context.Background())

	// PASS settles after a second: the interruption comes first
	time.AfterFunc(300*time.Millisecond, cancel)

	code, err := Run(ctx, opts(mustExe(t)), "kernel", io.Discard)
	if code != ExitStopped || err == nil || !strings.Contains(err.Error(), "interrupted") {
		t.Fatalf("exit %d, err %v", code, err)
	}
}

func TestOnFlagBreak(t *testing.T) {
	t.Setenv("FAKE_QEMU_SCRIPT", `go\n`)
	t.Setenv("FAKE_QEMU_MON", "1")

	var out bytes.Buffer

	cmd := RootCmd()
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"--qemu", mustExe(t), "--on", "go=break", "--timeout", "3s", "kernel"})

	if err := cmd.Execute(); err != nil || !strings.Contains(out.String(), "mon:chardev-send-break con") {
		t.Fatalf("err %v, output %q", err, out.String())
	}
}

func mustExe(t *testing.T) string {
	t.Helper()

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	return exe
}
