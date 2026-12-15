//go:build !unix

package main

import "os"

// linkCount reports 1: a hard link is not detected on this platform, so --fix
// replaces the file by rename and a second link keeps the original. The PR body
// states it.
var linkCount = func(fi os.FileInfo) uint64 { return 1 }
