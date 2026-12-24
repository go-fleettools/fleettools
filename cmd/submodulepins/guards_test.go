package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-fleettools/fleettools/internal/ghclient"
)

// The tests in this file pin guards that a mutation sweep of #632 could delete
// with the rest of the suite still green: each asserts the answer the guard
// produces, not only that some answer came back.

func TestRelativeURLNeedsAnOrigin(t *testing.T) {
	// path.Join("", "./o/r") is "o/r": without the guard a relative url would
	// resolve to a repository of its own spelling.
	if s, ok, err := repoOf("./o/r", ""); err == nil || ok || !strings.Contains(err.Error(), "no origin") {
		t.Errorf("repoOf(./o/r, \"\") = %q %v %v, want a \"no origin\" error", s, ok, err)
	}
}

func TestReadCappedRefusesADirectory(t *testing.T) {
	// Open succeeds on a directory; the read fails, and must not read as empty.
	if b, err := readCapped(t.TempDir()); err == nil {
		t.Errorf("reading a directory = %q, nil; want an error", b)
	}
}

func TestConfigDirReportsAnUnreadableGitFile(t *testing.T) {
	d := t.TempDir()
	os.WriteFile(filepath.Join(d, ".git"), make([]byte, maxLocal+1), 0o644)
	if _, err := configDir(d); err == nil || !strings.Contains(err.Error(), ".git is over") {
		t.Errorf("configDir with an oversized .git file: %v, want the size refusal", err)
	}
}

func TestOriginSlugReportsTheResolutionError(t *testing.T) {
	root := t.TempDir()
	clone(t, root, "c", "./o/r", subText)
	if _, err := originSlug(filepath.Join(root, "c")); err == nil || !strings.Contains(err.Error(), "cannot be resolved") {
		t.Errorf("originSlug with a relative origin: %v, want the resolution error, not \"not GitHub\"", err)
	}
}

func TestMentionsWithoutGitmodules(t *testing.T) {
	if got, err := mentions(t.TempDir(), "tannevaled/hextra"); got || err != nil {
		t.Errorf("a directory with neither go.mod nor .gitmodules: %v %v, want false, nil", got, err)
	}
	d := t.TempDir()
	os.Mkdir(filepath.Join(d, ".gitmodules"), 0o755)
	if got, err := mentions(d, "tannevaled/hextra"); got || err == nil {
		t.Errorf("an unreadable .gitmodules: %v %v, want an error (UNREAD)", got, err)
	}
}

func TestNonBase64FileGivesItsReason(t *testing.T) {
	// Decoding "" succeeds: without the encoding check the file reads as empty
	// and the candidate is reported as holding no pin.
	for _, f := range []string{".gitmodules", "go.mod"} {
		rd := readerFor(t, map[string]route{"/repos/o/r": {200, metaJSON}, "/repos/o/r/contents/" + f: {200, `{"type":"file","encoding":"none","content":""}`}})
		if ps, why, err := rd.inspect("o/r", "tannevaled/hextra"); err != nil || len(ps) != 0 || !strings.Contains(why, "is not readable") {
			t.Errorf("%s with encoding none: %+v %q %v, want the encoding reason", f, ps, why, err)
		}
	}
}

func TestSameHostPathRefusals(t *testing.T) {
	rd := readerFor(t, nil)
	base := rd.c.Base
	if p, ok := rd.sameHostPath(base + "/repos/o/r"); !ok || p != "repos/o/r" {
		t.Errorf("an API repository path: %q %v", p, ok)
	}
	if p, ok := rd.sameHostPath(base + "/user/keys"); ok {
		t.Errorf("a same-host path that is not a repository is followed: %q", p)
	}
	bad := &reader{c: ghclient.New("secret", 0), tags: map[string]string{}}
	bad.c.Base = "://no-scheme"
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Errorf("an unparsable base panics: %v", r)
			}
		}()
		if p, ok := bad.sameHostPath("http://x/repos/o/r"); ok {
			t.Errorf("an unparsable base follows %q", p)
		}
	}()
}

func TestUnusableRepositoryMetadata(t *testing.T) {
	for name, meta := range map[string]string{
		"name":   `{"full_name":"o/../x","default_branch":"main"}`,
		"branch": `{"full_name":"o/r","default_branch":"ma in"}`,
	} {
		rd := readerFor(t, map[string]route{"/repos/o/r": {200, meta}})
		if ps, why, err := rd.inspect("o/r", "tannevaled/hextra"); err != nil || len(ps) != 0 || !strings.Contains(why, "not usable") {
			t.Errorf("hostile %s in metadata: %+v %q %v, want \"not usable\"", name, ps, why, err)
		}
	}
}
