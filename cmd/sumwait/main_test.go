package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-fleettools/fleettools/internal/cli"
)

var t0 = time.Date(2026, 11, 29, 21, 0, 0, 0, time.UTC)

const mod = "example.com/Mod"

// record is a well-formed /lookup body for mod@v1.0.0 (escaped path on the wire).
const record = "12345\nexample.com/Mod v1.0.0 h1:aaaa=\nexample.com/Mod v1.0.0/go.mod h1:bbbb=\n\ngo.sum database tree\n1\nxx=\n\n— sum.golang.org sig\n"

// rig installs a clock whose sleeps advance it and the go environment.
func rig(t *testing.T, cfg config) *time.Duration {
	t.Helper()
	clock := t0
	var total time.Duration
	oldNow, oldSleep, oldEnv := now, sleep, goEnv
	t.Cleanup(func() { now, sleep, goEnv = oldNow, oldSleep, oldEnv })
	now = func() time.Time { return clock }
	sleep = func(d time.Duration) { clock = clock.Add(d); total += d }
	goEnv = func() (config, error) { return cfg, nil }
	return &total
}

func drive(args ...string) (int, string, string) {
	var o, e bytes.Buffer
	code := cli.Drive(RootCmd(), args, &o, &e)
	return code, o.String(), e.String()
}

// db serves /lookup with the given statuses in order (then the last repeats).
type db struct {
	mu       sync.Mutex
	statuses []int
	body     string
	calls    int
	paths    []string
}

func (d *db) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	i := d.calls
	d.calls++
	d.paths = append(d.paths, r.URL.EscapedPath())
	d.mu.Unlock()
	if i >= len(d.statuses) {
		i = len(d.statuses) - 1
	}
	w.WriteHeader(d.statuses[i])
	if d.statuses[i] == 200 {
		w.Write([]byte(d.body))
	}
}

func direct(srv *httptest.Server) config {
	return config{sumdb: "sum.golang.org " + srv.URL, proxy: "https://unused.invalid"}
}

func TestIndexedAtOnce(t *testing.T) {
	d := &db{statuses: []int{200}, body: record}
	srv := httptest.NewServer(d)
	defer srv.Close()
	slept := rig(t, direct(srv))
	code, out, _ := drive(mod + "@v1.0.0")
	if code != 0 || *slept != 0 {
		t.Fatalf("code %d slept %s out %q", code, *slept, out)
	}
	if want := "sumwait: example.com/Mod@v1.0.0 indexed after 0s\n"; out != want {
		t.Fatalf("out %q", out)
	}
	if want := "/lookup/example.com/!mod@v1.0.0"; d.paths[0] != want {
		t.Fatalf("path %q, want %q", d.paths[0], want)
	}
}

func Test404ThenIndexed(t *testing.T) {
	d := &db{statuses: []int{404, 410, 200}, body: record}
	srv := httptest.NewServer(d)
	defer srv.Close()
	slept := rig(t, direct(srv))
	code, out, _ := drive("--interval", "20s", mod+"@v1.0.0")
	if code != 0 || *slept != 40*time.Second {
		t.Fatalf("code %d slept %s out %q", code, *slept, out)
	}
	if !strings.Contains(out, "indexed after 40s") {
		t.Fatalf("out %q", out)
	}
}

func TestUnreadIsReportedAndRetried(t *testing.T) {
	d := &db{statuses: []int{500, 200}, body: record}
	srv := httptest.NewServer(d)
	defer srv.Close()
	rig(t, direct(srv))
	code, out, _ := drive(mod + "@v1.0.0")
	if code != 0 || d.calls != 2 {
		t.Fatalf("code %d calls %d out %q", code, d.calls, out)
	}
}

func TestUnreadAtTheEndExits2NotAbsent(t *testing.T) {
	d := &db{statuses: []int{404, 500}}
	srv := httptest.NewServer(d)
	defer srv.Close()
	rig(t, direct(srv))
	code, out, errs := drive("--timeout", "1m", "--interval", "30s", mod+"@v1.0.0")
	if code != 2 || !strings.Contains(out, "UNREAD") || !strings.Contains(errs, "unread is not absent") {
		t.Fatalf("code %d out %q err %q", code, out, errs)
	}
}

func TestMalformedBodyIsUnread(t *testing.T) {
	for _, body := range []string{"", "x\nexample.com/Mod v1.0.0 h1:a=\n\ntree", "1\nexample.com/Mod v1.0.0 h1:a=\n\ntree", "1\nexample.com/Mod v1.0.0 h1:a=\nexample.com/Mod v1.0.0/go.mod h1:b=\n"} {
		d := &db{statuses: []int{200}, body: body}
		srv := httptest.NewServer(d)
		rig(t, direct(srv))
		code, out, _ := drive("--timeout", "15s", mod+"@v1.0.0")
		srv.Close()
		if code != 2 || !strings.Contains(out, "malformed record") {
			t.Fatalf("body %q: code %d out %q", body, code, out)
		}
	}
}

func TestTimeoutNamesTheStill404(t *testing.T) {
	d := &db{statuses: []int{404}}
	srv := httptest.NewServer(d)
	defer srv.Close()
	slept := rig(t, direct(srv))
	code, out, _ := drive("--timeout", "2m", "--interval", "1m", mod+"@v1.0.0")
	if code != 1 || !strings.Contains(out, "example.com/Mod@v1.0.0 still 404") {
		t.Fatalf("code %d out %q", code, out)
	}
	if d.calls != 3 || *slept != 2*time.Minute {
		t.Fatalf("calls %d slept %s", d.calls, *slept)
	}
}

func TestProxySupportedUsesTheProxyOnly(t *testing.T) {
	d := &db{statuses: []int{200}, body: record}
	var probes int
	mux := http.NewServeMux()
	mux.HandleFunc("/sumdb/sum.golang.org/supported", func(w http.ResponseWriter, r *http.Request) { probes++ })
	mux.Handle("/sumdb/sum.golang.org/lookup/", http.StripPrefix("/sumdb/sum.golang.org", d))
	srv := httptest.NewServer(mux)
	defer srv.Close()
	rig(t, config{sumdb: "sum.golang.org", proxy: srv.URL + ",direct"})
	code, out, _ := drive("--timeout", "15s", mod+"@v1.0.0")
	if code != 0 || probes != 1 || d.calls != 1 {
		t.Fatalf("code %d probes %d calls %d out %q", code, probes, d.calls, out)
	}
}

func TestProxySupported404FallsThroughToTheNextProxy(t *testing.T) {
	var first, second int
	p1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { first++; w.WriteHeader(404) }))
	defer p1.Close()
	d := &db{statuses: []int{200}, body: record}
	p2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/supported") {
			second++
			return
		}
		d.ServeHTTP(w, r)
	}))
	defer p2.Close()
	rig(t, config{sumdb: "sum.golang.org", proxy: p1.URL + "," + p2.URL})
	code, out, _ := drive("--timeout", "15s", mod+"@v1.0.0")
	if code != 0 || first != 1 || second != 1 {
		t.Fatalf("code %d first %d second %d out %q", code, first, second, out)
	}
}

func TestProxyProbe404ThenDirectIsTheDefault(t *testing.T) {
	p := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(404) }))
	defer p.Close()
	tg, err := newTarget(config{sumdb: "sum.golang.org", proxy: p.URL + ",direct"})
	if err != nil {
		t.Fatal(err)
	}
	if err := tg.resolve(); err != nil || tg.base != "https://sum.golang.org" {
		t.Fatalf("base %q err %v", tg.base, err)
	}
}

func TestProxyProbeErrorIsUnreadUnlessPiped(t *testing.T) {
	p := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) }))
	defer p.Close()
	tg, _ := newTarget(config{sumdb: "sum.golang.org", proxy: p.URL + ",direct"})
	if err := tg.resolve(); err == nil || tg.base != "" {
		t.Fatalf("a 500 probe after a comma must be unread, got base %q err %v", tg.base, err)
	}
	tg, _ = newTarget(config{sumdb: "sum.golang.org", proxy: p.URL + "|direct"})
	if err := tg.resolve(); err != nil || tg.base != "https://sum.golang.org" {
		t.Fatalf("a 500 probe after a pipe moves on, got base %q err %v", tg.base, err)
	}
}

func TestRefusals(t *testing.T) {
	cases := map[string]config{
		"GOSUMDB=off":   {sumdb: "off", proxy: "direct"},
		"GONOSUMDB":     {sumdb: "sum.golang.org", nosumdb: "example.com", proxy: "direct"},
		"GOPRIVATE too": {sumdb: "sum.golang.org", nosumdb: "foo.org,example.com/Mod", proxy: "direct"},
	}
	for name, cfg := range cases {
		rig(t, cfg)
		code, _, errs := drive(mod + "@v1.0.0")
		if code != 2 || errs == "" {
			t.Errorf("%s: code %d err %q", name, code, errs)
		}
	}
}

func TestUsageErrors(t *testing.T) {
	rig(t, config{sumdb: "sum.golang.org"})
	for _, args := range [][]string{
		{}, {"nover"}, {"x.com/y@latest"}, {"x.com/y@v1"}, {"@v1.0.0"}, {"x.com/y@"},
		{"--interval", "14s", mod + "@v1.0.0"}, {"--timeout", "0s", mod + "@v1.0.0"}, {"--timeout", "25h", mod + "@v1.0.0"},
	} {
		if code, _, _ := drive(args...); code != 2 {
			t.Errorf("%v: code %d, want 2", args, code)
		}
	}
}

func TestSeveralModulesEachReportedOnce(t *testing.T) {
	d := &db{statuses: []int{200}, body: record}
	srv := httptest.NewServer(d)
	defer srv.Close()
	rig(t, direct(srv))
	code, out, _ := drive(mod+"@v1.0.0", mod+"@v1.0.0")
	if code != 0 || strings.Count(out, "indexed") != 2 {
		t.Fatalf("code %d out %q", code, out)
	}
}

func TestParseArgFuzzSeedsAreStable(t *testing.T) {
	m, err := parseArg("a.b/c@v1.2.3")
	if err != nil || m.Path != "a.b/c" || m.Version != "v1.2.3" {
		t.Fatalf("%v %v", m, err)
	}
}

func FuzzParseArg(f *testing.F) {
	for _, s := range []string{"a.b/c@v1.2.3", "x.com/y@latest", "@", "a@b@c", "example.com/Mod@v1.0.0", "é.com/x@v0.0.0-20200101000000-abcdefabcdef", "a.b/c@v1.2.3+incompatible"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		m, err := parseArg(s)
		if err != nil {
			return
		}
		// An accepted pair is one the lookup URL can be built from, and splits
		// back into the argument.
		if m.Path+"@"+m.Version != s {
			t.Fatalf("%q split to %q %q", s, m.Path, m.Version)
		}
		if _, err := escapes(m); err != nil {
			t.Fatalf("%q accepted but cannot be escaped: %v", s, err)
		}
	})
}
