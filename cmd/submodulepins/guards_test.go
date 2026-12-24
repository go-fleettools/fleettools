package main

import (
	"fmt"
	"net/http"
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
	// The error is not printed: without the guard it would quote 4 MiB of NULs,
	// and a failure buried in that output is one a reader cannot see.
	if _, err := configDir(d); err == nil || !strings.Contains(err.Error(), ".git is over") {
		t.Error("configDir with an oversized .git file did not give the size refusal")
	}
}

func TestReadCappedRefusesAnOversizedFile(t *testing.T) {
	f := filepath.Join(t.TempDir(), "big")
	os.WriteFile(f, make([]byte, maxLocal+1), 0o644)
	b, err := readCapped(f)
	if err == nil || !strings.Contains(err.Error(), "big is over") {
		t.Errorf("a file of maxLocal+1 bytes was read (%d bytes), not refused", len(b))
	}
}

func TestRedirectHopsAreBounded(t *testing.T) {
	// The chain ends after maxHops+2 hops, so without the bound the hop count
	// shows up as a wrong answer, not as a hang.
	var hits int
	rd := serve(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/o/loop":
			if hits++; hits > maxHops+2 {
				fmt.Fprint(w, `{"full_name":"o/loop","default_branch":"main"}`)
				return
			}
			w.Header().Set("Location", "http://"+r.Host+"/repos/o/loop")
			w.WriteHeader(301)
		default:
			w.WriteHeader(404)
		}
	})
	if _, why, err := rd.inspect("o/loop", "tannevaled/hextra"); err != nil || !strings.Contains(why, "redirects more than") || hits > maxHops+1 {
		t.Errorf("%d hits, why %q, err %v; want the bound after %d hops", hits, why, err, maxHops)
	}
}

func TestTagPagesEndAtTheBound(t *testing.T) {
	// The list ends after maxTagPages+2 full pages, so without the bound the
	// count shows up as a wrong answer (a partial map accepted), not a hang.
	var pages int
	rd := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if pages++; pages > maxTagPages+2 {
			fmt.Fprint(w, "[]")
			return
		}
		var b strings.Builder
		b.WriteString("[")
		for i := 0; i < 100; i++ {
			if i > 0 {
				b.WriteString(",")
			}
			fmt.Fprintf(&b, `{"name":"t%d","commit":{"sha":"%040d"}}`, i, pages*1000+i)
		}
		b.WriteString("]")
		fmt.Fprint(w, b.String())
	})
	if err := rd.tagMap("u/s"); err == nil || !strings.Contains(err.Error(), "more than") || pages > maxTagPages {
		t.Errorf("err %v after %d pages; want the refusal at %d", err, pages, maxTagPages)
	}
}

func TestRedirectTargetDenied(t *testing.T) {
	rd := serve(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/o/old":
			w.Header().Set("Location", "http://"+r.Host+"/repos/o/denied")
			w.WriteHeader(301)
		case "/repos/o/denied":
			w.WriteHeader(401)
		default:
			w.WriteHeader(404)
		}
	})
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("a denied redirect target panics instead of returning its error: %v", r)
		}
	}()
	if ps, why, err := rd.inspect("o/old", "tannevaled/hextra"); err == nil {
		t.Errorf("a denied redirect target must be an error (the run stops), got %+v %q", ps, why)
	}
}

func TestUnusableGitlinkSha(t *testing.T) {
	for name, sha := range map[string]string{"empty": "", "spaced": "abc def"} {
		rd := readerFor(t, map[string]route{
			"/repos/o/r":                      {200, metaJSON},
			"/repos/o/r/contents/.gitmodules": {200, fileBody(subText)},
			"/repos/o/r/contents/th":          {200, fmt.Sprintf(`{"type":"submodule","sha":%q}`, sha)},
		})
		if ps, why, err := rd.inspect("o/r", "tannevaled/hextra"); err != nil || len(ps) != 0 || !strings.Contains(why, "not usable") {
			t.Errorf("%s gitlink sha: %+v %q %v, want \"not usable\"", name, ps, why, err)
		}
	}
}

func TestReleaseBeatsAHigherPrerelease(t *testing.T) {
	// semver.Compare alone would rank v1.1.0-rc1 above v1.0.0.
	if !betterTag("v1.0.0", "v1.1.0-rc1") || betterTag("v1.1.0-rc1", "v1.0.0") {
		t.Error("a release must beat a prerelease of a higher version on the same commit")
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

// noPanic runs f and turns a panic into a short test failure: a deleted error
// guard dereferences a nil result, and a crash is not an assertion.
func noPanic(t *testing.T, what string, f func()) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("%s panics instead of returning its error: %v", what, r)
		}
	}()
	f()
}

func TestUnparsableURLIsAnError(t *testing.T) {
	noPanic(t, "an unparsable url", func() {
		if s, ok, err := repoOf("https://github.com/%zz/r", ""); err == nil || ok || !strings.Contains(err.Error(), "invalid URL escape") {
			t.Errorf("repoOf(unparsable) = %q %v %v, want the parse error", s, ok, err)
		}
	})
}

func TestURLWithoutAColonIsNotGitHub(t *testing.T) {
	noPanic(t, "a url with no colon", func() {
		if s, ok, err := repoOf("o/r", ""); s != "" || ok || err != nil {
			t.Errorf("repoOf(o/r) = %q %v %v, want \"\" false nil", s, ok, err)
		}
	})
}

func TestConfigDirWithoutGit(t *testing.T) {
	noPanic(t, "configDir of a directory with no .git", func() {
		if d, err := configDir(t.TempDir()); !os.IsNotExist(err) {
			t.Errorf("configDir(no .git) = %q %v, want a not-exist error", d, err)
		}
	})
}

func TestOriginSlugWithoutOrigin(t *testing.T) {
	d := t.TempDir()
	os.MkdirAll(filepath.Join(d, ".git"), 0o755)
	os.WriteFile(filepath.Join(d, ".git", "config"), []byte("[core]\n\tbare = false\n"), 0o644)
	noPanic(t, "originSlug of a config with no origin", func() {
		if s, err := originSlug(d); err == nil || err.Error() != "no origin remote" {
			t.Errorf("originSlug(no origin) = %q %v, want \"no origin remote\"", s, err)
		}
	})
}

func TestParseGoModError(t *testing.T) {
	noPanic(t, "parseGoMod of a broken go.mod", func() {
		if ps, err := parseGoMod("module\nrequire (\n", "tannevaled/hextra"); err == nil || ps != nil {
			t.Errorf("parseGoMod(broken) = %+v %v, want nil and an error", ps, err)
		}
	})
}

// failingTransport fails every request, as a dropped connection does.
type failingTransport struct{}

func (failingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, fmt.Errorf("connection dropped")
}

func TestTransportErrorsAreReturned(t *testing.T) {
	rd := readerFor(t, nil)
	rd.c.HTTP = &http.Client{Transport: failingTransport{}}
	noPanic(t, "file", func() {
		if _, st, err := rd.file("o/r", ".gitmodules", "main"); err == nil || st != 0 || !strings.Contains(err.Error(), "connection dropped") {
			t.Errorf("file over a failing transport: status %d err %v, want the transport error", st, err)
		}
	})
	noPanic(t, "inspect", func() {
		if ps, why, err := rd.inspect("o/r", "tannevaled/hextra"); err == nil || why != "" || ps != nil || !strings.Contains(err.Error(), "connection dropped") {
			t.Errorf("inspect over a failing transport: %+v %q %v, want the transport error", ps, why, err)
		}
	})
	noPanic(t, "tagMap", func() {
		if err := rd.tagMap("u/s"); err == nil || !strings.Contains(err.Error(), "connection dropped") {
			t.Errorf("tagMap over a failing transport: %v, want the transport error", err)
		}
	})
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
