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
	"golang.org/x/mod/module"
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
	sleep = func(d time.Duration) {
		clock = clock.Add(d)
		total += d
		// A loop that outlives every bound a test sets is the defect, and it
		// must fail at once rather than run to the suite's timeout.
		if total > 30*time.Hour {
			panic("sumwait slept past every bound")
		}
	}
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
	cases := []struct {
		cfg  config
		want string
	}{
		{config{sumdb: "off", proxy: "direct"}, "GOSUMDB=off"},
		{config{sumdb: "sum.golang.org", nosumdb: "example.com", proxy: "direct"}, "matches GONOSUMDB"},
		{config{sumdb: "sum.golang.org", nosumdb: "foo.org,example.com/Mod", proxy: "direct"}, "matches GONOSUMDB"},
		{config{sumdb: "", proxy: "direct"}, "GOSUMDB is empty"},
		{config{sumdb: "a b c", proxy: "direct"}, "too many fields"},
		{config{sumdb: "/x", proxy: "direct"}, "invalid sumdb name"},
		{config{sumdb: "sum.golang.org/", proxy: "direct"}, "invalid sumdb name"},
		{config{sumdb: "a\x7fb", proxy: "direct"}, "invalid sumdb name"},
		{config{sumdb: "sum.golang.org ://bad", proxy: "direct"}, "invalid GOSUMDB URL"},
	}
	for _, c := range cases {
		rig(t, c.cfg)
		code, _, errs := drive(mod + "@v1.0.0")
		if code != 2 || !strings.Contains(errs, c.want) {
			t.Errorf("%+v: code %d err %q, want %q", c.cfg, code, errs, c.want)
		}
	}
}

func TestGoEnvFailureIsAnUnreadEnvironment(t *testing.T) {
	rig(t, config{})
	goEnv = func() (config, error) { return config{}, errFake }
	code, _, errs := drive(mod + "@v1.0.0")
	if code != 2 || !strings.Contains(errs, "cannot read the go environment") {
		t.Fatalf("code %d err %q", code, errs)
	}
}

var errFake = &fakeErr{}

type fakeErr struct{}

func (*fakeErr) Error() string { return "fake" }

func TestHelpDoesNotRun(t *testing.T) {
	rig(t, config{})
	goEnv = func() (config, error) { t.Fatal("go env read for --help"); return config{}, nil }
	code, out, errs := drive("--help")
	if code != 0 || !strings.Contains(out+errs, "sumwait") {
		t.Fatalf("code %d out %q err %q", code, out, errs)
	}
}

func TestHelpFlagReturnsBeforeAnyWork(t *testing.T) {
	rig(t, config{})
	goEnv = func() (config, error) { t.Fatal("go env read for --help"); return config{}, nil }
	c := RootCmd()
	c.InitDefaultHelpFlag()
	if err := c.Flags().Set("help", "true"); err != nil {
		t.Fatal(err)
	}
	if err := c.RunE(c, nil); err != nil {
		t.Fatalf("RunE with --help: %v", err)
	}
}

func TestReadGoEnvAsksGo(t *testing.T) {
	t.Setenv("GOPROXY", "https://p.example")
	t.Setenv("GOSUMDB", "sum.example")
	t.Setenv("GONOSUMDB", "a.com")
	t.Setenv("GOPRIVATE", "b.com")
	cfg, err := readGoEnv()
	if err != nil {
		t.Fatal(err)
	}
	if cfg != (config{proxy: "https://p.example", sumdb: "sum.example", nosumdb: "a.com,b.com"}) {
		t.Fatalf("%+v", cfg)
	}
	t.Setenv("GONOSUMDB", "")
	cfg, _ = readGoEnv()
	if cfg.nosumdb != "b.com" {
		t.Fatalf("nosumdb %q", cfg.nosumdb)
	}
	t.Setenv("PATH", "")
	if _, err := readGoEnv(); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("no go on PATH: %v", err)
	}
	if _, err := parseGoEnv([]byte("not json")); err == nil || !strings.Contains(err.Error(), "go env") {
		t.Fatalf("garbage: %v", err)
	}
}

func TestUnreachableDatabaseIsUnread(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	cfg := direct(srv)
	srv.Close()
	rig(t, cfg)
	code, out, _ := drive("--timeout", "15s", mod+"@v1.0.0")
	if code != 2 || !strings.Contains(out, "UNREAD") {
		t.Fatalf("code %d out %q", code, out)
	}
}

func TestTruncatedAndOversizedBodiesAreUnread(t *testing.T) {
	trunc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		w.Write([]byte("abc"))
	}))
	defer trunc.Close()
	big := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(record))
		w.Write(bytes.Repeat([]byte("x"), maxBody))
	}))
	defer big.Close()
	for srv, want := range map[*httptest.Server]string{trunc: "unexpected EOF", big: "over 1 MiB"} {
		rig(t, direct(srv))
		code, out, _ := drive("--timeout", "15s", mod+"@v1.0.0")
		if code != 2 || !strings.Contains(out, want) {
			t.Fatalf("want %q: code %d out %q", want, code, out)
		}
	}
}

func TestBadProxyURLIsUnread(t *testing.T) {
	tg, _ := newTarget(config{sumdb: "sum.golang.org", proxy: "http://exa mple"})
	if a, d := tg.lookup(modv("v1.0.0")); a != unread || !strings.Contains(d, "/sumdb/sum.golang.org/supported") {
		t.Fatalf("%v %q", a, d)
	}
}

func TestNonHTTPProxy(t *testing.T) {
	tg, _ := newTarget(config{sumdb: "sum.golang.org", proxy: "file:///x,direct"})
	if err := tg.resolve(); err == nil || !strings.Contains(err.Error(), "not an http(s) URL") {
		t.Fatalf("comma: %v", err)
	}
	tg, _ = newTarget(config{sumdb: "sum.golang.org", proxy: "file:///x|noproxy|direct"})
	if err := tg.resolve(); err != nil || tg.base != "https://sum.golang.org" {
		t.Fatalf("pipe: base %q err %v", tg.base, err)
	}
}

func TestProbeIsMadeOncePerRun(t *testing.T) {
	d := &db{statuses: []int{404, 404, 200}, body: record}
	var probes int
	mux := http.NewServeMux()
	mux.HandleFunc("/sumdb/sum.golang.org/supported", func(w http.ResponseWriter, r *http.Request) { probes++ })
	mux.Handle("/sumdb/sum.golang.org/lookup/", http.StripPrefix("/sumdb/sum.golang.org", d))
	srv := httptest.NewServer(mux)
	defer srv.Close()
	rig(t, config{sumdb: "sum.golang.org", proxy: srv.URL})
	if code, out, _ := drive(mod + "@v1.0.0"); code != 0 || probes != 1 || d.calls != 3 {
		t.Fatalf("code %d probes %d calls %d out %q", code, probes, d.calls, out)
	}
}

func TestProxyProbeStatusIsUnreadWithoutFallback(t *testing.T) {
	p := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) }))
	tg, _ := newTarget(config{sumdb: "sum.golang.org", proxy: p.URL})
	err := tg.resolve()
	if err == nil || !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("status: %v", err)
	}
	p.Close()
	tg, _ = newTarget(config{sumdb: "sum.golang.org", proxy: p.URL})
	if err := tg.resolve(); err == nil || strings.Contains(err.Error(), "HTTP") {
		t.Fatalf("network error: %v", err)
	}
}

func modv(v string) module.Version { return module.Version{Path: "example.com/Mod", Version: v} }

func TestUnescapableModuleIsUnreadNotAPanic(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	tg, _ := newTarget(direct(srv))
	if a, d := tg.lookup(module.Version{Path: "bad path", Version: "v1.0.0"}); a != unread || d == "" {
		t.Fatalf("path: %v %q", a, d)
	}
	if a, d := tg.lookup(module.Version{Path: "ok.com/x", Version: "v1.0.0\x00"}); a != unread || d == "" {
		t.Fatalf("version: %v %q", a, d)
	}
	d := &db{statuses: []int{200}, body: record}
	ok := httptest.NewServer(d)
	defer ok.Close()
	tg, _ = newTarget(direct(ok))
	tg.base = "http://" + ok.Listener.Addr().String()
	d.statuses = []int{404}
	if a, _ := tg.lookup(modv("v1.0.0")); a != notYet {
		t.Fatalf("escapes failed on a valid module: %v", a)
	}
}

func TestMalformedReasons(t *testing.T) {
	m := modv("v1.0.0")
	for body, want := range map[string]string{
		"1\nexample.com/Mod v1.0.0 h1:a=\nexample.com/Mod v1.0.0/go.mod h1:b=\n": "no signed tree",
		"x\nexample.com/Mod v1.0.0 h1:a=\n\ntree":                                "record id",
		"1\nexample.com/Mod v1.0.0 h1:a=\n\ntree":                                "go.sum lines",
	} {
		if err := checkRecord(m, []byte(body)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", body, err, want)
		}
	}
	if err := checkRecord(m, []byte(record)); err != nil {
		t.Fatal(err)
	}
}

func TestUsageErrors(t *testing.T) {
	rig(t, config{})
	goEnv = func() (config, error) { t.Fatal("go env read for a usage error"); return config{}, nil }
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{}, "at least one module@version"},
		{[]string{"nover"}, "is not module@version"},
		{[]string{"@v1.0.0"}, "is not module@version"},
		{[]string{"x.com/y@"}, "is not module@version"},
		{[]string{"x.com/y@latest"}, "x.com/y@latest"},
		{[]string{"x.com/y@v1"}, "x.com/y@v1"},
		{[]string{"--interval", "14s", mod + "@v1.0.0"}, "floor"},
		{[]string{"--timeout", "0s", mod + "@v1.0.0"}, "--timeout"},
		{[]string{"--timeout", "25h", mod + "@v1.0.0"}, "--timeout"},
	} {
		code, _, errs := drive(c.args...)
		if code != 2 || !strings.Contains(errs, c.want) {
			t.Errorf("%v: code %d err %q, want %q", c.args, code, errs, c.want)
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
