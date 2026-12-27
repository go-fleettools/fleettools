package main

import (
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// sameOrigin says whether two URLs name the same scheme, host and port.
func sameOrigin(a, b *url.URL) bool {
	port := func(u *url.URL) string {
		switch {
		case u.Port() != "":
			return u.Port()
		case u.Scheme == "https":
			return "443"
		}
		return "80"
	}
	return a.Scheme == b.Scheme && strings.EqualFold(a.Hostname(), b.Hostname()) && port(a) == port(b)
}

// keepOrigin is the redirect policy of every signed-in client. net/http knows
// nothing of X-Auth-Token and copies it to wherever Location points; gophercloud
// strips it only for a client with no policy of its own, and even then follows,
// replaying the password of a sign-in after a 307. So no redirect leaves the
// origin first asked. next is the client's own policy (nil: net/http's limit of
// ten).
//
// A refusal returns the redirect answer itself: an error would make net/http
// quote the target URL with its query. The body is replaced for the same reason.
func keepOrigin(next func(*http.Request, []*http.Request) error) func(*http.Request, []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		var err error
		switch {
		case !sameOrigin(via[0].URL, req.URL):
			err = errors.New("it leaves the origin of the request")
		case next != nil:
			err = next(req, via)
		case len(via) >= 10:
			err = errors.New("stopped after 10 redirects")
		}
		if err == nil {
			return nil
		}
		why := "redirect refused: " + err.Error()
		if errors.Is(err, http.ErrUseLastResponse) {
			why = "redirect not followed"
		}
		// req.Response is the answer which asked for the redirect.
		_ = req.Response.Body.Close()
		req.Response.Body = io.NopCloser(strings.NewReader(why))
		return http.ErrUseLastResponse
	}
}
