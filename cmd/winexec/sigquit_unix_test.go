//go:build unix

package main

import (
	"syscall"
	"testing"
	"time"
)

// `go test -exec` sends SIGQUIT to the wrapper at -timeout+1m: it must be
// handled like an interrupt, so the remote process is killed and the remote
// directory removed. Unhandled, SIGQUIT kills this very test binary.
func TestSigquitKillsAndCleans(t *testing.T) {
	e := newEnv(t, behaviour{hang: true})
	args := []string{
		"--user", e.opts.User, "--identity", e.keyFile, "--known-hosts", e.khFile,
		"--port", "" + itoa(e.opts.Port), "--testdata", e.opts.Testdata, e.bin,
	}

	time.AfterFunc(700*time.Millisecond, func() { _ = syscall.Kill(syscall.Getpid(), syscall.SIGQUIT) })

	code, _, errs := drive(t, args...)
	if code != ExTempFail {
		t.Fatalf("code %d, want %d; stderr %q", code, ExTempFail, errs)
	}

	select {
	case <-e.host.kill:
	default:
		t.Fatal("the remote process was not killed")
	}

	if e.host.present() != 0 {
		t.Fatal("directory left after SIGQUIT")
	}
}
