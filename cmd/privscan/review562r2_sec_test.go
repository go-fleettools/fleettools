//go:build unix

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Security re-review of #562 at 3e919d9. Each test FAILS on that head. All
// names are synthetic.

const r2unc = `copied from \\FILESERVER\share\thesis\main.tex` + "\n" +
	"FILESERVER was rebooted twice during the run\n"

// R1, end to end: export exits 0, keeps OUT and writes a marker for a text that
// still names the machine.
func TestSecR2ExportCertifiesATextThatStillNamesTheHost(t *testing.T) {
	machine(t)
	src := write(t, "src.md", r2unc)
	dst := filepath.Join(t.TempDir(), "out.md")
	var out, errOut bytes.Buffer
	code := run([]string{"export", "--no-self", src, dst}, &out, &errOut)
	got, _ := os.ReadFile(dst)
	if code == 0 && strings.Contains(string(got), "FILESERVER") {
		t.Errorf("exit 0 and OUT still names the machine:\n%s", got)
	}
}

// R1, --fix: the same text is answered "N replacement(s)" (status 1), not 2.
func TestSecR2FixAnswersFixedOnATextThatStillNamesTheHost(t *testing.T) {
	machine(t)
	p := write(t, "report.md", r2unc)
	var out, errOut bytes.Buffer
	code := run([]string{"--no-self", "--fix", p}, &out, &errOut)
	got, _ := os.ReadFile(p)
	if code != 2 && strings.Contains(string(got), "FILESERVER") {
		t.Errorf("exit %d and the file still names the machine:\n%s", code, got)
	}
}

// r2home gives the test a home directory and a config dir under it, as on a real
// machine, so that "does the output name the home" can be asked.
func r2home(t *testing.T) (home, cfg string) {
	t.Helper()
	machine(t)
	home = t.TempDir()
	t.Setenv("HOME", home)
	cfg = filepath.Join(home, "Library", "Application Support")
	swapSeam(t, &configDir, func() (string, error) { return cfg, nil })
	return home, cfg
}

// R6. The success line prints the backup through tildeHome (main.go:383); the
// failure line prints the raw OS error (main.go:375), whose path is the config
// dir, i.e. /Users/<account>/…. Output is sometimes a public log (export.go:148).
func TestSecR2BackupFailureDoesNotPrintTheHome(t *testing.T) {
	home, _ := r2home(t)
	p := write(t, "r.md", leaky)
	bak, err := backupPath(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(bak), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bak, []byte("earlier original\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	if code := run([]string{"--no-self", "--fix", p}, &out, &errOut); code != 2 {
		t.Fatalf("control: exit %d, want 2 (backup exists)", code)
	}
	if strings.Contains(out.String()+errOut.String(), home) {
		t.Errorf("the refusal prints the home directory:\n%s", errOut.String())
	}
}

// R6, export: the marker failure prints the raw error too (export.go:262).
func TestSecR2MarkerFailureDoesNotPrintTheHome(t *testing.T) {
	home, cfg := r2home(t)
	// A file where the marker directory must be: MkdirAll fails with its path.
	if err := os.MkdirAll(filepath.Join(cfg, "fleettools"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg, "fleettools", "privscan"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	src := write(t, "src.md", leaky)
	dst := filepath.Join(t.TempDir(), "out.md")
	var out, errOut bytes.Buffer
	if code := run([]string{"export", "--no-self", src, dst}, &out, &errOut); code != 2 {
		t.Fatalf("control: exit %d, want 2 (marker cannot be written)", code)
	}
	if strings.Contains(out.String()+errOut.String(), home) {
		t.Errorf("the refusal prints the home directory:\n%s", errOut.String())
	}
}

// R7. os.MkdirAll(dir, 0o700) (main.go:369) does not tighten a directory that
// exists: on a config dir created 0o755 by another tool, the backup file NAMES
// (the base name of every fixed report) are listable by other local users.
func TestSecR2BackupDirectoryIsPrivateEvenWhenItExisted(t *testing.T) {
	cfg := machine(t)
	dir := filepath.Join(cfg, "fleettools", "privscan", "backups")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := write(t, "r.md", leaky)
	var out, errOut bytes.Buffer
	if code := run([]string{"--no-self", "--fix", p}, &out, &errOut); code != 1 {
		t.Fatalf("control: exit %d: %s", code, errOut.String())
	}
	fi, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		t.Errorf("the backup directory is %v after a fix, readable by others", fi.Mode().Perm())
	}
}

// R8. readBounded (export.go:46-60) opens without Lstat: a FIFO named as FILE
// blocks the command for ever (a hostile work tree, `privscan --fix *.md`).
// clone.go's readSmall refuses non-regular files; this reader does not. The
// deadline is a liveness bound, not a measurement.
func TestSecR2ScanDoesNotBlockOnAFIFO(t *testing.T) {
	machine(t)
	p := filepath.Join(t.TempDir(), "report.md")
	if err := syscall.Mkfifo(p, 0o644); err != nil {
		t.Skip("no FIFO here:", err)
	}
	done := make(chan int, 1)
	go func() {
		var out, errOut bytes.Buffer
		done <- run([]string{"--no-self", "--fix", p}, &out, &errOut)
	}()
	select {
	case code := <-done:
		if code != 2 {
			t.Errorf("exit %d on a FIFO, want 2 (could not answer)", code)
		}
	case <-time.After(20 * time.Second):
		t.Error("privscan blocked on a FIFO for 20 s: no refusal of a non-regular file")
		// Release the blocked reader so the test binary can exit.
		if w, err := os.OpenFile(p, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			w.Close()
		}
		<-done
	}
}
