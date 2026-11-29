package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCheckBase(t *testing.T) {
	for _, c := range []struct {
		base  string
		allow []string
		ok    bool
	}{
		{"https://api.github.com", nil, true},
		{"https://API.github.com/", nil, true},
		{"https://api.github.com:443", nil, true},
		{"https://evil.example", nil, false},
		{"https://api.github.com.evil.example", nil, false},
		{"https://api.github.com:8443", nil, false},
		{"https://api.github.com@evil.example", nil, false},
		{"https://user:pw@api.github.com", nil, false},
		{"http://api.github.com", nil, false},
		{"https://ghe.corp.example/api/v3", []string{"ghe.corp.example"}, true},
		{"https://GHE.corp.example/api/v3", []string{"ghe.corp.example"}, true},
		{"https://ghe.corp.example/api/v3", []string{"other.example"}, false},
		{"http://127.0.0.1:8080", nil, true},
		{"http://[::1]:8080", nil, true},
		{"http://127.0.0.1", nil, false},
		{"http://127.0.0.1:1@evil.example/", nil, false},
		{"http://127.0.0.1.evil.example:80", nil, false},
		{"ftp://api.github.com", nil, false},
		{"", nil, false},
		{"https://", nil, false},
		{"https://api.github.com%zz", nil, false},
	} {
		err := checkBase(c.base, c.allow)
		if (err == nil) != c.ok {
			t.Errorf("checkBase(%q, %v) = %v, want ok=%v", c.base, c.allow, err, c.ok)
		}
	}
}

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
