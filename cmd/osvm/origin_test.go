package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gophercloud/gophercloud/v2"
)

const nextPage = "/compute/v2.1/servers/detail?marker=QUERYSECRET"

func serversPage(next string) string {
	return `{"servers":[{"id":"s1","name":"vm","status":"ACTIVE"}],"servers_links":[{"rel":"next","href":"` + next + `"}]}`
}

// versioned gives each service a path which names its version, so that
// gophercloud asks nothing before the test does.
var versioned = []struct{ kind, path string }{{"compute", "/v2.1/"}, {"network", "/v2.0/"}, {"image", "/v2/"}, {"volumev3", "/v3/p1/"}}

// wantNotListed is wantRefused for the guard's own refusal.
func wantNotListed(t *testing.T, err error, got func() []http.Header) {
	t.Helper()
	wantRefused(t, err, got)
	if !strings.Contains(err.Error(), "nor an endpoint of the catalog") {
		t.Errorf("the refusal does not say why: %v", err)
	}
}

func TestNextLinkOnAnotherOrigin(t *testing.T) {
	f := newFake(t)
	other, got := elsewhere(t)
	f.serversBody = serversPage(other.URL + nextPage)
	wantNotListed(t, inventory(context.Background(), "test", io.Discard), got)
}

// A next link of the same origin is followed, with the token.
func TestNextLinkOnTheSameOrigin(t *testing.T) {
	f := newFake(t)
	f.serversBody = serversPage(f.srv.URL + "/compute/v2.1/servers/detail?marker=s1")
	second := 0
	f.override = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Query().Get("marker") != "s1" {
			return false
		}
		if r.Header.Get("X-Auth-Token") != "" {
			second++
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"servers":[]}`)
		return true
	}
	if err := inventory(context.Background(), "test", io.Discard); err != nil {
		t.Fatal(err)
	}
	if second != 1 {
		t.Errorf("the second page was asked %d times", second)
	}
}

// cloudsFile writes a one-entry clouds.yaml for the identity endpoint auth.
func cloudsFile(t *testing.T, auth string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "clouds.yaml")
	yml := fmt.Sprintf("clouds:\n  test:\n    auth:\n      auth_url: %s\n      username: u\n      password: not-a-real-password\n      project_name: demo\n      user_domain_name: Default\n      project_domain_name: Default\n", auth)
	if err := os.WriteFile(p, []byte(yml), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OS_CLIENT_CONFIG_FILE", p)
}

// ask sends a request with the token of a signed-in client.
func ask(c *clients, to string) error {
	_, err := c.provider.Request(context.Background(), "GET", to, &gophercloud.RequestOpts{OkCodes: []int{200}})
	return err
}

// Every endpoint of the catalog is accepted, whatever its interface or region,
// and an unreadable one allows nothing.
func TestEveryCatalogOriginIsAccepted(t *testing.T) {
	public, gotPublic := elsewhere(t)
	internal, gotInternal := elsewhere(t)
	unlisted, gotUnlisted := elsewhere(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Subject-Token", "fake-token-value")
		w.WriteHeader(http.StatusCreated)
		var cat []string
		for _, v := range versioned {
			cat = append(cat, fmt.Sprintf(`{"type":%q,"endpoints":[{"interface":"public","url":%q},{"interface":"internal","region":"Other","url":%q},{"interface":"admin","url":"://broken"}]}`,
				v.kind, public.URL+v.path, internal.URL+v.path))
		}
		_, _ = fmt.Fprintf(w, `{"token":{"expires_at":"2099-01-01T00:00:00.000000Z","catalog":[%s]}}`, strings.Join(cat, ","))
	}))
	t.Cleanup(srv.Close)
	cloudsFile(t, srv.URL+"/v3")
	c, err := connect(context.Background(), "test")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []*httptest.Server{public, internal} {
		if err := ask(c, s.URL+"/x"); err != nil {
			t.Errorf("a catalog origin is refused: %v", err)
		}
	}
	if len(gotPublic()) != 1 || len(gotInternal()) != 1 {
		t.Errorf("requests: %d and %d", len(gotPublic()), len(gotInternal()))
	}
	wantNotListed(t, ask(c, unlisted.URL+"/x?temp_url_sig=QUERYSECRET"), gotUnlisted)
}

// The identity v2 catalog counts too.
func TestIdentityV2CatalogOrigins(t *testing.T) {
	public, gotPublic := elsewhere(t)
	internal, gotInternal := elsewhere(t)
	admin, gotAdmin := elsewhere(t)
	unlisted, gotUnlisted := elsewhere(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var cat []string
		for _, v := range versioned {
			cat = append(cat, fmt.Sprintf(`{"type":%q,"endpoints":[{"publicURL":%q,"internalURL":%q,"adminURL":%q}]}`,
				v.kind, public.URL+v.path, internal.URL+v.path, admin.URL+v.path))
		}
		_, _ = fmt.Fprintf(w, `{"access":{"token":{"id":"fake-token-value","expires":"2099-01-01T00:00:00Z","tenant":{"id":"p1"}},"serviceCatalog":[%s]}}`, strings.Join(cat, ","))
	}))
	t.Cleanup(srv.Close)
	cloudsFile(t, srv.URL+"/v2.0")
	c, err := connect(context.Background(), "test")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []*httptest.Server{public, internal, admin} {
		if err := ask(c, s.URL+"/x"); err != nil {
			t.Errorf("a catalog origin is refused: %v", err)
		}
	}
	if len(gotPublic()) != 1 || len(gotInternal()) != 1 || len(gotAdmin()) != 1 {
		t.Errorf("requests: %d, %d and %d", len(gotPublic()), len(gotInternal()), len(gotAdmin()))
	}
	wantNotListed(t, ask(c, unlisted.URL+"/x"), gotUnlisted)
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// An https service naming an http next link is refused before anything leaves.
func TestHTTPNextLinkOfAnHTTPSService(t *testing.T) {
	var sent []string
	g := &originGuard{next: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		sent = append(sent, r.URL.String())
		return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
	}), signedIn: true, identity: url.URL{Scheme: "https", Host: "id.example"}, endpoints: []url.URL{{Scheme: "https", Host: "cloud.example"}}}
	client := &http.Client{Transport: g}
	get := func(to, header string) error {
		r, err := http.NewRequest("GET", to, nil)
		if err != nil {
			t.Fatal(err)
		}
		if header != "" {
			r.Header.Set(header, "fake-token-value")
		}
		res, err := client.Do(r)
		if err != nil {
			return quietError(err)
		}
		return res.Body.Close()
	}
	for _, header := range []string{"X-Auth-Token", "X-Subject-Token"} {
		err := get("http://cloud.example/v2.1/servers?marker=QUERYSECRET", header)
		if err == nil || !strings.Contains(err.Error(), "http://cloud.example refused") || !strings.Contains(err.Error(), "https links") {
			t.Errorf("%s: %v", header, err)
		} else if strings.Contains(err.Error(), "QUERYSECRET") {
			t.Errorf("the refusal quotes the query: %v", err)
		}
	}
	if len(sent) != 0 {
		t.Fatalf("sent: %v", sent)
	}
	for _, c := range [][2]string{{"https://cloud.example/a", "X-Auth-Token"}, {"https://id.example/a", "X-Auth-Token"}, {"https://public.example/a", ""}} {
		if err := get(c[0], c[1]); err != nil {
			t.Errorf("%s: %v", c[0], err)
		}
	}
	if len(sent) != 3 {
		t.Errorf("sent: %v", sent)
	}
}

type closeCounter struct {
	io.Reader
	n int
}

func (c *closeCounter) Close() error { c.n++; return nil }

// A refused request has its body closed, as RoundTripper requires.
func TestRefusalClosesTheBody(t *testing.T) {
	body := &closeCounter{Reader: strings.NewReader("x")}
	r, err := http.NewRequest("POST", "http://elsewhere.example/", body)
	if err != nil {
		t.Fatal(err)
	}
	g := &originGuard{}
	if _, err := g.RoundTrip(r); err == nil || body.n != 1 {
		t.Errorf("closed %d times, %v", body.n, err)
	}
}

// Before the catalog is known nothing leaves the origin of auth_url, not even
// the password to an address the version document names.
func TestSignInStaysOnTheAuthURL(t *testing.T) {
	other, got := elsewhere(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"versions":{"values":[{"id":"v3.14","status":"stable","links":[{"rel":"self","href":"`+other.URL+`/v3/"}]}]}}`)
	}))
	t.Cleanup(srv.Close)
	cloudsFile(t, srv.URL)
	_, err := connect(context.Background(), "test")
	if len(got()) != 0 {
		t.Fatalf("the other origin received %v", got())
	}
	if err == nil || !strings.Contains(err.Error(), "sign-in stays on the origin of auth_url") {
		t.Errorf("err = %v", err)
	}
}

// Signing in again, after the token expired, goes through the same guard.
func TestReauthenticationKeepsTheGuard(t *testing.T) {
	f := newFake(t)
	other, got := elsewhere(t)
	refused := false
	f.override = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/x" {
			return false
		}
		if !refused {
			refused = true
			w.WriteHeader(http.StatusUnauthorized)
			return true
		}
		_, _ = io.WriteString(w, "{}")
		return true
	}
	c, err := connect(context.Background(), "test")
	if err != nil {
		t.Fatal(err)
	}
	if err := ask(c, f.srv.URL+"/x"); err != nil {
		t.Fatal(err)
	}
	if n := f.callCount("POST /v3/auth/tokens"); n != 2 {
		t.Errorf("sign-ins: %d", n)
	}
	wantNotListed(t, ask(c, other.URL+"/x"), got)
}

// A transport error quotes neither the query nor an unreadable Location.
func TestTransportErrorsQuoteNoQuery(t *testing.T) {
	f := newFake(t)
	f.override = func(w http.ResponseWriter, r *http.Request) bool {
		switch r.URL.Path {
		case "/dropped":
			http.Redirect(w, r, "/end?temp_url_sig=QUERYSECRET", http.StatusFound)
		case "/end":
			panic(http.ErrAbortHandler)
		case "/garbled":
			w.Header().Set("Location", "http://[::1?temp_url_sig=QUERYSECRET")
			w.WriteHeader(http.StatusFound)
		default:
			return false
		}
		return true
	}
	c, err := connect(context.Background(), "test")
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{"/dropped?marker=QUERYSECRET": "/end", "/garbled?marker=QUERYSECRET": "unreadable Location header"} {
		err := ask(c, f.srv.URL+path)
		var ue *url.Error
		if !errors.As(err, &ue) || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", path, err)
		} else if strings.Contains(err.Error(), "QUERYSECRET") {
			t.Errorf("%s quotes the query: %v", path, err)
		}
	}
}
