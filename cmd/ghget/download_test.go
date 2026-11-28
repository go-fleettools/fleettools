package main

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// twoHosts returns an API server that redirects to a second server (a
// different host:port), and the records of both.
func twoHosts(t *testing.T, second func(w http.ResponseWriter, q *http.Request)) (api string, apiRec, secRec *rec) {
	t.Helper()
	allowLoopbackHTTP = true
	t.Cleanup(func() { allowLoopbackHTTP = false })
	sec, secRec := server(t, second)
	a, apiRec := server(t, func(w http.ResponseWriter, q *http.Request) {
		http.Redirect(w, q, sec.URL+"/signed?sig=abc", http.StatusFound)
	})
	return a.URL, apiRec, secRec
}

func entries(t *testing.T, dir string) []string {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var n []string
	for _, e := range es {
		n = append(n, e.Name())
	}
	return n
}

func TestDownloadDropsTokenOnRedirect(t *testing.T) {
	api, apiRec, secRec := twoHosts(t, func(w http.ResponseWriter, q *http.Request) { fmt.Fprint(w, "LOG BODY") })
	dir := t.TempDir()
	out := filepath.Join(dir, "job.log")
	code, _, e := do(t, "--base", api, "--token-file", tokFile(t, 0o600), "--output", out, "repos/o/r/actions/jobs/1/logs")
	if code != 0 {
		t.Fatalf("code %d: %s", code, e)
	}
	if b, _ := os.ReadFile(out); string(b) != "LOG BODY" {
		t.Fatalf("body %q", b)
	}
	if apiRec.auths[0] != "Bearer "+tok {
		t.Fatalf("first hop auth %q", apiRec.auths[0])
	}
	if len(secRec.auths) != 1 || secRec.auths[0] != "" {
		t.Fatalf("second host got auth %q", secRec.auths)
	}
	if strings.Contains(e, tok) {
		t.Fatal("token printed")
	}
	if got := entries(t, dir); len(got) != 1 {
		t.Fatalf("leftovers %v", got)
	}
}

func TestDefaultModeRefusesRedirectWithCause(t *testing.T) {
	api, _, secRec := twoHosts(t, func(w http.ResponseWriter, q *http.Request) { fmt.Fprint(w, "x") })
	code, out, e := do(t, "--base", api, "--token-file", tokFile(t, 0o600), "repos/o/r/actions/jobs/1/logs")
	if code != exitRedirect || out != "" || !strings.Contains(e, "redirect refused") {
		t.Fatalf("code %d out %q err %q", code, out, e)
	}
	if len(secRec.auths) != 0 {
		t.Fatal("redirect was followed")
	}
}

func TestRedirectWithoutLocation(t *testing.T) {
	s, _ := server(t, func(w http.ResponseWriter, q *http.Request) { w.WriteHeader(http.StatusFound) })
	f := tokFile(t, 0o600)
	code, _, e := do(t, "--base", s.URL, "--token-file", f, "x")
	if code != exitRedirect || !strings.Contains(e, "without a Location") {
		t.Fatalf("default: %d %q", code, e)
	}
	out := filepath.Join(t.TempDir(), "o")
	code, _, e = do(t, "--base", s.URL, "--token-file", f, "--output", out, "x")
	if code != exitRedirect || !strings.Contains(e, "without a Location") {
		t.Fatalf("download: %d %q", code, e)
	}
	if _, err := os.Stat(out); err == nil {
		t.Fatal("empty output file left")
	}
}

func TestDownloadRefusesHTTPDowngrade(t *testing.T) {
	sec, secRec := server(t, func(w http.ResponseWriter, q *http.Request) { fmt.Fprint(w, "x") })
	a, _ := server(t, func(w http.ResponseWriter, q *http.Request) { http.Redirect(w, q, sec.URL, http.StatusFound) })
	// allowLoopbackHTTP stays false: the program's own rule, https only.
	dir := t.TempDir()
	code, _, e := do(t, "--base", a.URL, "--token-file", tokFile(t, 0o600), "--output", filepath.Join(dir, "o"), "x")
	if code != exitRedirect || !strings.Contains(e, "leaves https") {
		t.Fatalf("%d %q", code, e)
	}
	if len(secRec.auths) != 0 || len(entries(t, dir)) != 0 {
		t.Fatal("downgraded redirect was followed or left a file")
	}
}

func TestDownloadHopBound(t *testing.T) {
	allowLoopbackHTTP = true
	t.Cleanup(func() { allowLoopbackHTTP = false })
	n := 0
	s, _ := server(t, func(w http.ResponseWriter, q *http.Request) {
		n++
		http.Redirect(w, q, fmt.Sprintf("/hop%d", n), http.StatusFound)
	})
	dir := t.TempDir()
	code, _, e := do(t, "--base", s.URL, "--token-file", tokFile(t, 0o600), "--output", filepath.Join(dir, "o"), "--max-hops", "2", "x")
	if code != exitHops || !strings.Contains(e, "redirect hops") {
		t.Fatalf("%d %q", code, e)
	}
	if n != 3 {
		t.Fatalf("%d requests for 2 allowed hops", n)
	}
	if len(entries(t, dir)) != 0 {
		t.Fatal("file left")
	}
}

func TestDownloadCap(t *testing.T) {
	big := strings.Repeat("a", 1000)
	for name, h := range map[string]http.HandlerFunc{
		"content-length": func(w http.ResponseWriter, q *http.Request) { fmt.Fprint(w, big) },
		"chunked": func(w http.ResponseWriter, q *http.Request) {
			w.(http.Flusher).Flush() // no Content-Length
			fmt.Fprint(w, big)
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := server(t, h)
			dir := t.TempDir()
			code, _, e := do(t, "--base", s.URL, "--token-file", tokFile(t, 0o600), "--output", filepath.Join(dir, "o"), "--max-bytes", "100", "x")
			if code != exitCap || !strings.Contains(e, "max-bytes") {
				t.Fatalf("%d %q", code, e)
			}
			if got := entries(t, dir); len(got) != 0 {
				t.Fatalf("partial file left: %v", got)
			}
		})
	}
}

func TestDownloadNoOverwrite(t *testing.T) {
	s, r := server(t, func(w http.ResponseWriter, q *http.Request) { fmt.Fprint(w, "new") })
	dir := t.TempDir()
	out := filepath.Join(dir, "o")
	if err := os.WriteFile(out, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	f := tokFile(t, 0o600)
	code, _, e := do(t, "--base", s.URL, "--token-file", f, "--output", out, "x")
	if code != exitExists || !strings.Contains(e, "exists") {
		t.Fatalf("%d %q", code, e)
	}
	if b, _ := os.ReadFile(out); string(b) != "old" || len(r.auths) != 0 || len(entries(t, dir)) != 1 {
		t.Fatalf("file %q, %d requests, %v", b, len(r.auths), entries(t, dir))
	}
	if code, _, e = do(t, "--base", s.URL, "--token-file", f, "--output", out, "--force", "x"); code != 0 {
		t.Fatalf("force: %d %q", code, e)
	}
	if b, _ := os.ReadFile(out); string(b) != "new" || len(entries(t, dir)) != 1 {
		t.Fatalf("after force %q %v", b, entries(t, dir))
	}
}

func TestDownloadTruncatedBodyLeavesNoFile(t *testing.T) {
	s, _ := server(t, func(w http.ResponseWriter, q *http.Request) {
		w.Header().Set("Content-Length", "100")
		fmt.Fprint(w, "only ten b")
		panic(http.ErrAbortHandler)
	})
	dir := t.TempDir()
	code, _, _ := do(t, "--base", s.URL, "--token-file", tokFile(t, 0o600), "--output", filepath.Join(dir, "o"), "x")
	if code == 0 || len(entries(t, dir)) != 0 {
		t.Fatalf("code %d files %v", code, entries(t, dir))
	}
}

func TestDownloadErrorStatusLeavesNoFile(t *testing.T) {
	s, _ := server(t, func(w http.ResponseWriter, q *http.Request) { http.NotFound(w, q) })
	dir := t.TempDir()
	code, _, _ := do(t, "--base", s.URL, "--token-file", tokFile(t, 0o600), "--output", filepath.Join(dir, "o"), "x")
	if code != 3 || len(entries(t, dir)) != 0 {
		t.Fatalf("code %d files %v", code, entries(t, dir))
	}
}

func TestOutputExcludesPaginate(t *testing.T) {
	s, _ := server(t, func(w http.ResponseWriter, q *http.Request) {})
	code, _, _ := do(t, "--base", s.URL, "--token-file", tokFile(t, 0o600), "--output", filepath.Join(t.TempDir(), "o"), "--paginate", "x")
	if code != 2 {
		t.Fatalf("code %d", code)
	}
}
