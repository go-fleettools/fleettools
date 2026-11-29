package fleet

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// realCacheDir is the production default, captured before any test replaces it.
var realCacheDir = cacheDir

// The default cache directory is under os.UserCacheDir, and a machine with no
// home has none: that is an error, never an empty path.
func TestTheDefaultCacheDirIsRefusedWithoutAHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", "")
	t.Setenv("LocalAppData", home)
	d, err := realCacheDir()
	if err != nil || !strings.HasSuffix(filepath.ToSlash(d), "fleettools/stalecheck") {
		t.Fatalf("with a home: %q, %v", d, err)
	}
	if runtime.GOOS == "windows" || runtime.GOOS == "plan9" {
		return
	}
	t.Setenv("HOME", "")
	t.Setenv("XDG_CACHE_HOME", "")
	if d, err := realCacheDir(); err == nil {
		t.Errorf("no home gave %q and no error", d)
	}
}

// No cache directory means no cache path, and the answer still comes.
func TestNoCacheDirectoryMeansNoPathButStillAnswers(t *testing.T) {
	isolate(t)
	cacheDir = func() (string, error) { return "", os.ErrNotExist }
	if p, err := cachePath("abc"); err == nil {
		t.Errorf("cachePath gave %q without a directory", p)
	}
	var c counter
	got, err := cachedCompare("abc", c.compare)
	if err != nil || got.Status != "identical" || c.n != 1 {
		t.Fatalf("got %+v, %v after %d asks", got, err, c.n)
	}
}

// A directory that cannot be written to costs the next request, never an answer.
func TestAReadOnlyCacheDirectoryStillAnswers(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("directory permissions do not bind here")
	}
	isolate(t)
	d := t.TempDir()
	if err := os.Chmod(d, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(d, 0o700) })
	cacheDir = func() (string, error) { return d, nil }
	var c counter
	for i := 0; i < 2; i++ {
		if got, err := cachedCompare("abc", c.compare); err != nil || got.Status != "identical" {
			t.Fatalf("call %d: %+v, %v", i, got, err)
		}
	}
	if c.n != 2 {
		t.Errorf("nothing could be cached, so %d asks, want 2", c.n)
	}
}

// An entry that cannot be put in place (its name is taken by a directory) costs
// the next request, and leaves no temporary file behind.
func TestAnEntryThatCannotBeRenamedLeavesNoTemporaryFile(t *testing.T) {
	isolate(t)
	d := t.TempDir()
	cacheDir = func() (string, error) { return d, nil }
	p, err := cachePath("abc")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(p, "inside"), 0o700); err != nil {
		t.Fatal(err)
	}
	var c counter
	for i := 0; i < 2; i++ {
		if got, err := cachedCompare("abc", c.compare); err != nil || got.Status != "identical" {
			t.Fatalf("call %d: %+v, %v", i, got, err)
		}
	}
	if c.n != 2 {
		t.Errorf("nothing could be cached, so %d asks, want 2", c.n)
	}
	left, _ := filepath.Glob(filepath.Join(d, ".tmp-*"))
	if len(left) != 0 {
		t.Errorf("temporary files left behind: %v", left)
	}
}

// A base URL that is not a URL, and a server that is not there, are errors
// that name no token.
func TestHTTPCompareRefusesWhatCannotBeSent(t *testing.T) {
	isolate(t)
	tok := filepath.Join(t.TempDir(), "tok")
	if err := os.WriteFile(tok, []byte("sekret-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tokenPath = tok

	apiBase = "://not a url"
	if _, err := httpCompare("abc"); err == nil {
		t.Error("an invalid base URL was sent")
	}

	srv := httptest.NewServer(http.NotFoundHandler())
	apiBase = srv.URL
	srv.Close() // nothing listens any more
	_, err := httpCompare("abc")
	if err == nil {
		t.Fatal("a closed server answered")
	}
	if strings.Contains(err.Error(), "sekret-token") {
		t.Errorf("the error carries the token: %v", err)
	}
}
