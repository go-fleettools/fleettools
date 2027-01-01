//go:build linux || darwin || freebsd || netbsd || openbsd || dragonfly

package main

import (
	"os"
	"syscall"
)

// fillOpenFlags refuse a symlink, and do not wait for the writer of a FIFO.
const fillOpenFlags = syscall.O_NOFOLLOW | syscall.O_NONBLOCK

// ownedBy reports whether the file belongs to uid.
func ownedBy(st os.FileInfo, uid int) bool {
	sys, ok := st.Sys().(*syscall.Stat_t)
	return ok && int(sys.Uid) == uid
}
