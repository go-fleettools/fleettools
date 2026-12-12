//go:build !windows

package main

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Round 5 of #564: signals for the whole run, the umask, go list's
// environment, vendored paths, the 3-round floor and the init-exit refusal.

func TestR5SignalCtxCatchesEachStopSignal(t *testing.T) {
	for name, sig := range map[string]syscall.Signal{
		"INT": syscall.SIGINT, "TERM": syscall.SIGTERM, "HUP": syscall.SIGHUP,
	} {
		if signal.Ignored(sig) {
			// A runner under nohup: the tool leaves an ignored signal ignored.
			t.Logf("SIG%s is ignored in this process: skipped", name)
			continue
		}
		ctx, stop := signalCtx(context.Background())
		if err := syscall.Kill(os.Getpid(), sig); err != nil {
			t.Fatal(err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(10 * time.Second):
			t.Errorf("SIG%s did not cancel the context", name)
		}
		stop()
	}
}

// A signal that arrives between two rounds (here: during round 2 of the write)
// stops the run: nothing is written and no temporary file stays.
func TestR5SignalMidRunLeavesNoBaselineNorTempFile(t *testing.T) {
	dir := t.TempDir()
	counter := filepath.Join(t.TempDir(), "n")
	bin := script(t, "n=$(cat "+counter+" 2>/dev/null || echo 0); n=$((n+1)); echo $n > "+counter+"\n"+
		lines(fooLine)+"if [ $n = 2 ]; then kill -INT $PPID; sleep 1; fi")
	base := filepath.Join(dir, "b.json")
	code, out, e := run(t, "check", "--baseline", base, "--write-baseline", bin)
	if code != 2 || !strings.Contains(e, "interrupted") {
		t.Fatalf("exit %d out %q err %q", code, out, e)
	}
	ents, err := os.ReadDir(dir)
	if err != nil || len(ents) != 0 {
		t.Errorf("the directory holds %v (err %v), want nothing", ents, err)
	}
}

func TestR5BaselineHonoursTheUmask(t *testing.T) {
	for _, c := range []struct {
		umask int
		want  os.FileMode
	}{{0o077, 0o600}, {0o022, 0o644}} {
		old := syscall.Umask(c.umask)
		p := filepath.Join(t.TempDir(), "b.json")
		err := writeBaseline(p, baseline{Packages: map[string]uint64{"a": 1}})
		syscall.Umask(old)
		if err != nil {
			t.Fatal(err)
		}
		st, err := os.Stat(p)
		if err != nil || st.Mode().Perm() != c.want {
			t.Errorf("umask %04o: mode %v (err %v), want %v", c.umask, st, err, c.want)
		}
	}
}

func TestR5GoListRunsWithNoAmbientFlagsAndNoProxy(t *testing.T) {
	bindir := t.TempDir()
	seen := filepath.Join(t.TempDir(), "seen")
	if err := os.WriteFile(filepath.Join(bindir, "go"), []byte("#!/bin/sh\necho \"flags=[$GOFLAGS] proxy=[$GOPROXY]\" > "+seen+"\necho example.com/x\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bindir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("GOFLAGS", "-mod=mod")
	t.Setenv("GOPROXY", "https://proxy.example")
	if _, err := goList(context.Background(), t.TempDir(), "example.com/x"); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(seen)
	if err != nil || strings.TrimSpace(string(got)) != "flags=[-trimpath=false] proxy=[off]" {
		t.Errorf("go list saw %q (err %v)", got, err)
	}
}

func TestR5DenyMatchesTheStdVendoredCopy(t *testing.T) {
	for _, c := range []struct {
		pat, pkg string
		want     bool
	}{
		{"golang.org/x/net/...", "vendor/golang.org/x/net/idna", true},
		{"golang.org/x/net/idna", "vendor/golang.org/x/net/idna", true},
		{"vendor/golang.org/x/net/idna", "vendor/golang.org/x/net/idna", true},
		{"golang.org/x/text", "vendor/golang.org/x/net/idna", false},
		{"idna", "vendor/golang.org/x/net/idna", false},
	} {
		if got := matches(c.pat, c.pkg); got != c.want {
			t.Errorf("matches(%q, %q) = %v, want %v", c.pat, c.pkg, got, c.want)
		}
	}
	if hits := denyHits([]string{"vendor/golang.org/x/net/idna"}, []string{"golang.org/x/net/..."}); len(hits) != 1 {
		t.Errorf("denyHits = %v, want one hit", hits)
	}
}

func TestR5CheckNeedsThreeRounds(t *testing.T) {
	bin := script(t, lines(fooLine))
	base := filepath.Join(t.TempDir(), "b.json")
	if err := writeBaseline(base, baseline{TotalAllocs: 9, Packages: map[string]uint64{"foo": 3}}); err != nil {
		t.Fatal(err)
	}
	for _, r := range []string{"1", "2"} {
		if code, _, e := run(t, "check", "--baseline", base, "--rounds", r, bin); code != 2 || !strings.Contains(e, "at least 3 rounds") {
			t.Errorf("--rounds %s: exit %d err %q", r, code, e)
		}
	}
	if code, out, e := run(t, "check", "--baseline", base, "--rounds", "3", bin); code != 0 {
		t.Errorf("--rounds 3: exit %d out %q err %q", code, out, e)
	}
}

func TestR5RefusesATraceWithoutInitMain(t *testing.T) {
	bin := buildInitProg(t, t.TempDir(), 10)
	base := filepath.Join(t.TempDir(), "b.json")
	code, out, e := run(t, "check", "--baseline", base, "--write-baseline", bin, "--", "--help")
	if code != 0 || !strings.Contains(out, "warning") || !strings.Contains(out, `no "init main"`) {
		t.Fatalf("write: exit %d out %q err %q", code, out, e)
	}
	if code, out, e := run(t, "check", "--baseline", base, bin, "--", "--help"); code != 2 || !strings.Contains(e, `no "init main"`) {
		t.Errorf("check: exit %d out %q err %q", code, out, e)
	}
	if code, out, e := run(t, "check", "--baseline", base, "--no-main-init", bin, "--", "--help"); code != 0 || !strings.Contains(out, "initcost: ok") {
		t.Errorf("--no-main-init: exit %d out %q err %q", code, out, e)
	}
	// A script is not a Go binary: nothing to look for.
	fake := script(t, lines(fooLine))
	isGo := func(p string) bool { ok, _ := isGoBinary(p); return ok }
	if isGo(fake) || isGo(filepath.Join(t.TempDir(), "absent")) || !isGo(bin) {
		t.Error("isGoBinary misjudged a script, an absent file or a Go binary")
	}
	if hasMainInit([]Row{{Pkg: "foo"}}) || !hasMainInit([]Row{{Pkg: "foo"}, {Pkg: "main"}}) {
		t.Error("hasMainInit misjudged the rows")
	}
}

func TestR5HelpStatesTheRoundFiveContract(t *testing.T) {
	out := strings.Join(strings.Fields(longHelp), " ")
	for _, want := range []string{"SIGHUP", "SIGQUIT keeps", "SIGKILL", "umask", "GOFLAGS", "GOPROXY=off", "vendor/golang.org/x/net/idna", "--no-main-init", "at least 3 rounds"} {
		if !strings.Contains(out, want) {
			t.Errorf("help lacks %q", want)
		}
	}
}

// An unwritable directory is reported as what it is, not as a failure of a
// write to a file that was never opened.
func TestR5WriteBaselineReportsTheOpenError(t *testing.T) {
	err := writeBaseline(filepath.Join(t.TempDir(), "absent", "b.json"), baseline{})
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("error %v, want not-exist from the open", err)
	}
}
