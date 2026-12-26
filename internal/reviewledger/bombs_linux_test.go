//go:build linux

package reviewledger

import (
	"os"
	"strconv"
	"syscall"
)

// limitAddressSpace applies RLIMIT_AS (what `ulimit -v` sets) from R6_AS_MB, in
// megabytes, before any test runs. Linux only: see TestBombs.
func init() {
	mb, err := strconv.Atoi(os.Getenv("R6_AS_MB"))
	if err != nil || mb <= 0 {
		return
	}
	lim := uint64(mb) << 20
	if err := syscall.Setrlimit(syscall.RLIMIT_AS, &syscall.Rlimit{Cur: lim, Max: lim}); err != nil {
		panic(err)
	}
}
