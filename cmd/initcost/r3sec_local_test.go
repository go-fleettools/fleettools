//go:build linux

package main

// Local reviewer tests (security round 3 of #564). Not pushed.
// A test that FAILS here reproduces a finding; a test that passes is a witness
// that the claimed fix holds.

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// r3alive reads /proc: a zombie is dead, a missing entry is dead.
func r3alive(pid int) bool {
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	i := bytes.LastIndexByte(raw, ')')
	if i < 0 || i+2 >= len(raw) {
		return false
	}
	return raw[i+2] != 'Z' && raw[i+2] != 'X'
}

func r3pid(t *testing.T, pidfile string) int {
	t.Helper()
	for i := 0; i < 100; i++ {
		raw, err := os.ReadFile(pidfile)
		if err == nil && strings.HasSuffix(string(raw), "\n") {
			pid, perr := strconv.Atoi(strings.TrimSpace(string(raw)))
			if perr != nil {
				t.Fatal(perr)
			}
			return pid
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("no pid file")
	return 0
}

// r3gone waits up to 3 s for pid to die and says whether it did.
func r3gone(pid int) bool {
	for i := 0; i < 60; i++ {
		if !r3alive(pid) {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return false
}

// ---- witnesses of the round-2 fixes ----

func TestR3WitnessDeny(t *testing.T) {
	for _, p := range []string{".", "..", "a/./b", "a/../b", "regexp/", "/regexp", "a//b", "./x", "../x", "./...", "../...", "a/../...", "regexp,", ",regexp", "a/b/....", "//..."} {
		if got, err := parseDeny(p); err == nil {
			t.Errorf("--deny %q accepted as %q", p, got)
		}
	}
	for _, p := range []string{"regexp", "a/b/...", "github.com/spf13/cobra/...", "a.b/c..d"} {
		if _, err := parseDeny(p); err != nil {
			t.Errorf("--deny %q refused: %v", p, err)
		}
	}
	// Informational: other spellings that equal no import path.
	for _, p := range []string{`a\..\b`, "regexp\x00", "a/b:c", "%2e%2e/x", "a/․․/b"} {
		_, err := parseDeny(p)
		t.Logf("info: --deny %q -> err=%v", p, err)
	}
}

func TestR3WitnessFuzzSeeds(t *testing.T) {
	dir := filepath.Join("testdata", "fuzz", "FuzzReadBaseline")
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(ents) != 5 {
		t.Errorf("%d seeds, want 5", len(ents))
	}
	raw, err := os.ReadFile(filepath.Join(dir, "seed-kelvin"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(raw, []byte("K")) && !bytes.Contains(raw, []byte(`K`)) && !bytes.Contains(raw, []byte(`\xe2\x84\xaa`)) {
		t.Errorf("seed-kelvin holds no Kelvin sign: %q", raw)
	}
}

func TestR3WitnessCaseFold(t *testing.T) {
	for _, body := range []string{
		`{"total_allocs":100,"TOTAL_ALLOCS":1,"packages":{}}`,
		`{"total_allocs":1,"packages":{"main":1},"PACKAGES":{"main":999999}}`,
		"{\"total_allocs\":1,\"packages\":{},\"pacKages\":{\"x\":9}}",
		"{\"total_allocs\":1,\"total_allocſ\":9,\"packages\":{}}",
		`{"total_allocs":1,"total_allocs":9,"packages":{}}`,
		`{"total_allocs":1,"packages":{"a":1,"a":9}}`,
		`{"total_allocs":1,"total_allocs":9,"packages":{}}`,
		`{"total_allocs":1,"packages":{"a":1,"a":9}}`,
	} {
		if b, err := readBaseline(r2write(t, body)); err == nil {
			t.Errorf("accepted %q as %+v", body, b)
		}
	}
}

func TestR3WitnessGoListStderrQuoted(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(dir, "go")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\nprintf '\\033]0;r3\\007\\033[2J\\r\\nhello\\n' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	_, err := goList(context.Background(), dir, ".")
	if err == nil {
		t.Fatal("no error")
	}
	t.Logf("error: %s", strconv.Quote(err.Error()))
	if strings.ContainsAny(err.Error(), "\x1b\x07\r\n") {
		t.Errorf("control bytes relayed")
	}
	if !strings.Contains(err.Error(), "hello") {
		t.Errorf("stderr not relayed at all")
	}
}

// Double fork, same group: killed by the group kill.
func TestR3WitnessDoubleForkSameGroupIsKilled(t *testing.T) {
	pidfile := filepath.Join(t.TempDir(), "pid")
	t.Setenv("PIDFILE", pidfile)
	bin := script(t, `( ( sleep 60 & echo $! > "$PIDFILE" ) & )
sleep 60`)
	if _, err := once(context.Background(), bin, nil, 500*time.Millisecond); err == nil {
		t.Fatal("a hung binary was not refused")
	}
	pid := r3pid(t, pidfile)
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	if !r3gone(pid) {
		t.Errorf("double-forked grandchild %d outlived the timeout", pid)
	}
}

// ---- hunt ----

// A child that calls setsid leaves the group, so no group kill can reach it.
// The contract the review accepted
// (https://github.com/go-fleettools/fleettools/pull/564#issuecomment-7631556291):
// a plain descendant IS killed by the group kill, and the limit for a setsid
// child is documented in the help and the README.
func TestR3SetsidChildEscapesTheGroupKill(t *testing.T) {
	pidfile := filepath.Join(t.TempDir(), "pid")
	t.Setenv("PIDFILE", pidfile)
	bin := script(t, `sleep 60 >/dev/null 2>&1 &
echo $! > "$PIDFILE"
sleep 60`)
	if _, err := once(context.Background(), bin, nil, 500*time.Millisecond); err == nil {
		t.Fatal("a hung binary was not refused")
	}
	pid := r3pid(t, pidfile)
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	if !r3gone(pid) {
		t.Errorf("plain descendant %d outlived the timeout", pid)
	}
	readme, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	const limit = "its own session (setsid)"
	if !strings.Contains(longHelp, limit) {
		t.Errorf("help does not state the setsid limit (%q)", limit)
	}
	if !strings.Contains(string(readme), "`setsid` child escapes") {
		t.Errorf("README does not state the setsid limit")
	}
}

// A round that ends normally leaves its background child running: the group is
// only killed on a timeout.
func TestR3BackgroundChildOutlivesANormalRound(t *testing.T) {
	pidfile := filepath.Join(t.TempDir(), "pid")
	t.Setenv("PIDFILE", pidfile)
	bin := script(t, `sleep 60 >/dev/null 2>&1 &
echo $! > "$PIDFILE"
echo '`+fooLine+`' >&2
exit 0`)
	in, err := once(context.Background(), bin, nil, 10*time.Second)
	t.Logf("once: %v inits, err=%v", len(in), err)
	pid := r3pid(t, pidfile)
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	if !r3gone(pid) {
		t.Errorf("background child %d outlived a round that returned", pid)
	}
}

func TestR3HelperOnce(t *testing.T) {
	if os.Getenv("R3_HELPER") != "once" {
		t.Skip("helper")
	}
	_, _ = once(context.Background(), os.Getenv("R3_BIN"), nil, 5*time.Minute)
}

// An interrupt of the tool (a terminal ^C goes to the foreground group) no
// longer reaches the measured binary, which now sits in a group of its own.
func TestR3InterruptLeavesTheMeasuredBinaryRunning(t *testing.T) {
	pidfile := filepath.Join(t.TempDir(), "pid")
	bin := script(t, `echo $$ > "$PIDFILE"
sleep 120`)
	h := exec.Command(os.Args[0], "-test.run=^TestR3HelperOnce$")
	h.Env = append(os.Environ(), "R3_HELPER=once", "R3_BIN="+bin, "PIDFILE="+pidfile)
	h.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := h.Start(); err != nil {
		t.Fatal(err)
	}
	pid := r3pid(t, pidfile)
	t.Cleanup(func() { _ = syscall.Kill(-pid, syscall.SIGKILL) })
	// What a terminal does on ^C: SIGINT to every member of the tool's group.
	if err := syscall.Kill(-h.Process.Pid, syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	werr := h.Wait()
	t.Logf("tool ended: %v", werr)
	if !r3gone(pid) {
		t.Errorf("measured binary %d still runs after the tool was interrupted", pid)
	}
}

// A bare name is looked up in PATH, not in the current directory.
func TestR3BareNameMeasuresThePathBinary(t *testing.T) {
	pathDir, cwd := t.TempDir(), t.TempDir()
	mk := func(dir, pkg string) {
		body := "#!/bin/sh\necho 'init " + pkg + " @0.1 ms, 0.01 ms clock, 8 bytes, 1 allocs' >&2\n"
		if err := os.WriteFile(filepath.Join(dir, "r3fakebin"), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	mk(pathDir, "frompath")
	mk(cwd, "fromcwd")
	t.Setenv("PATH", pathDir+":"+os.Getenv("PATH"))
	t.Chdir(cwd)
	in, err := once(context.Background(), "r3fakebin", nil, 10*time.Second)
	if err != nil {
		t.Logf("refused: %v", err)
		return
	}
	if in[0].Pkg != "fromcwd" {
		t.Errorf("measured %q: the binary installed in PATH, not ./r3fakebin", in[0].Pkg)
	}
}

// --deny reads `go list` with no build tags: a package linked only under a tag
// is not seen.
func TestR3DenyDoesNotSeeTaggedImports(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"go.mod":  "module r3tag\n\ngo 1.21\n",
		"main.go": "package main\n\nfunc main() {}\n",
		"tag.go":  "//go:build r3tag\n\npackage main\n\nimport _ \"regexp\"\n",
	}
	for n, c := range files {
		if err := os.WriteFile(filepath.Join(dir, n), []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("GOFLAGS", "")
	t.Setenv("GOWORK", "off")
	// Contract accepted in
	// https://github.com/go-fleettools/fleettools/pull/564#issuecomment-7631556291:
	// the --tags path sees the tagged import, and the untagged run documents
	// its limit.
	deps, err := goList(context.Background(), dir, ".", "r3tag")
	if err != nil {
		t.Fatal(err)
	}
	if len(denyHits(deps, []string{"regexp"})) == 0 {
		t.Errorf("with tags r3tag, --deny regexp sees %d deps and no hit", len(deps))
	}
	plain, err := goList(context.Background(), dir, ".")
	if err != nil {
		t.Fatal(err)
	}
	if len(denyHits(plain, []string{"regexp"})) != 0 {
		t.Errorf("the untagged run saw the tagged import")
	}
	if !strings.Contains(longHelp, "--tags") {
		t.Errorf("help does not document --tags")
	}
}

// Two import paths that differ only in case are distinct to Go; the baseline
// written for such a binary is then refused on read.
func TestR3WrittenBaselineWithCaseDistinctPackagesIsReadable(t *testing.T) {
	p := filepath.Join(t.TempDir(), "b.json")
	b := newBaseline([]Row{{Pkg: "example.com/x/Foo", Allocs: 1}, {Pkg: "example.com/x/foo", Allocs: 2}}, Row{Allocs: 3})
	if err := writeBaseline(p, b); err != nil {
		t.Fatal(err)
	}
	if _, err := readBaseline(p); err != nil {
		t.Errorf("the tool cannot read the baseline it wrote: %v", err)
	}
}

// ---- bombs: each asserts a refusal, in a child under GOMEMLIMIT and RLIMIT_AS ----

func TestR3BombHelper(t *testing.T) {
	if os.Getenv("R3_HELPER") != "bomb" {
		t.Skip("helper")
	}
	// ulimit -v, set by the process on itself and inherited by its children.
	// Not under the race detector: its shadow memory cannot fit in an
	// RLIMIT_AS (CI runs `go test -race`); GOMEMLIMIT still applies there.
	if raceOn {
		t.Logf("RLIMIT_AS=unset (race detector) GOMEMLIMIT=%s", os.Getenv("GOMEMLIMIT"))
	} else {
		lim := syscall.Rlimit{Cur: 2 << 30, Max: 2 << 30}
		if err := syscall.Setrlimit(syscall.RLIMIT_AS, &lim); err != nil {
			t.Fatal(err)
		}
		var got syscall.Rlimit
		if err := syscall.Getrlimit(syscall.RLIMIT_AS, &got); err != nil || got.Cur != 2<<30 {
			t.Fatalf("RLIMIT_AS not set: %v %+v", err, got)
		}
		t.Logf("RLIMIT_AS=%d GOMEMLIMIT=%s", got.Cur, os.Getenv("GOMEMLIMIT"))
	}
	dir := t.TempDir()

	refusedBaseline := func(name, want string, make func(f *os.File) error) {
		p := filepath.Join(dir, name)
		f, err := os.Create(p)
		if err != nil {
			t.Fatal(err)
		}
		if err := make(f); err != nil {
			t.Fatal(err)
		}
		f.Close()
		start := time.Now()
		_, err = readBaseline(p)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: want a refusal holding %q, got %v", name, want, err)
		}
		if d := time.Since(start); d > 10*time.Second {
			t.Errorf("%s: took %v", name, d)
		}
		os.Remove(p)
	}
	refusedBaseline("sparse-16GiB", "larger than", func(f *os.File) error { return f.Truncate(16 << 30) })
	refusedBaseline("brackets-64MiB", "larger than", func(f *os.File) error {
		_, err := f.Write(bytes.Repeat([]byte("["), 64<<20))
		return err
	})
	refusedBaseline("nest-under-cap", "not one valid JSON", func(f *os.File) error {
		_, err := f.WriteString(strings.Repeat(`{"a":`, 150000) + "1" + strings.Repeat("}", 150000))
		return err
	})
	refusedBaseline("one-key-short-of-cap", "not one valid JSON", func(f *os.File) error {
		_, err := f.WriteString(`{"packages":{"` + strings.Repeat("a", maxBaseline-20) + `":1}`)
		return err
	})
	// Many keys just under the cap: bounded work, an answer either way.
	refusedBaseline("dup-at-the-end", "duplicate key", func(f *os.File) error {
		var sb strings.Builder
		sb.WriteString(`{"total_allocs":1,"packages":{`)
		for i := 0; sb.Len() < maxBaseline-64; i++ {
			sb.WriteString(`"p` + strconv.Itoa(i) + `":1,`)
		}
		sb.WriteString(`"p0":2}}`)
		_, err := f.WriteString(sb.String())
		return err
	})

	refusedRun := func(name, want, body string, timeout time.Duration) {
		start := time.Now()
		_, err := once(context.Background(), script(t, body), nil, timeout)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: want a refusal holding %q, got %v", name, want, err)
		}
		if d := time.Since(start); d > timeout+10*time.Second {
			t.Errorf("%s: took %v", name, d)
		}
	}
	refusedRun("endless-stderr", "did not finish", "yes >&2", 3*time.Second)
	refusedRun("endless-stdout", "did not finish", "yes", 3*time.Second)
	refusedRun("stderr-1GiB", "unreadable stderr", "echo '"+fooLine+"' >&2\nyes | head -c 1073741824 >&2", 2*time.Minute)
	refusedRun("one-line-64MiB", "unreadable stderr", "head -c 67108864 /dev/zero | tr '\\0' 'a' >&2", 2*time.Minute)
	refusedRun("20001-init-lines", "inittrace lines", `i=0
while [ $i -lt 20001 ]; do echo "init p$i @0 ms, 0 ms clock, 0 bytes, 0 allocs" >&2; i=$((i+1)); done`, 2*time.Minute)
	refusedRun("count-overflow", "out of range", `echo "init p @0 ms, 0 ms clock, 0 bytes, 18446744073709551615 allocs" >&2`, time.Minute)
	refusedRun("fork-and-hang", "did not finish", `for i in 1 2 3 4 5 6 7 8; do sleep 60 & done
wait`, 2*time.Second)
}

func TestR3BombsAreRefusedUnderLimits(t *testing.T) {
	h := exec.Command(os.Args[0], "-test.run=^TestR3BombHelper$", "-test.v")
	h.Env = append(os.Environ(), "R3_HELPER=bomb", "GOMEMLIMIT=128MiB")
	out, err := h.CombinedOutput()
	t.Logf("%s", out)
	if err != nil {
		t.Errorf("bomb helper: %v", err)
	}
	marker := "RLIMIT_AS=2147483648 GOMEMLIMIT=128MiB"
	if raceOn {
		marker = "RLIMIT_AS=unset (race detector) GOMEMLIMIT=128MiB"
	}
	if !bytes.Contains(out, []byte(marker)) || !bytes.Contains(out, []byte("--- PASS: TestR3BombHelper")) {
		t.Errorf("the helper did not run under the limits, or did not pass")
	}
}
