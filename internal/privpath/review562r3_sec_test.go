package privpath

import (
	"os"
	"path/filepath"
	"testing"
)

// Security review r3 of #562 at d4b74a6. Synthetic names.

// S4. privateHost guards the origin remote only: the same private host in a
// go.mod module line is returned as the "public module path" and written into
// the text.
func TestSecR3GoModPrivateHostIsNotPublic(t *testing.T) {
	for _, mod := range []string{"alicia-nas.local/git/thesis", "192.168.1.10/alicia/thesis", "fileserver/alicia/thesis"} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module "+mod+"\n\ngo 1.27\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		_, got, ok, _ := inspectDir(dir, filepath.Dir(dir))
		viaRemote := remoteModule("[remote \"origin\"]\n\turl = https://" + mod + ".git\n")
		t.Logf("go.mod %q -> %q ok=%v; the same as a remote -> %q", mod, got, ok, viaRemote)
		if ok && got != "" {
			t.Errorf("go.mod module %q on a private host is taken as public (as a remote it gives %q)", mod, viaRemote)
		}
	}
}
