//go:build unix

package main

import (
	"bytes"
	"context"
	"strings"
	"syscall"
	"testing"
)

// TestRunWithoutFileDescriptor: with no descriptor left for the console pipe
// the run is refused, not started.
func TestRunWithoutFileDescriptor(t *testing.T) {
	var lim syscall.Rlimit

	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &lim); err != nil {
		t.Skip(err)
	}

	low := lim
	low.Cur = 3 // stdin, stdout, stderr

	if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &low); err != nil {
		t.Skip(err)
	}

	defer syscall.Setrlimit(syscall.RLIMIT_NOFILE, &lim)

	code, err := Run(context.Background(), opts("qemu"), "kernel", &bytes.Buffer{})
	if code != ExitStopped || err == nil || !strings.HasPrefix(err.Error(), "pipe") {
		t.Fatalf("exit %d, err %v", code, err)
	}
}
