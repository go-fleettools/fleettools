package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/mod/module"
	"golang.org/x/mod/sumdb/dirhash"
	modzip "golang.org/x/mod/zip"
)

// splitQuoted reads GOFLAGS as cmd/internal/quoted.Split does.
func TestSplitQuotedIsCmdGos(t *testing.T) {
	for _, c := range []struct {
		in   string
		want []string
		err  string
	}{
		{"", nil, ""},
		{"  \t\n ", nil, ""},
		{"-a -b=c", []string{"-a", "-b=c"}, ""},
		{`"-modfile=x y.mod"`, []string{"-modfile=x y.mod"}, ""},
		{`'-modfile=x'`, []string{"-modfile=x"}, ""},
		{"-a\t-b\r\n-c", []string{"-a", "-b", "-c"}, ""},
		{`-a"b c"`, []string{`-a"b`, `c"`}, ""}, // quotes inside a word do not count
		{`""`, []string{""}, ""},
		{`"-a`, nil, "unterminated \" string"},
		{`-x 'y`, nil, "unterminated ' string"},
	} {
		got, err := splitQuoted(c.in)
		if c.err != "" {
			if err == nil || err.Error() != c.err {
				t.Errorf("%q: err %v, want %q", c.in, err, c.err)
			}
			continue
		}
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%q: got %q %v, want %q", c.in, got, err, c.want)
		}
	}
}

// The refusals see the words go sees.
func TestRefusalReadsGOFLAGSAsGoDoes(t *testing.T) {
	mods := []module.Version{{Path: "example.com/m", Version: "v1.0.0"}}
	for _, c := range []struct {
		flags  string
		refuse string // substring of the refusal, "" for none
	}{
		{`"-modfile=/x/x.mod"`, "-modfile"},
		{`'-modfile=/x/x.mod'`, "-modfile"},
		{`-mod=mod "--modfile=/x"`, "-modfile"},
		{`"-insecure"`, "-insecure"},
		{`'--insecure=true'`, "-insecure"},
		{`"-a`, "cannot be parsed"},
		{`-mod=mod 'x`, "cannot be parsed"},
		{`-mod=mod "-trimpath"`, "-trimpath"},
		{`"-tags=insecure modfile"`, "-tags=insecure modfile"},
		// An allow-list: -overlay maps go.sum, and -modfile/-insecure were the
		// first two of an endless deny-list.
		{`-overlay=/x/ov.json`, "-overlay=/x/ov.json"},
		{`--overlay /x/ov.json`, "--overlay"},
		{`"-overlay=/x/ov.json"`, "-overlay"},
		{`-mod=mod ---x`, "---x"},
		{`x`, "GOFLAGS has x"},
		{``, ""},
		{`-mod=mod`, ""},
		{`-mod=readonly --mod=vendor -modcacherw --v -x`, ""},
	} {
		got := refusal(config{sumdb: "sum.golang.org", flags: c.flags}, mods)
		if (c.refuse == "") != (got == "") || !strings.Contains(got, c.refuse) {
			t.Errorf("GOFLAGS=%s: refusal %q, want one containing %q", c.flags, got, c.refuse)
		}
	}
}

// Review 516d, MUST: cmd/go splits GOFLAGS with cmd/internal/quoted
// (base/goflags.go:41). A quoted -modfile passed a strings.Fields refusal, go
// read <modfile>.sum, and the database (404: the module is NOT verifiable) was
// never asked: a false exit 0.
func TestQuotedModfileIsRefusedNotVerified(t *testing.T) {
	m := newRealModule(t)
	db := newDatabase(t, m, false) // never published: the truth is ABSENT
	dbSrv := httptest.NewServer(db.handler)
	defer dbSrv.Close()
	px := m.proxy(t, 0, "", nil)
	realGo(t, db.vkey+" "+dbSrv.URL, px.URL)
	goEnv = readGoEnv // the real refusal path, on go's own reading of GOFLAGS
	side := t.TempDir()
	if err := os.WriteFile(filepath.Join(side, "x.mod"), []byte("module side.invalid\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(side, "x.sum"), m.gosum, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOFLAGS", `"-modfile=`+filepath.Join(side, "x.mod")+`"`)
	code, out, errs := drive("--deadline", "20s", "--interval", "15s", realPath+"@"+realVer)
	if code != 2 || !strings.Contains(errs, "-modfile") {
		t.Fatalf("want a refusal (2) naming -modfile, got code %d out %q err %q", code, out, errs)
	}
}

// Review 516d probe: the real go puts "requires go >=" in the JSON Error, so
// the run ends at once instead of retrying to the deadline.
func TestRealRequiresGoIsPermanent(t *testing.T) {
	goMod := []byte("module " + realPath + "\n\ngo 1.99.0\n")
	files := []modzip.File{memFile{"go.mod", goMod}, memFile{"m.go", []byte("package m\n")}}
	var zb bytes.Buffer
	if err := modzip.Create(&zb, module.Version{Path: realPath, Version: realVer}, files); err != nil {
		t.Fatal(err)
	}
	zf := filepath.Join(t.TempDir(), "m.zip")
	if err := os.WriteFile(zf, zb.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	zh, _ := dirhash.HashZip(zf, dirhash.Hash1)
	mh, _ := dirhash.Hash1([]string{"go.mod"}, func(string) (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(goMod)), nil })
	m := &realModule{goMod: goMod, zip: zb.Bytes(), gosum: []byte(fmt.Sprintf("%s %s %s\n%s %s/go.mod %s\n", realPath, realVer, zh, realPath, realVer, mh))}
	db := newDatabase(t, m, true)
	dbSrv := httptest.NewServer(db.handler)
	defer dbSrv.Close()
	px := m.proxy(t, 0, "", nil)
	realGo(t, db.vkey+" "+dbSrv.URL, px.URL)
	var slept time.Duration
	old := sleep
	sleep = func(d time.Duration) { slept += d; old(0) }
	t.Cleanup(func() { sleep = old })
	code, out, errs := drive("--deadline", "60s", "--interval", "15s", realPath+"@"+realVer)
	if code != 2 || slept != 0 || !strings.Contains(errs, "requires go >=") {
		t.Fatalf("code %d slept %s out %q err %q", code, slept, out, errs)
	}
}

// Review 516d: a sumdb checksum mismatch (go's "SECURITY ERROR") is a verdict:
// the run ends at once, with a status of its own (3) and a clear message.
func TestSecurityErrorEndsTheRunAtOnce(t *testing.T) {
	msg := mod + "@v1.0.0: verifying go.mod: checksum mismatch\n\tdownloaded: h1:x=\n\tsumwait.test: h1:y=\n\nSECURITY ERROR\nThis download does NOT match the one reported by the checksum server."
	mv := module.Version{Path: mod, Version: "v1.0.0"}
	_, _, fatal := classify(mv, []byte(dlJSON(mod+"@v1.0.0", map[string]string{"Error": msg})), nil, errors.New("exit status 1"))
	if !strings.HasPrefix(fatal, securityMarker) {
		t.Fatalf("a SECURITY ERROR is not fatal: %q", fatal)
	}
	slept, calls := rig(t, cfgOK(), errOut(mod+"@v1.0.0", msg))
	code, _, errs := drive("--deadline", "30m", mod+"@v1.0.0")
	if code != statusMismatch || *slept != 0 || len(calls()) != 1 || !strings.Contains(errs, "SECURITY ERROR") || !strings.Contains(errs, "disagree") {
		t.Fatalf("code %d slept %s calls %d err %q", code, *slept, len(calls()), errs)
	}
}

// Review 516d: the go call runs in its own process group (proc_unix.go), so a
// terminal ^C never reaches it. On SIGINT sumwait kills that group and waits for
// it BEFORE removing the run directory: nothing may write under a removed run
// directory after sumwait's exit.
func TestSignalKillsTheGoCallBeforeRemovingTheRunDir(t *testing.T) {
	if os.Getenv("SUMWAIT_SIGNAL_CHILD") != "" {
		// Child: a real sumwait run whose go sleeps 3s, then writes in its cache.
		rig(t, cfgOK())
		dir := os.Getenv("SUMWAIT_SIGNAL_BASE")
		cacheDir = func() (string, error) { return dir, nil }
		os.Setenv("SUMWAIT_FAKEGO", "")
		goEnv = func() (config, error) {
			return config{sumdb: "sum.golang.org", goroot: os.Getenv("SUMWAIT_SIGNAL_ROOT")}, nil
		}
		drive(mod + "@v1.0.0")
		return
	}
	if runtime.GOOS == "windows" {
		t.Skip("no SIGINT to a process on windows")
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "go-started")
	script := "#!/bin/sh\necho $$ > " + marker + "\nsleep 3\nmkdir -p \"$GOMODCACHE/cache/download\"\necho late > \"$GOMODCACHE/cache/download/written-after-exit\"\n"
	if err := os.WriteFile(filepath.Join(root, "bin", "go"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	base := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	c := exec.Command(exe, "-test.run", "^TestSignalKillsTheGoCallBeforeRemovingTheRunDir$")
	c.Env = append(os.Environ(), "SUMWAIT_SIGNAL_CHILD=1", "SUMWAIT_SIGNAL_BASE="+base, "SUMWAIT_SIGNAL_ROOT="+root)
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		if time.Now().After(deadline) {
			c.Process.Kill()
			c.Wait()
			t.Fatal("the go call never started")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := c.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	werr := c.Wait()
	var ee *exec.ExitError
	if !errors.As(werr, &ee) || ee.ExitCode() != 130 {
		t.Fatalf("sumwait exited %v, want status 130", werr)
	}
	time.Sleep(4 * time.Second) // longer than the fake go's sleep
	var left []string
	filepath.WalkDir(filepath.Join(base, "sumwait"), func(p string, d os.DirEntry, err error) error {
		if err == nil && (strings.HasSuffix(p, "written-after-exit") || strings.Contains(p, "run-")) {
			left = append(left, p)
		}
		return nil
	})
	if len(left) > 0 {
		t.Fatalf("something outlived sumwait's exit under the run directory: %v", left)
	}
}
