package fleet

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync/atomic"
	"testing"
)

// stamped makes the test binary look like a clean build of a known revision:
// a test binary carries no VCS stamp, so BuildVintage would return early and
// never compare anything.
func stamped(t *testing.T) {
	t.Helper()
	old := readBuildInfo
	t.Cleanup(func() { readBuildInfo = old })
	readBuildInfo = func() (*debug.BuildInfo, bool) {
		return &debug.BuildInfo{
			Path: "github.com/go-fleettools/fleettools/cmd/brief",
			Main: debug.Module{Version: "(devel)"},
			Settings: []debug.BuildSetting{
				{Key: "vcs.revision", Value: "deadbeefdeadbeefdeadbeef"},
				{Key: "vcs.modified", Value: "false"},
			},
		}, true
	}
}

// stdinNull gives the process an interactive-looking stdin (/dev/null), so the
// test is not itself taken for a hook.
func stdinNull(t *testing.T) {
	t.Helper()
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	old, oldArgs := os.Stdin, os.Args
	t.Cleanup(func() { os.Stdin, os.Args = old, oldArgs; null.Close() })
	os.Stdin, os.Args = null, []string{"brief"}
}

// ⛔ TestWarnIfStaleItselfAsksOnce is the wiring test (from the vintage-memo
// branch, session 4a537f4d). Every test of cachedCompare drives it directly, so
// all of them would still pass if compareWithHead never used it. This one calls
// the real entry point five times through the real HTTP client and counts what
// reached the server. A/B: with compareWithHead returning httpCompare(rev)
// directly it reports 5 requests; with the cache, 1.
func TestWarnIfStaleItselfAsksOnce(t *testing.T) {
	isolate(t)
	stamped(t)
	stdinNull(t)
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Write([]byte(`{"status":"identical","ahead_by":0,"behind_by":0,"files":[]}`))
	}))
	defer srv.Close()
	tok := filepath.Join(t.TempDir(), "tok")
	if err := os.WriteFile(tok, []byte("t\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	apiBase, tokenPath = srv.URL, tok

	var b strings.Builder
	for i := 0; i < 5; i++ {
		WarnIfStale(&b)
	}
	if n := hits.Load(); n != 1 {
		t.Errorf("five WarnIfStale calls made %d request(s), want 1", n)
	}
	if b.Len() != 0 {
		t.Errorf("an identical comparison must stay silent, wrote %q", b.String())
	}
}

// ⛔ A failure that is remembered still SAYS so, with its age, through the real
// entry point: never a silence that looks like "current".
func TestWarnIfStaleSaysTheAgeOfARememberedFailure(t *testing.T) {
	isolate(t)
	stamped(t)
	stdinNull(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()
	tok := filepath.Join(t.TempDir(), "tok")
	if err := os.WriteFile(tok, []byte("t\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	apiBase, tokenPath = srv.URL, tok

	var first, second strings.Builder
	WarnIfStale(&first)
	WarnIfStale(&second)
	if !strings.Contains(first.String(), "could not tell") || !strings.Contains(first.String(), "HTTP 403") {
		t.Errorf("the failing call wrote %q", first.String())
	}
	if !strings.Contains(second.String(), "could not tell") || !strings.Contains(second.String(), "(last answer ") {
		t.Errorf("the remembered failure wrote %q, want could not tell ... (last answer N old)", second.String())
	}
}
