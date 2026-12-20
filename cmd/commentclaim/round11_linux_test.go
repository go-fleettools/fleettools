//go:build linux

package main

import (
	"os"
	"strconv"
	"syscall"
	"testing"
)

// R11_AS_MB, when set, caps the address space of the test process (RLIMIT_AS) in
// megabytes before any test runs, so the bomb test of round 11 runs under a hard
// limit as well as the soft one it sets itself.
func init() {
	mb, err := strconv.ParseUint(os.Getenv("R11_AS_MB"), 10, 64)
	if err != nil || mb == 0 {
		return
	}
	lim := syscall.Rlimit{Cur: mb << 20, Max: mb << 20}
	if err := syscall.Setrlimit(syscall.RLIMIT_AS, &lim); err != nil {
		panic("R11_AS_MB: " + err.Error())
	}
}

// The control: with the limit set, a mapping of 100 MiB above it is refused, so a
// green bomb test was run under the limit and not beside it.
func TestR11AddressSpaceLimitHolds(t *testing.T) {
	if os.Getenv("R11_AS_MB") == "" {
		t.Skip("R11_AS_MB is not set")
	}
	mb, _ := strconv.ParseUint(os.Getenv("R11_AS_MB"), 10, 64)
	b, err := syscall.Mmap(-1, 0, int(mb+100)<<20, syscall.PROT_NONE, syscall.MAP_ANON|syscall.MAP_PRIVATE)
	if err == nil {
		_ = syscall.Munmap(b)
		t.Fatalf("a mapping of %d MiB succeeded under a %d MiB limit", mb+100, mb)
	}
}
