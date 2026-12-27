package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/gophercloud/gophercloud/v2"
	tokens2 "github.com/gophercloud/gophercloud/v2/openstack/identity/v2/tokens"
	"github.com/gophercloud/gophercloud/v2/openstack/identity/v3/tokens"
)

// originGuard is the transport of every signed-in client: it decides where a
// request may go before anything leaves. keepOrigin judges redirects only; a
// listing's next link or an identity version document name their URL in a body,
// and the request for it is a new one.
//
// During sign-in every request stays on the origin of auth_url. Once the catalog
// is known, a request carrying the token may also go to the origin of any of its
// endpoints.
type originGuard struct {
	next      http.RoundTripper
	identity  url.URL
	signedIn  bool
	endpoints []url.URL
}

// learn records the endpoints of the catalog which came with the token.
func (g *originGuard) learn(result gophercloud.AuthResult) {
	g.signedIn = true
	var urls []string
	switch r := result.(type) {
	case tokens.CreateResult:
		if catalog, err := r.ExtractServiceCatalog(); err == nil {
			for _, entry := range catalog.Entries {
				for _, e := range entry.Endpoints {
					urls = append(urls, e.URL)
				}
			}
		}
	case tokens2.CreateResult:
		if catalog, err := r.ExtractServiceCatalog(); err == nil {
			for _, entry := range catalog.Entries {
				for _, e := range entry.Endpoints {
					urls = append(urls, e.PublicURL, e.InternalURL, e.AdminURL)
				}
			}
		}
	}
	for _, s := range urls {
		// An unreadable URL gives a value which is no request's origin.
		var u url.URL
		_ = u.UnmarshalBinary([]byte(s))
		g.endpoints = append(g.endpoints, u)
	}
}

func (g *originGuard) allows(r *http.Request) bool {
	if g.signedIn && r.Header.Get("X-Auth-Token") == "" && r.Header.Get("X-Subject-Token") == "" {
		return true
	}
	if sameOrigin(&g.identity, r.URL) {
		return true
	}
	for i := range g.endpoints {
		if sameOrigin(&g.endpoints[i], r.URL) {
			return true
		}
	}
	return false
}

// RoundTrip names the origin of a refused request and nothing else of its URL.
func (g *originGuard) RoundTrip(r *http.Request) (*http.Response, error) {
	if g.allows(r) {
		return g.next.RoundTrip(r)
	}
	if r.Body != nil {
		_ = r.Body.Close()
	}
	why := "it is neither the identity endpoint nor an endpoint of the catalog (a service reached over https must publish https links)"
	if !g.signedIn {
		why = "sign-in stays on the origin of auth_url (give auth_url with its /v3 suffix if the identity service advertises another address)"
	}
	return nil, fmt.Errorf("request to %s://%s refused: %s", r.URL.Scheme, r.URL.Host, why)
}

// quietError takes the query, and an unreadable Location, out of a transport
// error: net/http quotes both. An error which wraps one is left whole.
func quietError(err error) error {
	ue, ok := err.(*url.Error)
	if !ok {
		return err
	}
	cause := ue.Err
	if strings.HasPrefix(cause.Error(), "failed to parse Location header") {
		cause = errors.New("the redirect has an unreadable Location header")
	}
	bare, _, _ := strings.Cut(ue.URL, "?")
	return &url.Error{Op: ue.Op, URL: bare, Err: cause}
}

// quietRetry is the RetryFunc of every signed-in client. It retries nothing: it
// is the one place gophercloud hands every transport error to.
func quietRetry(_ context.Context, _, _ string, _ *gophercloud.RequestOpts, err error, _ uint) error {
	return quietError(err)
}

// guardOrigins installs the guard and the error filter, before the sign-in.
func guardOrigins(pc *gophercloud.ProviderClient) *originGuard {
	g := &originGuard{next: pc.HTTPClient.Transport}
	if g.next == nil {
		g.next = http.DefaultTransport
	}
	// NewClient has parsed it already.
	_ = g.identity.UnmarshalBinary([]byte(pc.IdentityEndpoint))
	pc.HTTPClient.Transport = g
	pc.RetryFunc = quietRetry
	return g
}
