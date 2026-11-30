package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/mod/module"
)

// A slow last 404 (the database fetching from the origin) is not UNREAD: the
// last round starts before the run's deadline and gets a full call timeout.
// Real clock: about 16 s.
func TestReview516_SlowLast404BecomesUnread(t *testing.T) {
	if testing.Short() {
		t.Skip("real clock")
	}
	var mu sync.Mutex
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		if n > 1 {
			time.Sleep(7 * time.Second)
		}
		w.WriteHeader(404)
		w.Write([]byte("not found: Failed to connect to github.com port 443"))
	}))
	defer srv.Close()
	oldEnv, oldJit, oldSleep := goEnv, jitter, sleep
	t.Cleanup(func() { goEnv, jitter, sleep = oldEnv, oldJit, oldSleep })
	jitter = func(d time.Duration) time.Duration { return d }
	rounds := 0
	sleep = func(d time.Duration) { // a loop that never ends must fail, not hang
		if rounds++; d <= 0 || rounds > 3 {
			t.Fatalf("sleep %s in round %d", d, rounds)
		}
		time.Sleep(d)
	}
	goEnv = func() (config, error) { return direct(srv), nil }
	code, out, errs := drive("--deadline", "16s", "--interval", "15s", mod+"@v1.0.0")
	if code != 1 {
		t.Fatalf("every answer that arrived was 404, want exit 1 'blocked until'; got %d\nout %q\nerr %q", code, out, errs)
	}
	if !strings.Contains(out, "blocked until at least") {
		t.Fatalf("out %q", out)
	}
}

// A configuration refusal (an http:// entry followed by ",") is answered at
// once with exit 2: retrying cannot change it.
func TestReview516_PermanentConfigRefusalIsRetriedForTheWholeDeadline(t *testing.T) {
	slept := rig(t, config{sumdb: "sum.golang.org", proxy: "http://athens.internal:3000,direct"})
	allowHTTP = false
	code, out, errs := drive(mod + "@v1.0.0")
	if *slept != 0 || code != 2 {
		t.Fatalf("a config refusal must not wait: slept %s, code %d, out %q", *slept, code, out)
	}
	if !strings.Contains(errs, "athens.internal") {
		t.Fatalf("the refusal must name the entry: %q", errs)
	}
}

// The same for GOSUMDB naming an http URL, and for a non-URL proxy entry.
func TestConfigRefusalsAreImmediate(t *testing.T) {
	for _, cfg := range []config{
		{sumdb: "sum.golang.org http://db.internal", proxy: "direct"},
		{sumdb: "sum.golang.org", proxy: "file:///srv/proxy,direct"},
	} {
		slept := rig(t, cfg)
		allowHTTP = false
		if code, out, _ := drive(mod + "@v1.0.0"); *slept != 0 || code != 2 {
			t.Fatalf("%+v: slept %s, code %d, out %q", cfg, *slept, code, out)
		}
	}
}

// An http entry after "|" is skipped, as any error would be: no refusal.
func TestHTTPEntryBeforePipeIsSkipped(t *testing.T) {
	d := &db{statuses: []int{200}, body: record}
	srv := httptest.NewServer(d)
	defer srv.Close()
	rig(t, config{sumdb: "sum.golang.org", proxy: "http://athens.internal:3000|" + srv.URL})
	allowHTTP = true
	// The first entry is http and "|"-separated: with http allowed it would be
	// asked and fail with a network error, then the next entry answers.
	if code, out, _ := drive(mod + "@v1.0.0"); code != 0 {
		t.Fatalf("code %d out %q", code, out)
	}
}

func TestReview516_UseLineNamesTheRealFlag(t *testing.T) {
	if u := RootCmd().Use; strings.Contains(u, "--timeout") || !strings.Contains(u, "--deadline") {
		t.Fatalf("Use %q must advertise --deadline", u)
	}
}

// A deadline under the interval is used: the last wait is shortened to what
// remains and a last round runs shortly before the deadline.
func TestReview516_DeadlineUnderIntervalIsNotUsed(t *testing.T) {
	d := &db{statuses: []int{404, 404, 200}, body: record}
	srv := httptest.NewServer(d)
	defer srv.Close()
	slept := rig(t, direct(srv))
	code, out, _ := drive("--deadline", "50s", "--interval", "1m", mod+"@v1.0.0")
	if *slept != 45*time.Second || d.calls != 2 || code != 1 {
		t.Fatalf("deadline 50s: slept %s, code %d calls %d out %q", *slept, code, d.calls, out)
	}
}

// listing serves the sumdb probe (200), /lookup (404) and /@v/list (listCode).
func listing(listCode int, listed *[]string, mu *sync.Mutex) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/supported"):
			w.WriteHeader(200)
		case strings.HasSuffix(r.URL.Path, "/@v/list"):
			mu.Lock()
			*listed = append(*listed, r.URL.EscapedPath())
			mu.Unlock()
			w.WriteHeader(listCode)
		default:
			w.WriteHeader(404)
		}
	})
}

func blockedRun(t *testing.T, listCode int) (int, string, []string) {
	t.Helper()
	var mu sync.Mutex
	var listed []string
	srv := httptest.NewServer(listing(listCode, &listed, &mu))
	defer srv.Close()
	rig(t, config{sumdb: "sum.golang.org", proxy: srv.URL + ",direct"})
	code, out, _ := drive("--deadline", "20s", "--interval", "15s", mod+"@v1.0.0")
	return code, out, listed
}

func TestBlockedSaysTheProxyDoesNotKnowTheModule(t *testing.T) {
	code, out, listed := blockedRun(t, 404)
	if code != 1 || !strings.Contains(out, "does not list this module: check the path") || !strings.Contains(out, "blocked until at least") {
		t.Fatalf("code %d out %q", code, out)
	}
	if len(listed) != 1 || listed[0] != "/example.com/!mod/@v/list" {
		t.Fatalf("list requests %q", listed)
	}
}

func TestBlockedSaysTheProxyKnowsTheModule(t *testing.T) {
	code, out, _ := blockedRun(t, 200)
	if code != 1 || !strings.Contains(out, "lists this module: the path is known") {
		t.Fatalf("code %d out %q", code, out)
	}
}

func TestBlockedProxyListOtherStatusAndError(t *testing.T) {
	code, out, _ := blockedRun(t, 500)
	if code != 1 || !strings.Contains(out, "answered HTTP 500 about this module") {
		t.Fatalf("code %d out %q", code, out)
	}
	rig(t, config{sumdb: "sum.golang.org", proxy: "http://127.0.0.1:1,direct|x"})
	tg, _ := newTarget(config{sumdb: "sum.golang.org", proxy: "http://127.0.0.1:1"})
	if n := tg.proxyNote(modv("v1.0.0")); !strings.Contains(n, "could not be asked") {
		t.Fatalf("note %q", n)
	}
}

// The note never asks when it must stay silent: no request reaches the proxy.
func TestProxyNoteDoesNotAskWhenSilent(t *testing.T) {
	var mu sync.Mutex
	var listed []string
	srv := httptest.NewServer(listing(200, &listed, &mu))
	defer srv.Close()
	rig(t, config{})
	for name, tg := range map[string]*target{
		"explicit": {explicit: "https://db.example", proxies: []proxyEntry{{url: srv.URL}}},
		"direct":   {proxies: []proxyEntry{{url: "direct"}, {url: srv.URL}}},
		"off":      {proxies: []proxyEntry{{url: "off"}, {url: srv.URL}}},
	} {
		if n := tg.proxyNote(modv("v1.0.0")); n != "" {
			t.Fatalf("%s: note %q", name, n)
		}
	}
	tg := &target{proxies: []proxyEntry{{url: srv.URL}}}
	if n := tg.proxyNote(module.Version{Path: "bad path", Version: "v1.0.0"}); n != "" {
		t.Fatalf("an unescapable path: note %q", n)
	}
	if len(listed) != 0 {
		t.Fatalf("asked the proxy: %q", listed)
	}
}

func TestProxyNoteSilentWithoutAProxy(t *testing.T) {
	for _, cfg := range []config{
		{sumdb: "sum.golang.org http://x.example", proxy: "https://p.example"},
		{sumdb: "sum.golang.org", proxy: "direct"},
		{sumdb: "sum.golang.org", proxy: "off"},
		{sumdb: "sum.golang.org", proxy: "noproxy,direct"},
	} {
		tg, _ := newTarget(cfg)
		if n := tg.proxyNote(modv("v1.0.0")); n != "" {
			t.Fatalf("%+v: note %q", cfg, n)
		}
	}
}
