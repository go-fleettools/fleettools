package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func goodKVM() kvmOpts {
	return kvmOpts{ISO: "w.iso", Out: "o.qcow2", Edition: "Windows 11 Pro", CPUs: 4, MemoryMB: 6144, DiskGB: 64, Timeout: time.Hour}
}

func TestKVMValidate(t *testing.T) {
	if err := goodKVM().validate(); err != nil {
		t.Fatal(err)
	}
	cases := map[string]func(*kvmOpts){
		"--iso is required":         func(o *kvmOpts) { o.ISO = "" },
		"--out is required":         func(o *kvmOpts) { o.Out = "" },
		"--edition must not":        func(o *kvmOpts) { o.Edition = "" },
		"--cpus must be at least 1": func(o *kvmOpts) { o.CPUs = 0 },
		"--memory-mb at least 4096": func(o *kvmOpts) { o.MemoryMB = 4095 },
		"--disk-gb at least 40":     func(o *kvmOpts) { o.DiskGB = 39 },
		"--timeout must be":         func(o *kvmOpts) { o.Timeout = 0 },
	}
	for want, mut := range cases {
		o := goodKVM()
		mut(&o)
		if err := o.validate(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v", want, err)
		}
	}
}

func TestQemuArgsLayout(t *testing.T) {
	p := kvmPaths{root: "r.qcow2", answer: "a.iso", vars: "v.fd", code: "c.fd", console: "c.log", iso: "w.iso"}
	a := strings.Join(qemuArgs(goodKVM(), p), " ")
	for _, want := range []string{
		"accel=kvm", "-cpu host,-vmx,hv-relaxed,", "-m 6144", "-smp 4", "-serial file:c.log",
		"readonly=on,file=c.fd", "if=pflash,format=raw,file=v.fd",
		"file=r.qcow2 -device ide-hd,drive=root,bus=ahci.0,bootindex=1",
		"file=w.iso -device ide-cd,drive=iso,bus=ahci.1,bootindex=2", "file=a.iso -device ide-cd,drive=answer,bus=ahci.2",
		"e1000e,netdev=n0",
	} {
		if !strings.Contains(a, want) {
			t.Errorf("missing %q in %s", want, a)
		}
	}
	if strings.Contains(a, "virtio") {
		t.Errorf("a virtio CD without --virtio-iso: %s", a)
	}
	if n := strings.Count(a, "ide-hd"); n != 1 {
		t.Errorf("%d fixed disks, want exactly the Windows disk: %s", n, a)
	}
	p.virtio = "v.iso"
	if a := strings.Join(qemuArgs(goodKVM(), p), " "); !strings.Contains(a, "file=v.iso -device ide-cd,drive=virtio,bus=ahci.3") {
		t.Errorf("no virtio CD: %s", a)
	}
	o := goodKVM()
	o.NoKVM = true
	if a := strings.Join(qemuArgs(o, p), " "); !strings.Contains(a, "accel=tcg") || strings.Contains(a, "-cpu host") || strings.Contains(a, "hv-") {
		t.Errorf("--no-kvm: %s", a)
	}
}

// QEMU refuses to start when an enlightenment is on without the ones it needs
// (docs/system/i386/hyperv.rst), and hv-stimer is the one that keeps Windows
// off the HPET.
func TestHVFlagsHaveWhatTheyNeed(t *testing.T) {
	flags := strings.Split(hvFlags, ",")
	needs := map[string][]string{
		"hv-stimer":   {"hv-vpindex", "hv-synic", "hv-time"},
		"hv-synic":    {"hv-vpindex"},
		"hv-tlbflush": {"hv-vpindex"},
		"hv-ipi":      {"hv-vpindex"},
	}
	for f, deps := range needs {
		for _, want := range append([]string{f}, deps...) {
			if !slices.Contains(flags, want) {
				t.Errorf("%s is missing (%s needs %v): %s", want, f, deps, hvFlags)
			}
		}
	}
}

func TestSnapshotSaysWhenTheDiskWasWritten(t *testing.T) {
	f := filepath.Join(t.TempDir(), "root.qcow2")
	if err := os.WriteFile(f, make([]byte, 3<<20), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(f, old, old); err != nil {
		t.Fatal(err)
	}
	var w bytes.Buffer
	snapshot(kvmPaths{root: f}, 1, &w)
	if got := w.String(); !strings.HasPrefix(got, "disk: 3 MiB allocated, last written 2h0m") {
		t.Errorf("got %q", got)
	}
	w.Reset()
	snapshot(kvmPaths{root: f + ".none"}, 1, &w)
	if w.Len() != 0 {
		t.Errorf("a missing disk printed %q", w.String())
	}
}

func TestQemuArgsMonitor(t *testing.T) {
	monitor := func(a []string) string {
		for i, x := range a {
			if x == "-monitor" && i+1 < len(a) {
				return a[i+1]
			}
		}
		return "<absent>"
	}
	if got := monitor(qemuArgs(kvmOpts{CPUs: 1, MemoryMB: 4096}, kvmPaths{})); got != "none" {
		t.Fatalf("no monitor wanted, got %q", got)
	}
	if got := monitor(qemuArgs(kvmOpts{CPUs: 1, MemoryMB: 4096}, kvmPaths{monitor: "/m/m.sock"})); got != "unix:/m/m.sock,server,nowait" {
		t.Fatalf("monitor socket missing, got %q", got)
	}
}

func TestConsoleProgress(t *testing.T) {
	seen := map[string]bool{}
	var w bytes.Buffer
	m, f := consoleProgress("boot\r\nOSVM: one\r\nnoise\nOSVM: two\n", seen, &w)
	if m || f != "" || w.String() != "guest: one\nguest: two\n" {
		t.Fatalf("m=%v f=%q out=%q", m, f, w.String())
	}
	w.Reset()
	m, f = consoleProgress("OSVM: one\nOSVM: three\nOSVM: FAILED: boom\nOSVM: "+buildMarker+"\n", seen, &w)
	if !m || f != "OSVM: FAILED: boom" || w.String() != "guest: three\nguest: FAILED: boom\nguest: "+buildMarker+"\n" {
		t.Fatalf("m=%v f=%q out=%q", m, f, w.String())
	}
}

// What the guest writes reaches the CI log: escaped, and bounded per line.
func TestConsoleProgressPrintsGuestTextSafely(t *testing.T) {
	var w bytes.Buffer
	long := strings.Repeat("x", 2*maxErrText)
	_, f := consoleProgress("OSVM: a\x1b[2Jb\nOSVM: "+long+"\nOSVM: FAILED: \x1b[31m"+long+"\n", map[string]bool{}, &w)
	if !strings.HasPrefix(w.String(), "guest: a\\u001b[2Jb\n") {
		t.Errorf("the escape sequence is not shown escaped: %.60q", w.String())
	}
	if !strings.HasPrefix(f, "OSVM: FAILED: \\u001b[31mx") || len(f) > maxErrText+100 {
		t.Errorf("failure of %d bytes: %.60q", len(f), f)
	}
	for _, line := range strings.Split(w.String(), "\n") {
		if strings.ContainsRune(line, 0x1b) || len(line) > maxErrText+100 {
			t.Errorf("printed line of %d bytes: %.60q", len(line), line)
		}
	}
}

// The runner obeys "##[command]" anywhere in a log line, so the "guest:" prefix
// does not disarm it.
func TestGuestTextCannotCommandTheRunner(t *testing.T) {
	var w bytes.Buffer
	_, f := consoleProgress("OSVM: a ##[add-mask]b\nOSVM: FAILED: ###[error]c ##\x1b[2J\n", map[string]bool{}, &w)
	if got := w.String() + f; strings.Contains(got, "##[") {
		t.Errorf("a runner command got through: %q", got)
	}
	if !strings.HasPrefix(w.String(), "guest: a #\\u0023[add-mask]b\n") {
		t.Errorf("the command is not shown escaped: %q", w.String())
	}
}

// The seen lines of a long build must not keep the console of every tick alive.
func TestConsoleProgressKeepsOnlyTheLines(t *testing.T) {
	seen := map[string]bool{}
	pad := strings.Repeat("x", maxConsoleBytes-100)
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	const ticks = 64
	for i := range ticks {
		consoleProgress(fmt.Sprintf("OSVM: line %d\nOSVM: %d%s\n", i, i, pad), seen, io.Discard)
	}
	runtime.GC()
	runtime.ReadMemStats(&after)
	if len(seen) != 2*ticks {
		t.Fatalf("%d lines seen, want %d", len(seen), 2*ticks)
	}
	for k := range seen {
		if len(k) > maxErrText+100 {
			t.Fatalf("a seen line of %d bytes is kept whole", len(k))
		}
	}
	if grown := int64(after.HeapAlloc) - int64(before.HeapAlloc); grown > ticks*maxConsoleBytes/4 {
		t.Errorf("%d MiB kept for %d lines", grown>>20, len(seen))
	}
	runtime.KeepAlive(seen)
}

func TestReadConsoleIsBounded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "console.log")
	if _, err := readConsole(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing console: err = %v", err)
	}
	if _, err := readConsole(filepath.Dir(path)); err == nil {
		t.Fatal("a console that cannot be read (a directory) was taken for an empty one")
	}
	for _, c := range []struct {
		size int
		ok   bool
	}{{maxConsoleBytes, true}, {maxConsoleBytes + 1, false}} {
		if err := os.WriteFile(path, bytes.Repeat([]byte("x"), c.size), 0o600); err != nil {
			t.Fatal(err)
		}
		out, err := readConsole(path)
		if (err == nil) != c.ok || c.ok && len(out) != c.size {
			t.Errorf("%d bytes: read %d, err = %v", c.size, len(out), err)
		}
	}
}

// A guest that floods its console is stopped, whether it still runs or has
// already powered off with the success marker, and none of the flood is printed.
func TestRunQemuStopsAFloodingGuest(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell stand-in for qemu")
	}
	defer func(d time.Duration) { tickEvery = d }(tickEvery)
	for name, c := range map[string]struct {
		tick   time.Duration
		script string
	}{
		"still running": {time.Millisecond, "exec sleep 300"},
		"powered off":   {time.Hour, "exit 0"},
	} {
		t.Run(name, func(t *testing.T) {
			tickEvery = c.tick
			dir := t.TempDir()
			o := goodKVM()
			o.Qemu = filepath.Join(dir, "qemu")
			if err := os.WriteFile(o.Qemu, []byte("#!/bin/sh\n"+c.script+"\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			p := kvmPaths{console: filepath.Join(dir, "console.log")}
			flood := "OSVM: " + buildMarker + "\n" + strings.Repeat("OSVM: flood\n", maxConsoleBytes/12+1)
			if err := os.WriteFile(p.console, []byte(flood), 0o600); err != nil {
				t.Fatal(err)
			}
			var w bytes.Buffer
			err := runQemu(t.Context(), o, p, &w)
			if err == nil || !strings.Contains(err.Error(), "more than 1024 KiB on its console") {
				t.Fatalf("err = %v", err)
			}
			if strings.Contains(w.String(), "flood") {
				t.Errorf("the flood was printed: %.80q", w.String())
			}
		})
	}
}

// The last line quoted by a silence error is the guest's too.
func TestRunQemuBoundsTheQuotedLastLine(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell stand-in for qemu")
	}
	defer func(d time.Duration) { tickEvery = d }(tickEvery)
	tickEvery = time.Millisecond
	long := "OSVM: ##[add-mask]" + strings.Repeat("x", 4*maxErrText) + "\n"
	for name, console := range map[string]string{
		"silent":      "OSVM: firstlogon pass\nOSVM: provision start\n" + long,
		"never began": long,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			o := goodKVM()
			o.Qemu = filepath.Join(dir, "qemu")
			if err := os.WriteFile(o.Qemu, []byte("#!/bin/sh\nexec sleep 300\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			p := kvmPaths{console: filepath.Join(dir, "console.log")}
			if err := os.WriteFile(p.console, []byte(console), 0o600); err != nil {
				t.Fatal(err)
			}
			err := runQemu(t.Context(), o, p, &bytes.Buffer{})
			if err == nil || !strings.Contains(err.Error(), "truncated") || strings.Contains(err.Error(), "##[") || len(err.Error()) > maxErrText+1000 {
				t.Fatalf("err = %.200v", err)
			}
		})
	}
}

// fakeQemu writes a shell script that appends console to the file named by
// "-serial file:<path>" and exits with code, standing in for qemu-system.
func fakeQemu(t *testing.T, console string, code int) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell stand-in for qemu")
	}
	dir := t.TempDir()
	body := "#!/bin/sh\nwhile [ $# -gt 0 ]; do case \"$1\" in file:*) f=${1#file:};; esac; shift; done\nprintf '%s' \"$CONSOLE\" >> \"$f\"\nexit " + string(rune('0'+code)) + "\n"
	p := filepath.Join(dir, "qemu")
	if err := os.WriteFile(p, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CONSOLE", console)
	return p
}

func TestRunQemuVerdicts(t *testing.T) {
	cases := map[string]struct {
		console string
		code    int
		want    string // "" = success
	}{
		"marker then poweroff": {"OSVM: step\nOSVM: " + buildMarker + "\n", 0, ""},
		"poweroff no marker":   {"OSVM: step\n", 0, "powered off without " + buildMarker},
		"failed line":          {"OSVM: FAILED: git\n", 0, "reported a failure: OSVM: FAILED: git"},
		"qemu error":           {"OSVM: " + buildMarker + "\n", 1, "qemu ended"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			o := goodKVM()
			o.Qemu = fakeQemu(t, c.console, c.code)
			p := kvmPaths{console: filepath.Join(t.TempDir(), "console.log")}
			var w bytes.Buffer
			err := runQemu(context.Background(), o, p, &w)
			switch {
			case c.want == "" && err != nil:
				t.Fatal(err)
			case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
				t.Fatalf("err = %v, want %q", err, c.want)
			}
		})
	}
}

func TestKVMDryRunPrintsAndRunsNothing(t *testing.T) {
	out, err := run("image", "build", "windows", "kvm", "--iso=w.iso", "--out=o.qcow2", "--dry-run", "--virtio-iso=v.iso")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "qemu-system-x86_64 -machine q35,accel=kvm") || !strings.Contains(out, "<unattend") || strings.Contains(out, "\r") {
		t.Fatalf("dry run:\n%s", out)
	}
	if _, err := os.Stat("o.qcow2"); err == nil {
		t.Fatal("a dry run wrote the output")
	}
}

func TestKVMRefusals(t *testing.T) {
	existing := filepath.Join(t.TempDir(), "o.qcow2")
	if err := os.WriteFile(existing, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--out=x"}, "--iso is required"},
		{[]string{"--iso=w.iso"}, "--out is required"},
		{[]string{"--iso=w.iso", "--out=x", "--upload"}, "--upload needs --cloud"},
		{[]string{"--iso=w.iso", "--out=" + existing, "--no-kvm"}, "already exists"},
		{[]string{"--iso=" + existing, "--iso-sha256=00", "--out=" + existing + ".new", "--no-kvm"}, "is not the expected"},
	} {
		_, err := run(append([]string{"image", "build", "windows", "kvm"}, c.args...)...)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v: err = %v, want %q", c.args, err, c.want)
		}
	}
}

func TestFirstExisting(t *testing.T) {
	a := filepath.Join(t.TempDir(), "a.fd")
	if err := os.WriteFile(a, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := firstExisting("", []string{"/nonexistent/x", a}); err != nil || got != a {
		t.Fatalf("got %q, %v", got, err)
	}
	if got, err := firstExisting(a, nil); err != nil || got != a {
		t.Fatalf("given: %q, %v", got, err)
	}
	if _, err := firstExisting("/nonexistent/y", []string{a}); err == nil {
		t.Fatal("a missing given path was accepted")
	}
	if _, err := firstExisting("", []string{"/nonexistent/x"}); err == nil || !slices.Contains(strings.Fields(err.Error()), "/nonexistent/x,") && !strings.Contains(err.Error(), "install ovmf") {
		t.Fatalf("err = %v", err)
	}
}

func TestWriteAnswerISO(t *testing.T) {
	p := filepath.Join(t.TempDir(), "answer.iso")
	var w bytes.Buffer
	if err := writeAnswerISO(p, "Windows 11 Pro", &w); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(p); err != nil || fi.Size() == 0 {
		t.Fatalf("no answer ISO: %v", err)
	}
	if err := writeAnswerISO(p, "Windows 11 Pro", &w); err == nil {
		t.Fatal("an existing answer ISO was overwritten")
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatal("a refused write removed the existing file:", err)
	}
}

// TestPressAnyKey serves a QEMU monitor on a unix socket and checks that Enter
// is sent, then that a cancelled context stops the sender.
func TestPressAnyKey(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "m.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Skip("no unix socket:", err)
	}
	defer l.Close()
	got := make(chan string, 8)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_, _ = c.Write([]byte("QEMU monitor\n"))
			line, _ := bufio.NewReader(c).ReadString('\n')
			got <- strings.TrimSpace(line)
			c.Close()
		}
	}()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { pressAnyKey(ctx, sock, time.Minute); close(done) }()
	select {
	case line := <-got:
		if line != "sendkey ret" {
			t.Fatalf("sent %q", line)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no key was sent")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("pressAnyKey ignored the cancelled context")
	}
	if err := screenshot(filepath.Join(t.TempDir(), "none.sock"), "x.png"); err == nil {
		t.Fatal("a missing monitor socket was accepted")
	}
}

func TestShotDue(t *testing.T) {
	got := 0
	for n := 1; n <= 50; n++ {
		if shotDue(n) {
			got++
		}
	}
	if got != 25 || !shotDue(50) || shotDue(52) || shotDue(51) {
		t.Errorf("first 500 s take %d screenshots, want 25 (every 20 s)", got)
	}
	if shotDue(61) || shotDue(91) || !shotDue(60) || !shotDue(90) || !shotDue(120) {
		t.Errorf("after ten minutes screenshots are every 5 minutes (ticks 90, 120, ...)")
	}
}

// missingDisk calls read on a path that does not exist and reports a panic as
// a failed assertion: a missing disk file (not yet created, or removed by a
// cleanup) is a normal state of the watch loop, never a crash.
func missingDisk[T any](t *testing.T, read func(string) (T, bool)) (got T, ok bool) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("a missing disk file panicked instead of reporting false: %v", r)
		}
	}()
	return read(filepath.Join(t.TempDir(), "nope"))
}

func TestDiskBytes(t *testing.T) {
	if n, ok := missingDisk(t, diskBytes); ok || n != 0 {
		t.Errorf("a missing disk reported a size: %d, %v", n, ok)
	}
	f := filepath.Join(t.TempDir(), "d")
	if err := os.WriteFile(f, make([]byte, 10), 0o600); err != nil {
		t.Fatal(err)
	}
	if n, ok := diskBytes(f); !ok || n != 10 {
		t.Errorf("diskBytes = %d, %v", n, ok)
	}
}

func TestStatDisk(t *testing.T) {
	if st, ok := missingDisk(t, statDisk); ok || st != (diskState{}) {
		t.Errorf("a missing disk reported %+v, %v", st, ok)
	}
	f := filepath.Join(t.TempDir(), "d")
	if err := os.WriteFile(f, make([]byte, 10), 0o600); err != nil {
		t.Fatal(err)
	}
	before := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := os.Chtimes(f, before, before); err != nil {
		t.Fatal(err)
	}
	s, ok := statDisk(f)
	if !ok || s.size != 10 || !s.mtime.Equal(before) {
		t.Fatalf("statDisk = %+v, %v", s, ok)
	}
	// a write inside what is already allocated: same size, new time
	h, err := os.OpenFile(f, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, werr := h.WriteAt([]byte{1}, 3)
	if cerr := h.Close(); werr != nil || cerr != nil {
		t.Fatal(werr, cerr)
	}
	after, _ := statDisk(f)
	if after.size != s.size || after.mtime.Equal(s.mtime) {
		t.Errorf("an in-place write: %+v then %+v", s, after)
	}
}

func TestDiskWatch(t *testing.T) {
	t0 := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	base := diskState{size: 100, mtime: t0}
	for _, c := range []struct {
		name  string
		next  diskState
		tick  int
		last  int
		stall bool
	}{
		{"nothing changes, one tick early", base, 10 + stallTicks - 1, 10, false},
		{"nothing changes for stallTicks", base, 10 + stallTicks, 10, true},
		{"same instant in another zone", diskState{100, t0.In(time.FixedZone("x", 3600))}, 10 + stallTicks, 10, true},
		{"the size grows", diskState{101, t0}, 10 + stallTicks, 10 + stallTicks, false},
		{"the size shrinks", diskState{99, t0}, 10 + stallTicks, 10 + stallTicks, false},
		{"only the time moves", diskState{100, t0.Add(time.Nanosecond)}, 10 + stallTicks, 10 + stallTicks, false},
	} {
		var d diskWatch
		d.observe(10, base)
		last := d.observe(c.tick, c.next)
		if last != c.last || diskStalled(c.tick, last, 0) != c.stall {
			t.Errorf("%s: last write at %d, stalled = %t", c.name, last, diskStalled(c.tick, last, 0))
		}
	}
	// the clock restarts from the latest write, not from the first observation
	var d diskWatch
	d.observe(10, base)
	moved := diskState{100, t0.Add(time.Second)}
	d.observe(20, moved)
	if got := d.observe(19+stallTicks, moved); got != 20 || diskStalled(19+stallTicks, got, 0) || !diskStalled(20+stallTicks, got, 0) {
		t.Errorf("after a write at tick 20: last = %d", got)
	}
}

func TestDiskStalled(t *testing.T) {
	for _, c := range []struct {
		name                  string
		ticks, lastTick, line int
		want                  bool
	}{
		{"before any guest line, not yet", 100 + stallTicks - 1, 100, 0, false},
		{"before any guest line, stalled", 100 + stallTicks, 100, 0, true},
		{"after the first line, same stall", 100 + stallTicks*3, 100, 50, false},
	} {
		if got := diskStalled(c.ticks, c.lastTick, c.line); got != c.want {
			t.Errorf("%s: diskStalled = %t", c.name, got)
		}
	}
}

func TestLastGuestLine(t *testing.T) {
	if got := lastGuestLine("x\r\nOSVM: specialize pass\r\nnoise\r\nOSVM: setupcomplete\r\n"); got != "setupcomplete" {
		t.Errorf("got %q", got)
	}
	if got := lastGuestLine("none"); got != "" {
		t.Errorf("got %q", got)
	}
}

func TestGuestQuiet(t *testing.T) {
	specialize := "OSVM: specialize pass"
	for _, c := range []struct {
		name        string
		lines       []string
		ticks, last int
		want        bool
	}{
		{"no line yet", nil, 9999, 0, false},
		{"logon, one tick early", []string{specialize, "OSVM: firstlogon pass"}, 100 + quietTicks - 1, 100, false},
		{"logon, silent", []string{specialize, "OSVM: firstlogon pass"}, 100 + quietTicks, 100, true},
		{"launcher, silent", []string{specialize, "OSVM: firstlogon scripts copied, launching PowerShell"}, 100 + quietTicks, 100, true},
		{"script started, logon line lost", []string{specialize, "OSVM: provision start"}, 100 + quietTicks, 100, true},
		// run 52012320272: OOBE took over 20 minutes and nothing of ours runs in it
		{"specialize only", []string{specialize}, 100 + quietTicks, 100, false},
		{"setupcomplete is not the logon", []string{specialize, "OSVM: setupcomplete"}, 100 + quietTicks, 100, false},
	} {
		seen := map[string]bool{}
		for _, l := range c.lines {
			seen[l] = true
		}
		if got := guestQuiet(seen, c.ticks, c.last, quietTicks); got != c.want {
			t.Errorf("%s: guestQuiet = %t", c.name, got)
		}
	}
	// a guest that dies before its logon is still stopped, by the longer bound
	if consoleSilence(100+provisionTicks, 100, false) == "" {
		t.Error("nothing bounds a guest that goes silent before its first logon")
	}
}

// Run 52040129693 was killed 20 minutes into the one reboot of a specialized
// build; the longer bound holds only while the reboot line is the last one.
func TestQuietBoundDuringTheReboot(t *testing.T) {
	console := "OSVM: firstlogon pass\r\nOSVM: provision start\r\nOSVM: " + rebootLine + "\r\n"
	seen := map[string]bool{}
	consoleProgress(console, seen, &bytes.Buffer{})
	bound := quietBound(lastGuestLine(console))
	if guestQuiet(seen, 100+quietTicks, 100, bound) || guestQuiet(seen, 100+rebootTicks-1, 100, bound) {
		t.Error("a rebooting guest was stopped before rebootTicks")
	}
	if !guestQuiet(seen, 100+rebootTicks, 100, bound) {
		t.Error("nothing bounds a guest that never comes back from its reboot")
	}
	retried := console + "OSVM: " + rebootRetryPrefix + "5 on try 1; trying again in 10 s: Access is denied.(5)\r\n"
	if got := quietBound(lastGuestLine(retried)); got != rebootTicks {
		t.Errorf("after a refused request the bound is %d ticks, want %d: the next one may be granted", got, rebootTicks)
	}
	if got := quietBound(lastGuestLine(retried + "OSVM: verify start (after the reboot)\r\n")); got != quietTicks {
		t.Errorf("after a retried reboot the bound is %d ticks, want %d", got, quietTicks)
	}
	if got := quietBound(lastGuestLine(console + "OSVM: verify start (after the reboot)\r\n")); got != quietTicks {
		t.Errorf("after the reboot the bound is %d ticks, want %d", got, quietTicks)
	}
	if rebootTicks <= 85*6 {
		t.Errorf("rebootTicks = %d, under the 85 minutes green run 49144716154 needed", rebootTicks)
	}
}

// runQemu itself must apply the bound of the last new line: a guest that stops
// talking is killed, and the error names the bound that was applied.
func TestRunQemuStopsASilentGuest(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell stand-in for qemu")
	}
	defer func(d time.Duration) { tickEvery = d }(tickEvery)
	tickEvery = time.Millisecond
	qemu := filepath.Join(t.TempDir(), "qemu")
	if err := os.WriteFile(qemu, []byte("#!/bin/sh\nexec sleep 300\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	started := "OSVM: firstlogon pass\nOSVM: provision start\n"
	for name, c := range map[string]struct{ console, want string }{
		"after an ordinary line":  {started + "OSVM: git\n", `silent for 20 minutes without ` + buildMarker + ` (3 lines seen, last "git"`},
		"after the reboot line":   {started + "OSVM: " + rebootLine + "\n", `silent for 120 minutes without ` + buildMarker + ` (3 lines seen, last "` + rebootLine + `"`},
		"script that never began": {"OSVM: specialize pass\n", `no "provision start" line 60 minutes after`},
	} {
		t.Run(name, func(t *testing.T) {
			o := goodKVM()
			o.Qemu = qemu
			p := kvmPaths{console: filepath.Join(t.TempDir(), "console.log")}
			if err := os.WriteFile(p.console, []byte(c.console), 0o600); err != nil {
				t.Fatal(err)
			}
			err := runQemu(t.Context(), o, p, &bytes.Buffer{})
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
		})
	}
}

// repeatAfterReboot appends an already seen line to the console as soon as
// runQemu reports the reboot line, so the next tick reads it as the last line.
type repeatAfterReboot struct {
	console string
	done    bool
	err     error
}

func (r *repeatAfterReboot) Write(b []byte) (int, error) {
	if !r.done && bytes.Contains(b, []byte(rebootLine)) {
		r.done = true
		f, err := os.OpenFile(r.console, os.O_APPEND|os.O_WRONLY, 0)
		if err == nil {
			_, err = f.WriteString("OSVM: git\n")
			err = errors.Join(err, f.Close())
		}
		r.err = err
	}
	return len(b), nil
}

// A line that repeats is not news: it must not shorten the reboot bound.
func TestRunQemuKeepsTheRebootBoundOnARepeatedLine(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell stand-in for qemu")
	}
	defer func(d time.Duration) { tickEvery = d }(tickEvery)
	tickEvery = time.Millisecond
	dir := t.TempDir()
	o := goodKVM()
	o.Qemu = filepath.Join(dir, "qemu")
	if err := os.WriteFile(o.Qemu, []byte("#!/bin/sh\nexec sleep 300\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	p := kvmPaths{console: filepath.Join(dir, "console.log")}
	console := "OSVM: firstlogon pass\nOSVM: provision start\nOSVM: git\nOSVM: " + rebootLine + "\n"
	if err := os.WriteFile(p.console, []byte(console), 0o600); err != nil {
		t.Fatal(err)
	}
	w := &repeatAfterReboot{console: p.console}
	err := runQemu(t.Context(), o, p, w)
	if !w.done || w.err != nil {
		t.Fatalf("the repeated line was not written: done %t, %v", w.done, w.err)
	}
	want := `silent for 120 minutes without ` + buildMarker + ` (4 lines seen, last "git"`
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %v, want %q", err, want)
	}
}

// The longer bound is chosen by the exact line the script prints last, or by
// the first words of the line it prints after a refused request.
func TestRebootLineIsWhatTheScriptPrints(t *testing.T) {
	if n := strings.Count(specializedProvisionScript, "Say \""+rebootRetryPrefix); n != 1 {
		t.Errorf("winprovision_specialized.ps1 says %q %d times, want once", rebootRetryPrefix, n)
	}
	if n := strings.Count(specializedProvisionScript, "Say '"+rebootLine+"'"); n != 1 {
		t.Errorf("winprovision_specialized.ps1 says %q %d times, want once", rebootLine, n)
	}
}

// The quiet bound is armed by what the answer file prints: a reworded marker
// would disarm it without a word.
func TestLogonLineIsWhatTheAnswerFilePrints(t *testing.T) {
	if !strings.Contains(firstLogonMarker, logonLine) {
		t.Errorf("firstLogonMarker %q does not contain %q", firstLogonMarker, logonLine)
	}
}

func TestConsoleSilence(t *testing.T) {
	cases := []struct {
		name           string
		ticks, first   int
		started, fails bool
	}{
		{"fresh", 10, 0, false, false},
		{"no console at all, one tick before 150 minutes", 150*6 - 1, 0, false, false},
		{"no console at all for 150 minutes", 150 * 6, 0, false, true},
		{"no console at all, one tick after", 150*6 + 1, 0, false, true},
		{"script started", noConsoleTicks * 2, 0, true, false},
		{"line seen, script not yet due", 100 + provisionTicks - 1, 100, false, false},
		{"line seen, no script 60 minutes later", 100 + provisionTicks, 100, false, true},
		{"script started in time", 100 + provisionTicks*3, 100, true, false},
	}
	for _, c := range cases {
		got := consoleSilence(c.ticks, c.first, c.started)
		if (got != "") != c.fails {
			t.Errorf("%s: consoleSilence = %q, fails = %v", c.name, got, c.fails)
		}
	}
}

func TestBootRetryDue(t *testing.T) {
	cases := []struct {
		name     string
		since    int
		size     int64
		resets   int
		wantDone bool
	}{
		{"too early", bootRetryTicks - 1, 92 << 20, 0, false},
		{"stuck at the UEFI shell", bootRetryTicks, 92 << 20, 0, true},
		{"installing: disk grew", bootRetryTicks * 3, bootGrewBytes, 0, false},
		{"after two resets", bootRetryTicks, 92 << 20, 2, true},
		{"out of resets", bootRetryTicks * 9, 92 << 20, maxBootResets, false},
	}
	for _, c := range cases {
		if got := bootRetryDue(c.since, c.size, c.resets); got != c.wantDone {
			t.Errorf("%s: bootRetryDue = %v, want %v", c.name, got, c.wantDone)
		}
	}
}
