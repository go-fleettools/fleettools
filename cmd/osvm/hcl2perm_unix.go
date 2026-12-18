//go:build unix

package main

import (
	"fmt"
	"os"
	"syscall"
)

// euid is a test seam. The owner is also compared with the real os.Geteuid()
// below, so that a stubbed euid can never weaken the production rule.
var euid = os.Geteuid

// checkSecretFile refuses a secrets file that group or others can access, or
// that another user owns, as ssh does for a private key.
func checkSecretFile(path string, fi os.FileInfo) error {
	if m := fi.Mode().Perm(); m&0o077 != 0 {
		return fmt.Errorf("%s: permissions %04o are too open: run chmod 600 on it", path, m)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != euid() {
		return fmt.Errorf("%s: owned by uid %d, not by you (uid %d)", path, st.Uid, euid())
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Geteuid() {
		return fmt.Errorf("%s: owned by uid %d, not by you (uid %d)", path, st.Uid, os.Geteuid())
	}
	return nil
}
