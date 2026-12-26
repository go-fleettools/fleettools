package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const doiOK = `{"responseCode":1,"values":[{"type":"HS_ADMIN"},{"type":"URL"}]}`

func TestDOIVerdicts(t *testing.T) {
	const noURL = "DOI is registered but has no URL value"
	for name, tc := range map[string]struct {
		status int
		body   string
		class  Class
		detail string
	}{
		"resolves":          {200, doiOK, OK, ""},
		"not-found":         {404, `{"responseCode":100}`, Dead, "DOI not found"},
		"no-values":         {200, `{"responseCode":200}`, Dead, noURL},
		"no-url-value":      {200, `{"responseCode":1,"values":[{"type":"HS_ADMIN"}]}`, Dead, noURL},
		"server-error":      {500, `{"responseCode":2}`, Flaky, "HTTP 500 with responseCode 2"},
		"error-at-200":      {200, `{"responseCode":2}`, Flaky, "HTTP 200 with responseCode 2"},
		"unknown-code":      {200, `{"responseCode":7}`, Flaky, "HTTP 200 with responseCode 7"},
		"no-code":           {200, `{}`, Flaky, "HTTP 200 with responseCode 0"},
		"bare-404":          {404, ``, Flaky, "HTTP 404: not the DOI proxy's JSON"},
		"html-404":          {404, `<html>not found</html>`, Flaky, "HTTP 404: not the DOI proxy's JSON"},
		"malformed":         {200, `{"responseCode":1,`, Flaky, "HTTP 200: not the DOI proxy's JSON"},
		"trailing":          {200, doiOK + `x`, Flaky, "HTTP 200: not the DOI proxy's JSON"},
		"success-at-404":    {404, doiOK, Flaky, "HTTP 404 with responseCode 1"},
		"not-found-at-200":  {200, `{"responseCode":100}`, Flaky, "HTTP 200 with responseCode 100"},
		"no-values-at-404":  {404, `{"responseCode":200}`, Flaky, "HTTP 404 with responseCode 200"},
		"rate-limited":      {429, `slow down`, Flaky, "HTTP 429: not the DOI proxy's JSON"},
		"publisher-like":    {503, ``, Flaky, "HTTP 503: not the DOI proxy's JSON"},
		"at-the-size-limit": {200, doiOK + strings.Repeat(" ", maxDOIBody-len(doiOK)), OK, ""},
		"oversized":         {200, doiOK + strings.Repeat(" ", maxDOIBody-len(doiOK)+1), Flaky, "HTTP 200: answer larger than 1048576 bytes"},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.status)
			w.Write([]byte(tc.body))
		}))
		c := &Checker{Client: srv.Client(), DOIBase: srv.URL, Attempts: 1}
		r := c.Check(context.Background(), "https://doi.org/10.1000/182")
		srv.Close()
		if r.Class != tc.class || r.Detail != tc.detail || r.Code != tc.status || r.Via != "doi" {
			t.Errorf("%s: got %+v", name, r)
		}
	}
}

func TestDOIAnswerCutShortIsFlaky(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "500")
		w.Write([]byte(doiOK))
	}))
	defer srv.Close()
	c := &Checker{Client: srv.Client(), DOIBase: srv.URL, Attempts: 1}
	r := c.Check(context.Background(), "https://doi.org/10.1000/182")
	if r.Class != Flaky || !strings.HasPrefix(r.Detail, "HTTP 200: answer cut short") {
		t.Fatalf("got %+v", r)
	}
}

func TestDOIIsRetriedHonouringRetryAfter(t *testing.T) {
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n++; n == 1 {
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(429)
			return
		}
		w.Write([]byte(doiOK))
	}))
	defer srv.Close()
	waits, sl := recorder()
	c := &Checker{Client: srv.Client(), DOIBase: srv.URL, Attempts: 3, Backoff: time.Second, Sleep: sl}
	r := c.Check(context.Background(), "https://doi.org/10.1000/182")
	if r.Class != OK || r.Attempts != 2 || len(*waits) != 1 || (*waits)[0] != 7*time.Second {
		t.Fatalf("got %+v, waits %v", r, *waits)
	}
}

func TestDOIPathOnTheWire(t *testing.T) {
	var mu sync.Mutex
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = r.RequestURI
		mu.Unlock()
		w.Write([]byte(doiOK))
	}))
	defer srv.Close()
	c := &Checker{Client: srv.Client(), DOIBase: srv.URL, Attempts: 1}
	for link, want := range map[string]string{
		"https://doi.org/10.1000/182":                 "10.1000/182",
		"http://dx.doi.org/10.1000/182?x=1#frag":      "10.1000/182",
		"https://WWW.DOI.ORG/10.1023/A:1010933404324": "10.1023/A:1010933404324",
		"https://doi.org/10.1000/a%25b":               "10.1000/a%25b",
		"https://doi.org/10.1000/a%2541":              "10.1000/a%2541",
		"https://doi.org/10.1000/res%23test#sec":      "10.1000/res%23test",
		"https://doi.org/10.1000/why%3F?x":            "10.1000/why%3F",
		"https://doi.org/10.1000/%3Ca%3E":             "10.1000/%3Ca%3E",
		"https://doi.org/10.1000/a%20b":               "10.1000/a%20b",
		"https://doi.org/10.1000/é":                   "10.1000/%C3%A9",
		"https://doi.org/10.1000/%C3%A9":              "10.1000/%C3%A9",
		"https://doi.org/10.1000/a+b[1]{2}|^`\\\"":    "10.1000/a%2Bb%5B1%5D%7B2%7D%7C%5E%60%5C%22",
		"https://doi.org/10.1002/(SICI)1;2-%23":       "10.1002/(SICI)1;2-%23",
		"https://doi.org/10.1000%2F182":               "10.1000/182",
		"https://doi.org/10.1000/a/./b":               "10.1000/a/.%2Fb",
		"https://doi.org/10.1000/a/../b":              "10.1000/a/..%2Fb",
		"https://doi.org/10.1000/../../b":             "10.1000/..%2F..%2Fb",
		"https://doi.org/10.1000/a/..":                "10.1000/a%2F..",
		"https://doi.org/10.1000/.":                   "10.1000%2F.",
	} {
		if r := c.Check(context.Background(), link); r.Class != OK || r.Via != "doi" {
			t.Errorf("%s: %+v", link, r)
		}
		if got != "/api/handles/"+want {
			t.Errorf("%s: sent %s, want /api/handles/%s", link, got, want)
		}
	}
}

// A link url.Parse refuses is left to the ordinary GET, which reports it.
func TestUnparsableLinkIsLeftToTheOrdinaryGET(t *testing.T) {
	const link = "https://doi.org/10.1000/%zz"
	defer func() {
		if v := recover(); v != nil {
			t.Errorf("doiProbe(%q) did not return: %v", link, v)
		}
	}()
	if p, ok := doiProbe(link, "http://base"); ok || p != "" {
		t.Errorf("doiProbe(%q) = %q, %v", link, p, ok)
	}
}

func TestWhatIsNotADOILink(t *testing.T) {
	for _, link := range []string{
		"https://doi.org/", "https://doi.org/help.html", "https://www.doi.org/factsheets/DOIProxy.html",
		"https://doi.org/10.1000", "https://doi.org/10.1000/", "https://doi.org/api/handles/10.1000/182",
		"https://doi.org.example.com/10.1000/182", "https://notdoi.org/10.1000/182", "https://a.doi.org/10.1000/182",
		"https://doi.org:8443/10.1000/182", "https://doi.org@evil.dev/10.1000/182", "ftp://doi.org/10.1000/182",
	} {
		if p, ok := doiProbe(link, "http://base"); ok {
			t.Errorf("%s is not a DOI link, got %s", link, p)
		}
	}
}

func TestTokenNeverReachesTheDOIHost(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	note := func(r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, r.Header.Get("Authorization"))
	}
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		note(r)
		w.Write([]byte(doiOK))
	}))
	defer elsewhere.Close()
	doi := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		note(r)
		switch r.URL.Path {
		case "/api/handles/10.1000/same":
			http.Redirect(w, r, "/api/handles/10.1000/182", http.StatusFound)
		case "/api/handles/10.1000/away":
			http.Redirect(w, r, elsewhere.URL, http.StatusFound)
		default:
			w.Write([]byte(doiOK))
		}
	}))
	defer doi.Close()
	tok := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tok, []byte("ghs_SECRET"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := drive(t, "http://unused", "https://doi.org/10.1000/same https://dx.doi.org/10.1000/away\n",
		"--doi-url", doi.URL+"/", "--token-file", tok)
	if code != 0 || !strings.Contains(out, "ok    200  https://doi.org/10.1000/same  (doi)") {
		t.Fatalf("code %d\n%s%s", code, out, errOut)
	}
	if len(seen) != 4 {
		t.Fatalf("%d requests", len(seen))
	}
	for _, a := range seen {
		if a != "" {
			t.Fatalf("Authorization %q reached a DOI request", a)
		}
	}
}

func TestDOIFailuresSayWhyAndExitAsTheContractSays(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/handles/10.1000/gone":
			w.WriteHeader(404)
			w.Write([]byte(`{"responseCode":100}`))
		case "/api/handles/10.1000/empty":
			w.Write([]byte(`{"responseCode":200}`))
		default:
			w.WriteHeader(503)
		}
	}))
	defer srv.Close()
	code, out, _ := drive(t, "http://unused", "https://doi.org/10.1000/gone https://doi.org/10.1000/empty\n", "--doi-url", srv.URL)
	if code != 1 || !strings.Contains(out, "DEAD  404  https://doi.org/10.1000/gone  (doi: DOI not found)") ||
		!strings.Contains(out, "DEAD  200  https://doi.org/10.1000/empty  (doi: DOI is registered but has no URL value)") {
		t.Fatalf("code %d\n%s", code, out)
	}
	code, out, _ = drive(t, "http://unused", "https://doi.org/10.1000/busy\n", "--doi-url", srv.URL)
	if code != 2 || !strings.Contains(out, "FLAKY 503") {
		t.Fatalf("code %d\n%s", code, out)
	}
}

func FuzzDOIProbe(f *testing.F) {
	for _, s := range []string{
		"https://doi.org/10.1000/182", "https://dx.doi.org/10.1000/a%2F..%2F%23?q#f",
		"https://www.doi.org/10.1002/(SICI)1097-4636(199706)35:4%3C433::AID-JBM1%3E3.0.CO;2-M",
		"https://doi.org/10.1000/é %", "https://doi.org.example.com/10.1/x",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		const base = "http://base"
		target, ok := doiProbe(raw, base)
		if !ok {
			return
		}
		path := strings.TrimPrefix(target, base)
		rest, found := strings.CutPrefix(path, "/api/handles/10.")
		if !found || strings.ContainsAny(rest, "?# \"<>{}^[]`|\\+") {
			t.Fatalf("%q: unsafe path %q", raw, path)
		}
		for _, s := range strings.Split(path, "/") {
			if s == "." || s == ".." {
				t.Fatalf("%q: dot segment in %q", raw, path)
			}
		}
		u, _ := url.Parse(raw)
		if dec, err := url.PathUnescape(path); err != nil || dec != "/api/handles/"+strings.TrimPrefix(u.Path, "/") {
			t.Fatalf("%q: %q decodes to %q", raw, path, dec)
		}
		req, err := http.NewRequest(http.MethodGet, target, nil)
		if err != nil || req.URL.RequestURI() != path {
			t.Fatalf("%q: sent %v, built %q", raw, req, path)
		}
	})
}
