package main

import (
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func exeSuffix() string {
	if runtime.GOOS == "windows" {
		return ".exe"
	}
	return ""
}

// The go binary of every round is <GOROOT>/bin/go of the toolchain the user's
// environment selects, whatever goCmd (the PATH go) is: no reliance on PATH.
func TestRoundsRunTheResolvedGOROOTBinary(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink to the test binary")
	}
	cfg := cfgOK()
	_, calls := rig(t, cfg, verifiedOut(mod+"@v1.0.0"))
	exe := goCmd
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(exe, filepath.Join(root, "bin", "go")); err != nil {
		t.Fatal(err)
	}
	goCmd = filepath.Join(t.TempDir(), "no-such-go") // the PATH go must not be used
	cfg.goroot = root
	goEnv = func() (config, error) { return cfg, nil }
	if code, out, errs := drive(mod + "@v1.0.0"); code != 0 {
		t.Fatalf("code %d out %q err %q", code, out, errs)
	}
	if c := calls(); len(c) != 1 || c[0].Toolchain != "local" {
		t.Fatalf("one call with GOTOOLCHAIN=local expected: %+v", c)
	}
}

// A go line above the toolchain ends the run at once (exit 2), not after the
// whole deadline.
func TestRequiresGoIsPermanent(t *testing.T) {
	msg := mod + "@v1.0.0: " + mod + "@v1.0.0 requires go >= 1.27.4 (running go 1.27.3; GOTOOLCHAIN=local)"
	slept, calls := rig(t, cfgOK(), errOut(mod+"@v1.0.0", msg))
	code, _, errs := drive(mod + "@v1.0.0")
	if code != 2 || *slept != 0 || len(calls()) != 1 || !strings.Contains(errs, "requires go >= 1.27.4") {
		t.Fatalf("code %d slept %s calls %d err %q", code, *slept, len(calls()), errs)
	}
}

// Review 516c/516d: the user's effective toolchain (what `go env GOROOT` says
// under their environment, GOTOOLCHAIN switching included) runs the rounds,
// not the go on PATH. Hermetic: the go on PATH is a name that does not exist,
// so only <GOROOT>/bin/go of THIS test's toolchain can answer; the module and
// the signed database are served in process, the caches are temporary, and
// GOTOOLCHAIN=local forbids any toolchain download.
func TestUserToolchainIsHonoured(t *testing.T) {
	root := runtime.GOROOT()
	if _, err := os.Stat(filepath.Join(root, "bin", "go"+exeSuffix())); err != nil {
		t.Skip("no go under GOROOT: ", err)
	}
	m := newRealModule(t)
	db := newDatabase(t, m, true)
	dbSrv := httptest.NewServer(db.handler)
	defer dbSrv.Close()
	px := m.proxy(t, 0, "", nil)
	realGo(t, db.vkey+" "+dbSrv.URL, px.URL)
	t.Setenv("GOTOOLCHAIN", "local")
	t.Setenv("GOMODCACHE", t.TempDir())
	cfg := cfgOK()
	cfg.sumdb = os.Getenv("GOSUMDB")
	cfg.goroot = root
	goEnv = func() (config, error) { return cfg, nil }
	goCmd = filepath.Join(t.TempDir(), "no-such-go")
	code, o, errs := drive("--deadline", "20s", "--interval", "15s", realPath+"@"+realVer)
	if code != 0 || !strings.Contains(o, "verified") {
		t.Fatalf("code %d out %q err %q", code, o, errs)
	}
}

// A `go env` that fails says why: go's own stderr is in the error.
func TestReadGoEnvErrorCarriesStderr(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go command on PATH")
	}
	rig(t, cfgOK())
	goCmd = "go"
	for k, v := range map[string]string{
		"GOENV": "off", "GOTOOLCHAIN": "go9.9.9", "GOPROXY": "off", "GOFLAGS": "",
		"GOPATH": t.TempDir(), "GOMODCACHE": t.TempDir(), "SUMWAIT_FAKEGO": "",
	} {
		t.Setenv(k, v)
	}
	_, err := readGoEnv()
	if err == nil || !strings.Contains(err.Error(), "exit status 1: ") || !strings.Contains(err.Error(), "go9.9.9") {
		t.Fatalf("want go's stderr naming the toolchain, got %v", err)
	}
}

// Dead runs' directories are swept at start; live-looking and foreign ones stay.
func TestStaleRunDirectoriesAreSwept(t *testing.T) {
	rig(t, cfgOK())
	base := t.TempDir()
	mk := func(name string, age time.Duration) string {
		p := filepath.Join(base, "sumwait", name)
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}
		at := time.Now().Add(-age)
		if err := os.Chtimes(p, at, at); err != nil {
			t.Fatal(err)
		}
		return p
	}
	now = time.Now
	old := mk("run-old", staleAfter+time.Minute)
	young := mk("run-young", staleAfter-time.Hour)
	foreign := mk("other-old", staleAfter+time.Minute)
	file := filepath.Join(base, "sumwait", "run-file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-staleAfter - time.Minute)
	os.Chtimes(file, at, at)
	cacheDir = func() (string, error) { return base, nil }
	r, err := newRunner(cfgOK(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer r.close()
	for p, want := range map[string]bool{old: false, young: true, foreign: true, file: true} {
		if _, err := os.Stat(p); (err == nil) != want {
			t.Errorf("%s exists=%v, want %v", p, err == nil, want)
		}
	}
}

// A signal removes the run directory and exits 130; no signal, no exit.
func TestSignalCleansTheRunDirectoryAndExits130(t *testing.T) {
	rig(t, cfgOK())
	r, err := newRunner(cfgOK(), "")
	if err != nil {
		t.Fatal(err)
	}
	code := make(chan int, 1)
	old := exit
	exit = func(c int) { code <- c }
	defer func() { exit = old }()
	sig := make(chan os.Signal, 1)
	stop := make(chan struct{})
	cancelled := make(chan struct{})
	r.cleanOnSignal(sig, stop, func() { close(cancelled) })
	select {
	case c := <-code:
		t.Fatalf("exit %d without a signal", c)
	case <-time.After(50 * time.Millisecond):
	}
	sig <- os.Interrupt
	select {
	case c := <-code:
		if c != 130 {
			t.Fatalf("exit %d", c)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no exit after the signal")
	}
	select {
	case <-cancelled:
	default:
		t.Fatal("the run's context was not cancelled (the go call would live on)")
	}
	if !r.interrupted.Load() {
		t.Fatal("the runner does not know it was interrupted")
	}
	if _, err := os.Stat(r.dir); err == nil {
		t.Fatal("the run directory survived the signal")
	}
	// A watch that is stopped never exits.
	r2, err := newRunner(cfgOK(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer r2.close()
	stop2 := make(chan struct{})
	sig2 := make(chan os.Signal, 1)
	r2.cleanOnSignal(sig2, stop2, func() { t.Error("a stopped watch cancelled the run") })
	close(stop2)
	time.Sleep(20 * time.Millisecond)
	sig2 <- os.Interrupt
	select {
	case c := <-code:
		t.Fatalf("a stopped watch exited %d", c)
	case <-time.After(100 * time.Millisecond):
	}
	if _, err := os.Stat(r2.dir); err != nil {
		t.Fatal("a stopped watch removed the directory")
	}
}
