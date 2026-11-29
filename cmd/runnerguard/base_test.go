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
	hit := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("a request reached %s with auth %q", r.Host, r.Header.Get("Authorization"))
	})
	tls := httptest.NewTLSServer(hit)
	t.Cleanup(tls.Close)
	plain := httptest.NewServer(hit)
	t.Cleanup(plain.Close)
	host := strings.TrimPrefix(plain.URL, "http://")
	for _, base := range []string{tls.URL, "http://127.0.0.1:1@" + host} {
		_, code, err := driveErr(t, base, "o")
		if code == 0 || err == nil {
			t.Errorf("base %q accepted", base)
			continue
		}
		if !strings.Contains(err.Error(), "127.0.0.1") {
			t.Errorf("base %q: refusal does not name the host: %v", base, err)
		}
	}
}

func TestAllowHostFlagAdmitsOnlyTheNamedHost(t *testing.T) {
	// The named host passes the check, so the run goes on to the network;
	// a host that is not named is refused with its name.
	_, _, err := driveErr(t, "https://evil.example", "--allow-host", "ghe.corp.example", "o")
	if err == nil || !strings.Contains(err.Error(), "evil.example") {
		t.Fatalf("not-named host: %v", err)
	}
}
