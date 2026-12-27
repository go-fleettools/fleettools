package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/gophercloud/gophercloud/v2"
)

// elsewhere is a second origin which records every request it receives.
func elsewhere(t *testing.T) (*httptest.Server, func() []http.Header) {
	t.Helper()
	var mu sync.Mutex
	var got []http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, r.Header.Clone())
		_, _ = io.WriteString(w, `{}`)
	}))
	t.Cleanup(srv.Close)
	return srv, func() []http.Header {
		mu.Lock()
		defer mu.Unlock()
		return got
	}
}

// sendingAway makes the fake cloud answer code for the paths pick chooses, with
// a Location on the other origin and, as net/http's own Redirect does, the URL
// in the body too.
func sendingAway(f *fakeCloud, code int, to string, pick func(*http.Request) bool) {
	next := f.srv.Config.Handler
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if pick(r) {
			loc := to + r.URL.Path + "?temp_url_sig=QUERYSECRET"
			w.Header().Set("Location", loc)
			w.WriteHeader(code)
			_, _ = io.WriteString(w, "moved to "+loc)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// signedIn picks the requests which carry the token outside keystone, so that
// signing in itself passes.
func signedIn(r *http.Request) bool {
	return !strings.HasPrefix(r.URL.Path, "/v3") && r.Header.Get("X-Auth-Token") != ""
}

func wantRefused(t *testing.T, err error, got func() []http.Header) {
	t.Helper()
	if n := len(got()); n != 0 {
		t.Errorf("the other origin received %d request(s), token %q %v", n, got()[0].Get("X-Auth-Token"), got()[0])
	}
	if err == nil {
		t.Fatal("a redirect to another origin passed")
	}
	for _, leak := range []string{"QUERYSECRET", "fake-token-value"} {
		if strings.Contains(err.Error(), leak) {
			t.Errorf("the error quotes %q: %v", leak, err)
		}
	}
}

// No client osvm signs in with sends a request to another origin.
func TestNoClientFollowsAnotherOrigin(t *testing.T) {
	for name, dial := range map[string]func(context.Context, string) (*clients, error){
		"connect": connect,
		"bounded": connectBounded,
		"screen":  connectScreen,
		"storage": func(ctx context.Context, cloud string) (*clients, error) {
			s, err := connectStorage(ctx, cloud)
			if err != nil {
				return nil, err
			}
			return s.c, nil
		},
	} {
		for _, code := range []int{301, 302, 303, 307, 308} {
			t.Run(name+" "+http.StatusText(code), func(t *testing.T) {
				var f *fakeCloud
				if name == "storage" {
					f, _ = newStore(t)
				} else {
					f = newFake(t)
				}
				other, got := elsewhere(t)
				sendingAway(f, code, other.URL, func(r *http.Request) bool { return r.URL.Path == "/x" })
				c, err := dial(context.Background(), "test")
				if err != nil {
					t.Fatal(err)
				}
				_, err = c.provider.Request(context.Background(), "GET", f.srv.URL+"/x", &gophercloud.RequestOpts{OkCodes: []int{200}})
				wantRefused(t, err, got)
				if !strings.Contains(err.Error(), "leaves the origin") {
					t.Errorf("the refusal does not say why: %v", err)
				}
			})
		}
	}
}

// The same through commands, one per kind of client.
func TestCommandsDoNotFollowAnotherOrigin(t *testing.T) {
	t.Run("inventory", func(t *testing.T) {
		f := newFake(t)
		other, got := elsewhere(t)
		sendingAway(f, 302, other.URL, signedIn)
		err := inventory(context.Background(), "test", io.Discard)
		wantRefused(t, err, got)
	})
	t.Run("bucket list", func(t *testing.T) {
		f, _ := newStore(t)
		other, got := elsewhere(t)
		sendingAway(f, 302, other.URL, signedIn)
		_, err := osvmT("bucket", "list")
		wantRefused(t, err, got)
	})
}

// The sign-in sends the password in its body, which a 307 replays.
func TestSignInDoesNotFollowAnotherOrigin(t *testing.T) {
	for name, dial := range map[string]func(context.Context, string) (*clients, error){"connect": connect, "bounded": connectBounded} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			other, got := elsewhere(t)
			sendingAway(f, 307, other.URL, func(r *http.Request) bool { return r.Method == http.MethodPost })
			_, err := dial(context.Background(), "test")
			wantRefused(t, err, got)
		})
	}
}

func TestSameOrigin(t *testing.T) {
	for _, c := range []struct {
		a, b string
		same bool
	}{
		{"https://h/a", "https://h/b?c=d", true},
		{"https://h/a", "https://H:443/b", true},
		{"http://h:80/a", "http://h/b", true},
		{"https://h/a", "http://h/a", false},
		{"https://h:80/a", "http://h/a", false},
		{"http://h/a", "https://h/a", false},
		{"https://h/a", "https://other/a", false},
		{"https://h/a", "https://sub.h/a", false},
		{"https://h/a", "https://h:8443/a", false},
	} {
		a, err := url.Parse(c.a)
		if err != nil {
			t.Fatal(err)
		}
		b, err := url.Parse(c.b)
		if err != nil {
			t.Fatal(err)
		}
		if got := sameOrigin(a, b); got != c.same {
			t.Errorf("sameOrigin(%s, %s) = %v", c.a, c.b, got)
		}
	}
}

// A redirect on the same origin is followed for a read, up to the limit, and the
// limit's refusal quotes no redirect URL either.
func TestSameOriginRedirects(t *testing.T) {
	f := newFake(t)
	hops := 0
	next := f.srv.Config.Handler
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/once":
			http.Redirect(w, r, "/end", http.StatusFound)
		case "/end":
			_, _ = io.WriteString(w, "{}")
		case "/loop":
			hops++
			http.Redirect(w, r, "/loop?temp_url_sig=QUERYSECRET", http.StatusFound)
		default:
			next.ServeHTTP(w, r)
		}
	})
	for name, dial := range map[string]func(context.Context, string) (*clients, error){"connect": connect, "bounded": connectBounded} {
		c, err := dial(context.Background(), "test")
		if err != nil {
			t.Fatal(err)
		}
		get := func(p string) error {
			_, err := c.provider.Request(context.Background(), "GET", f.srv.URL+p, &gophercloud.RequestOpts{OkCodes: []int{200}})
			return err
		}
		if err := get("/once"); err != nil {
			t.Errorf("%s: same origin: %v", name, err)
		}
		hops = 0
		err = get("/loop")
		if err == nil || hops != 10 || strings.Contains(err.Error(), "QUERYSECRET") {
			t.Errorf("%s: loop: %d requests, %v", name, hops, err)
		}
	}
}
