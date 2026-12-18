//go:build unix

package main

import (
	"io/fs"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

// fakeInfo is a FileInfo whose owner a test chooses (a test cannot chown a
// file to another user).
type fakeInfo struct {
	mode fs.FileMode
	uid  uint32
}

func (fakeInfo) Name() string        { return "secrets.hcl2" }
func (fakeInfo) Size() int64         { return 0 }
func (f fakeInfo) Mode() fs.FileMode { return f.mode }
func (fakeInfo) ModTime() time.Time  { return time.Time{} }
func (fakeInfo) IsDir() bool         { return false }
func (f fakeInfo) Sys() any          { return &syscall.Stat_t{Uid: f.uid} }

// Each owner comparison is forced alone: the real euid and the stubbed one
// differ, and the file belongs to one of them.
func TestSecretsOwnedByAnotherUserRefused(t *testing.T) {
	me := uint32(os.Geteuid())
	old := euid
	t.Cleanup(func() { euid = old })

	euid = func() int { return int(me) }
	if err := checkSecretFile("p", fakeInfo{0o600, me}); err != nil {
		t.Fatalf("own 0600 file refused: %v", err)
	}
	for name, c := range map[string]struct {
		stub int
		uid  uint32
	}{
		"other owner":          {int(me), me + 1},
		"stub differs":         {int(me) + 1, me},
		"real euid differs":    {int(me) + 1, me + 1},
		"both differ, another": {int(me) + 2, me + 1},
	} {
		euid = func() int { return c.stub }
		err := checkSecretFile("p", fakeInfo{0o600, c.uid})
		if err == nil || !strings.Contains(err.Error(), "not by you") {
			t.Fatalf("%s: file of another owner accepted: %v", name, err)
		}
	}
}
