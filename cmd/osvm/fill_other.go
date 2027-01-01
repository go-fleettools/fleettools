//go:build !(linux || darwin || freebsd || netbsd || openbsd || dragonfly)

package main

import "os"

// No such open flags, and no owner to read: the mode check stands alone, and on
// Windows, which reports no private mode, it refuses every value file.
const fillOpenFlags = 0

func ownedBy(os.FileInfo, int) bool { return true }
