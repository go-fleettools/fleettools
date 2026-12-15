//go:build unix

package main

import (
	"os"
	"syscall"
)

// linkCount is the number of hard links to the file fi describes (1 when the
// platform does not say).
var linkCount = func(fi os.FileInfo) uint64 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Nlink) //nolint:unconvert // the field's type differs per platform
	}
	return 1
}
