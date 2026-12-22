//go:build unix

package privpath

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// F5a. The resolver opens `<dir>/go.mod` and `<dir>/.git` for every directory a
// path in UNTRUSTED text names (clone.go:59, 108). A FIFO there blocks os.Open
// for ever: the bound is on the bytes read, not on the open.
func TestSec562FSCloneDoesNotBlockOnAFIFO(t *testing.T) {
	for _, name := range []string{"go.mod", ".git"} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			dir := filepath.Join(home, "clone")
			if err := os.Mkdir(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := syscall.Mkfifo(filepath.Join(dir, name), 0o644); err != nil {
				t.Skipf("no FIFO here: %v", err)
			}
			done := make(chan struct{})
			go func() {
				FSClone()(filepath.Join(dir, "a.go"), home)
				close(done)
			}()
			select {
			case <-done:
			case <-time.After(3 * time.Second):
				t.Errorf("FSClone is still blocked on a FIFO named %s after 3s", name)
			}
		})
	}
}

// F5b. A `.git` FILE is a pointer, and it is followed anywhere: `stop` bounds
// the climb (clone.go:41) but not the gitdir or the commondir (clone.go:113-122).
// A directory planted under the home makes the rewrite publish the origin of
// any other repository on the disk.
func TestSec562GitFilePointerLeavesTheHome(t *testing.T) {
	home := t.TempDir()
	outside := t.TempDir() // NOT under home
	if err := os.WriteFile(filepath.Join(outside, "config"),
		[]byte("[remote \"origin\"]\n\turl = https://git.corp.example/secret/project.git\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, "planted")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".git"), []byte("gitdir: "+outside+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, mod, ok := FSClone()(filepath.Join(dir, "a.go"), home); ok {
		t.Errorf("a .git file pointing outside the home was followed: module %q", mod)
	}
}
