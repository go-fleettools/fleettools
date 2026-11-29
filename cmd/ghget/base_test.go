package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A refused base must refuse before any request: the server fails the test if
// it is reached, and the refusal names the host.
func TestNonAllowedBaseSendsNothing(t *testing.T) {
	hit := func(t *testing.T) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			t.Errorf("a request reached %s with auth %q", r.Host, r.Header.Get("Authorization"))
		})
	}
	tls := httptest.NewTLSServer(hit(t))
	t.Cleanup(tls.Close)
	plain := httptest.NewServer(hit(t))
	t.Cleanup(plain.Close)
	host := strings.TrimPrefix(plain.URL, "http://")
	for _, base := range []string{tls.URL, "http://127.0.0.1:1@" + host} {
		code, _, errOut := do(t, "--base", base, "--token-file", tokFile(t, 0o600), "orgs/o/x")
		if code == 0 {
			t.Errorf("base %q accepted", base)
		}
		if !strings.Contains(errOut, "127.0.0.1") && !strings.Contains(errOut, "not in --allow-host") {
			t.Errorf("base %q: refusal does not name the host: %q", base, errOut)
		}
	}
}
