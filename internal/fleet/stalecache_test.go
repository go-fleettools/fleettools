package fleet

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// isolate gives the test its own empty cache and a token path that does not
// exist, and restores everything after.
func isolate(t *testing.T) {
	t.Helper()
	oldDir, oldBase, oldTok, oldNow, oldTTL := cacheDir, apiBase, tokenPath, now, CacheTTL
	d := t.TempDir()
	cacheDir = func() (string, error) { return d, nil }
	tokenPath = filepath.Join(d, "no-such-token")
	t.Cleanup(func() { cacheDir, apiBase, tokenPath, now, CacheTTL = oldDir, oldBase, oldTok, oldNow, oldTTL })
}

// counter is a fake compare that counts the REST requests it would have spent.
type counter struct{ n int }

func (c *counter) compare(string) (comparison, error) {
	c.n++
	return comparison{Status: "identical"}, nil
}

var cleanRev = Vintage{Revision: headSha}

// settingsHooks are the fleettools commands ~/.claude/settings.json runs as
// hooks, as argv (read 2026-11-28).
var settingsHooks = [][]string{
	{"--memory", "/m", "--hook"},  // recur, every Bash call
	{"--hook"},                    // modtidy
	{"--hook"},                    // handlayout
	{"--hook"},                    // buildscan
	{"--hook"},                    // modelgate
	{"--agent-hook"},              // statecheck
	{"--hook"},                    // ctxgate
	{"--precompact"},              // ctxgate
	{"--pretool"},                 // replystamp
	{"--clock"},                   // replystamp
	{"--hook"},                    // declines
	{"--hook=true"},               // spelled with a value
	{"-hook"},                     // single dash
	{"--memory", "/m", "-hook=1"}, // anywhere in argv
}

// TestAHookInvocationNeverSpendsARequest is the gate: whatever a command does
// with its flags, a hook invocation reaches the compare zero times.
func TestAHookInvocationNeverSpendsARequest(t *testing.T) {
	isolate(t)
	var c counter
	for _, argv := range settingsHooks {
		var b strings.Builder
		warnIfStale(&b, argv, nil, cleanRev, c.compare)
		if b.Len() != 0 {
			t.Errorf("%v wrote %q in hook mode", argv, b.String())
		}
	}
	if c.n != 0 {
		t.Fatalf("a simulated PreToolUse round spent %d request(s), want 0", c.n)
	}
}

// TestOneBashPreToolUseRoundSpendsNothing is the measurement: the three
// fleettools commands run before each Bash call (recur, buildscan, handlayout)
// asked once each before this change (3 requests per call, none cached), and
// ask zero now, however many calls follow.
func TestOneBashPreToolUseRoundSpendsNothing(t *testing.T) {
	isolate(t)
	var c counter
	round := [][]string{{"--memory", "/m", "--hook"}, {"--hook"}, {"--hook"}}
	for call := 0; call < 10; call++ {
		for _, argv := range round {
			warnIfStale(&strings.Builder{}, argv, nil, cleanRev, c.compare)
		}
	}
	if c.n != 0 {
		t.Fatalf("10 Bash calls spent %d requests, want 0 (was 30)", c.n)
	}
}

// A payload on stdin (a pipe) marks a hook even when no flag says so, and
// </dev/null does not.
func TestAPayloadOnStdinMarksAHook(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	if !HookInvocation([]string{"--memory", "/m"}, r) {
		t.Error("a pipe on stdin was not a hook payload")
	}
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	if HookInvocation([]string{"--memory", "/m", "hook"}, null) {
		t.Error("/dev/null and a bare word `hook` were taken for a hook")
	}
	f := filepath.Join(t.TempDir(), "p.json")
	if err := os.WriteFile(f, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	fh, _ := os.Open(f)
	defer fh.Close()
	if !HookInvocation(nil, fh) {
		t.Error("a regular file on stdin (`< payload.json`) was not a hook payload")
	}
}

// A hook given as BARE argv (like quotapace, quotaclaim: no flag) is saved only
// by the stdin signal. Neither lives under cmd/ here (checked 2026-11-28), but
// one that did would reach WarnIfStale: assert the pipe alone silences it.
func TestABareArgvHookIsSilencedByItsStdinPayload(t *testing.T) {
	isolate(t)
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	var c counter
	warnIfStale(&strings.Builder{}, nil, r, cleanRev, c.compare)
	if c.n != 0 {
		t.Fatalf("a bare-argv hook with a payload on stdin spent %d request(s)", c.n)
	}
}

// registrations finds every boolean flag a command registers, with the text
// that follows it (the help string).
var boolFlag = regexp.MustCompile(`Bool(?:Var)?\((?:&[\w.]+,\s*)?"([\w-]+)"`)

var (
	nextFlag = regexp.MustCompile(`\n\t+(?:\w+\.)*(?:Flags\(\)\.)?(?:Bool|String|Int|Duration|Float|Count)\w*\(`)
	hookHelp = regexp.MustCompile(`payload|PreToolUse|PostToolUse|PreCompact|Stop hook`)
)

// TestEveryHookFlagUnderCmdIsCentrallyKnown fails when a command registers a
// boolean flag whose help speaks of a hook payload and hookFlags does not list
// it: a new hook would otherwise silently start spending requests.
func TestEveryHookFlagUnderCmdIsCentrallyKnown(t *testing.T) {
	files, err := filepath.Glob("../../cmd/*/*.go")
	if err != nil || len(files) < 10 {
		t.Fatalf("read %d files under cmd/ (%v): this test is measuring itself", len(files), err)
	}
	known := map[string]bool{}
	for _, h := range hookFlags {
		known[h] = true
	}
	seen := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		src := string(b)
		for _, ix := range boolFlag.FindAllStringSubmatchIndex(src, -1) {
			m := []string{"", src[ix[2]:ix[3]]}
			chunk := src[ix[0]:min(len(src), ix[0]+400)]
			// the help text ends where the next flag registration starts
			if loc := nextFlag.FindStringIndex(chunk[1:]); loc != nil {
				chunk = chunk[:1+loc[0]]
			}
			if hookHelp.MatchString(chunk) || m[1] == "hook" {
				seen++
				t.Logf("%s: --%s", f, m[1])
				if !known[m[1]] {
					t.Errorf("%s registers hook flag --%s that fleet.hookFlags does not list", f, m[1])
				}
			}
		}
	}
	if seen < 8 {
		t.Fatalf("found only %d hook flags under cmd/: the scan is not reading them", seen)
	}
}

// TestTwoCallsWithinTheTTLDoOneCompare: the cache is keyed by revision, and a
// call after the TTL asks again.
func TestTwoCallsWithinTheTTLDoOneCompare(t *testing.T) {
	isolate(t)
	var c counter
	t0 := time.Date(2026, 11, 28, 21, 0, 0, 0, time.UTC)
	now = func() time.Time { return t0 }
	for i := 0; i < 3; i++ {
		warnIfStale(&strings.Builder{}, nil, nil, cleanRev, func(r string) (comparison, error) {
			return cachedCompare(r, c.compare)
		})
	}
	if c.n != 1 {
		t.Fatalf("three interactive calls inside the TTL did %d compare(s), want 1", c.n)
	}
	// another revision is another question
	cachedCompare("deadbeef", c.compare)
	if c.n != 2 {
		t.Fatalf("a different revision did not ask: %d", c.n)
	}
	now = func() time.Time { return t0.Add(CacheTTL + time.Second) }
	cachedCompare(headSha, c.compare)
	if c.n != 3 {
		t.Fatalf("an expired entry was served: %d compares", c.n)
	}
}

// A cache that is corrupt, empty or dated in the future means "ask".
func TestAnUnreadableCacheMeansAsk(t *testing.T) {
	isolate(t)
	var c counter
	p, _ := cachePath("abc")
	os.MkdirAll(filepath.Dir(p), 0o700)
	for i, body := range []string{"{corrupt", "", `{"checked":0}`,
		`{"checked":` + unixStr(time.Now().Add(48*time.Hour).Unix()) + `,"cmp":{"status":"identical"}}`} {
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		before := c.n
		cachedCompare("abc", c.compare)
		if c.n != before+1 {
			t.Errorf("case %d (%q) was served from the cache instead of asking", i, body)
		}
	}
}

func unixStr(n int64) string { return strconv.FormatInt(n, 10) }

// A failed answer is cached for the TTL too: an exhausted budget must not be
// hammered once per hook.
func TestAFailureIsCachedToo(t *testing.T) {
	isolate(t)
	n := 0
	ask := func(string) (comparison, error) { n++; return comparison{}, errString("HTTP 403") }
	for i := 0; i < 3; i++ {
		_, err := cachedCompare("abc", ask)
		if err == nil || !strings.HasPrefix(err.Error(), "HTTP 403") {
			t.Fatalf("call %d gave %v", i, err)
		}
		// ⛔ a remembered failure is never silent and says how old it is
		if i > 0 && !strings.Contains(err.Error(), "(last answer ") {
			t.Errorf("call %d: a remembered failure does not say its age: %v", i, err)
		}
	}
	if n != 1 {
		t.Fatalf("a failing compare was asked %d times, want 1", n)
	}
}

// An unwritable cache costs a request, never a wrong answer.
func TestAnUnwritableCacheStillAnswers(t *testing.T) {
	isolate(t)
	f := filepath.Join(t.TempDir(), "file")
	os.WriteFile(f, nil, 0o600)
	cacheDir = func() (string, error) { return filepath.Join(f, "sub"), nil } // a file is in the way
	var c counter
	got, err := cachedCompare("abc", c.compare)
	if err != nil || got.Status != "identical" || c.n != 1 {
		t.Fatalf("got %+v, %v after %d asks", got, err, c.n)
	}
}

// The real client sends the file's token in a header, never in the URL, reads
// no environment variable, and does not go through gh.
func TestHTTPCompareUsesTheTokenFileOnly(t *testing.T) {
	isolate(t)
	var hits atomic.Int32
	var auth, url string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		auth, url = r.Header.Get("Authorization"), r.URL.String()
		w.Write([]byte(`{"status":"identical"}`))
	}))
	defer srv.Close()
	apiBase = srv.URL
	t.Setenv("GH_TOKEN", "from-env")
	t.Setenv("GITHUB_TOKEN", "from-env")
	if _, err := httpCompare("abc"); err == nil || hits.Load() != 0 {
		t.Fatalf("no token file must mean no request, got err=%v hits=%d", err, hits.Load())
	}
	tok := filepath.Join(t.TempDir(), "tok")
	os.WriteFile(tok, []byte("filetoken\n"), 0o600)
	tokenPath = tok
	c, err := httpCompare("abc")
	if err != nil || c.Status != "identical" {
		t.Fatal(c, err)
	}
	if auth != "Bearer filetoken" {
		t.Errorf("Authorization = %q", auth)
	}
	if strings.Contains(url, "filetoken") || url != "/repos/"+Repository+"/compare/abc...HEAD" {
		t.Errorf("request URL = %q", url)
	}
	os.Chmod(tok, 0o644)
	if _, err := httpCompare("abc"); err == nil {
		t.Error("a world-readable token file was used")
	}
}
