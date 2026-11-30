package ghclient

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeGH struct {
	mu       sync.Mutex
	core     int // remaining the rate_limit endpoint reports
	graphql  int
	handler  func(w http.ResponseWriter, r *http.Request) bool // true: handled
	requests []string
	auth     map[string]bool
}

func (f *fakeGH) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.requests = append(f.requests, r.Method+" "+r.URL.RequestURI())
	if f.auth == nil {
		f.auth = map[string]bool{}
	}
	f.auth[r.Header.Get("Authorization")] = true
	f.mu.Unlock()
	if r.URL.Path == "/rate_limit" {
		fmt.Fprintf(w, `{"resources":{"core":{"remaining":%d},"graphql":{"remaining":%d}}}`, f.core, f.graphql)
		return
	}
	if f.handler != nil && f.handler(w, r) {
		return
	}
	w.Header().Set("X-RateLimit-Remaining", "4000")
	if r.URL.Path == "/graphql" {
		w.Header().Set("X-RateLimit-Resource", "graphql")
	} else {
		w.Header().Set("X-RateLimit-Resource", "core")
	}
	fmt.Fprint(w, `{"ok":true}`)
}

type harness struct {
	c      *Client
	f      *fakeGH
	now    time.Time
	sleeps []time.Duration
}

func newHarness(t *testing.T, f *fakeGH) *harness {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	h := &harness{f: f, now: time.Unix(1_000_000, 0)}
	c := New("SECRET-TOKEN", 1000)
	c.Base = srv.URL
	c.Sleep = func(d time.Duration) { h.sleeps = append(h.sleeps, d); h.now = h.now.Add(d) }
	c.Now = func() time.Time { return h.now }
	h.c = c
	return h
}

func TestDefaults(t *testing.T) {
	c := New("t", 7)
	if c.Base != APIBase || c.Reserve != 7 || c.WriteGap != time.Second || c.Backoff != time.Minute || c.Retries != 2 || c.HTTP == nil || c.Sleep == nil || c.Now == nil {
		t.Fatalf("%+v", c)
	}
}

func TestGetAnswersAndTokenOnlyInAuthorization(t *testing.T) {
	f := &fakeGH{core: 5000, graphql: 5000}
	h := newHarness(t, f)
	resp, err := h.c.Do("GET", "repos/o/r", nil)
	if err != nil || resp.Status != 200 || string(resp.Body) != `{"ok":true}` {
		t.Fatalf("%+v %v", resp, err)
	}
	if len(f.auth) != 1 || !f.auth["Bearer SECRET-TOKEN"] {
		t.Errorf("authorization seen: %v", f.auth)
	}
	if strings.Join(f.requests, ",") != "GET /rate_limit,GET /repos/o/r" {
		t.Errorf("requests %v", f.requests)
	}
	// The budget is read once, not per call.
	if _, err := h.c.Do("GET", "repos/o/r", nil); err != nil || len(f.requests) != 3 {
		t.Errorf("%v %v", err, f.requests)
	}
}

func TestA404IsAnAnswerNotAnError(t *testing.T) {
	f := &fakeGH{core: 5000, graphql: 5000, handler: func(w http.ResponseWriter, r *http.Request) bool {
		w.WriteHeader(404)
		fmt.Fprint(w, `{"message":"Not Found"}`)
		return true
	}}
	resp, err := newHarness(t, f).c.Do("GET", "repos/o/none", nil)
	if err != nil || resp.Status != 404 {
		t.Fatalf("%+v %v", resp, err)
	}
}

func TestStopsAtTheReservePerResource(t *testing.T) {
	// REST is spent, GraphQL is not: the GraphQL call goes through, the REST one is refused.
	f := &fakeGH{core: 1000, graphql: 4000}
	h := newHarness(t, f)
	if _, err := h.c.GraphQL("query{}", nil); err != nil {
		t.Fatalf("graphql with a graphql budget: %v", err)
	}
	_, err := h.c.Do("GET", "repos/o/r", nil)
	var re *ReserveError
	if !errors.Is(err, ErrReserve) || !errors.As(err, &re) || re.Resource != "core" || re.Left != 1000 || re.Reserve != 1000 {
		t.Fatalf("%v", err)
	}
	if !strings.Contains(err.Error(), "core budget reserve: 1000 left, 1000 reserved") {
		t.Errorf("message %q", err)
	}
	for _, r := range f.requests {
		if strings.Contains(r, "repos/o/r") {
			t.Errorf("the refused call was sent: %v", f.requests)
		}
	}
	// And the other way round.
	f2 := &fakeGH{core: 4000, graphql: 10}
	h2 := newHarness(t, f2)
	if _, err := h2.c.GraphQL("query{}", nil); !errors.Is(err, ErrReserve) || !strings.Contains(err.Error(), "graphql budget reserve") {
		t.Fatalf("%v", err)
	}
	if _, err := h2.c.Do("GET", "repos/o/r", nil); err != nil {
		t.Fatalf("rest with a rest budget: %v", err)
	}
}

func TestLearnsTheBudgetFromHeaders(t *testing.T) {
	f := &fakeGH{core: 5000, graphql: 5000, handler: func(w http.ResponseWriter, r *http.Request) bool {
		w.Header().Set("X-RateLimit-Remaining", "1000")
		w.Header().Set("X-RateLimit-Resource", "core")
		fmt.Fprint(w, `{}`)
		return true
	}}
	h := newHarness(t, f)
	if _, err := h.c.Do("GET", "repos/o/r", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.Do("GET", "repos/o/r", nil); !errors.Is(err, ErrReserve) {
		t.Fatalf("the second call must be refused: %v", err)
	}
	// A header naming another resource is charged to that one.
	f2 := &fakeGH{core: 5000, graphql: 5000, handler: func(w http.ResponseWriter, r *http.Request) bool {
		w.Header().Set("X-RateLimit-Remaining", "1")
		w.Header().Set("X-RateLimit-Resource", "search")
		fmt.Fprint(w, `{}`)
		return true
	}}
	h2 := newHarness(t, f2)
	for i := 0; i < 2; i++ {
		if _, err := h2.c.Do("GET", "repos/o/r", nil); err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
	}
	// A header that is not a number teaches nothing.
	f3 := &fakeGH{core: 5000, graphql: 5000, handler: func(w http.ResponseWriter, r *http.Request) bool {
		w.Header().Set("X-RateLimit-Remaining", "many")
		fmt.Fprint(w, `{}`)
		return true
	}}
	h3 := newHarness(t, f3)
	for i := 0; i < 2; i++ {
		if _, err := h3.c.Do("GET", "repos/o/r", nil); err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
	}
}

func TestPrimeFailuresAreUnreadAndRetried(t *testing.T) {
	for name, body := range map[string]string{
		"not json":       `<html>`,
		"no core":        `{"resources":{"graphql":{"remaining":5}}}`,
		"no graphql":     `{"resources":{"core":{"remaining":5}}}`,
		"null remaining": `{"resources":{"core":{"remaining":null},"graphql":{"remaining":5}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			bad := true
			f := &fakeGH{}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/rate_limit" && bad {
					fmt.Fprint(w, body)
					return
				}
				if r.URL.Path == "/rate_limit" {
					fmt.Fprint(w, `{"resources":{"core":{"remaining":5000},"graphql":{"remaining":5000}}}`)
					return
				}
				fmt.Fprint(w, `{}`)
			}))
			defer srv.Close()
			_ = f
			c := New("t", 1000)
			c.Base = srv.URL
			if _, err := c.Do("GET", "repos/o/r", nil); err == nil || !strings.Contains(err.Error(), "hourly budget") {
				t.Fatalf("%v", err)
			}
			bad = false
			if _, err := c.Do("GET", "repos/o/r", nil); err != nil {
				t.Fatalf("a failed read must be tried again, not taken for a read: %v", err)
			}
		})
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(500)
		fmt.Fprint(w, `{"message":"down"}`)
	}))
	defer srv.Close()
	c := New("t", 1000)
	c.Base = srv.URL
	if _, err := c.Do("GET", "x", nil); err == nil || !strings.Contains(err.Error(), "HTTP 500: down") {
		t.Fatalf("%v", err)
	}
}

func TestWritesAreSpacedAndReadsAreNot(t *testing.T) {
	f := &fakeGH{core: 5000, graphql: 5000}
	h := newHarness(t, f)
	for i := 0; i < 3; i++ {
		if _, err := h.c.Do("GET", "repos/o/r", nil); err != nil {
			t.Fatal(err)
		}
	}
	if len(h.sleeps) != 0 {
		t.Fatalf("reads slept: %v", h.sleeps)
	}
	if _, err := h.c.Do("POST", "repos/o/r/git/refs", map[string]string{"a": "b"}); err != nil {
		t.Fatal(err)
	}
	if len(h.sleeps) != 0 {
		t.Fatalf("the first write slept: %v", h.sleeps)
	}
	if _, err := h.c.Do("PUT", "repos/o/r/contents/x", map[string]string{"a": "b"}); err != nil {
		t.Fatal(err)
	}
	if len(h.sleeps) != 1 || h.sleeps[0] != time.Second {
		t.Fatalf("the second write must wait the whole gap: %v", h.sleeps)
	}
	// Time that has already passed counts.
	h.now = h.now.Add(400 * time.Millisecond)
	if _, err := h.c.Do("POST", "repos/o/r/pulls", map[string]string{}); err != nil {
		t.Fatal(err)
	}
	if len(h.sleeps) != 2 || h.sleeps[1] != 600*time.Millisecond {
		t.Fatalf("%v", h.sleeps) // 400ms had already passed: only the rest of the gap is waited
	}
	h.now = h.now.Add(2 * time.Second)
	if _, err := h.c.Do("DELETE", "repos/o/r/git/refs/heads/b", nil); err != nil {
		t.Fatal(err)
	}
	if len(h.sleeps) != 2 {
		t.Fatalf("a write after the gap must not wait: %v", h.sleeps)
	}
	// A write's body travels as JSON.
	var got map[string]string
	f.handler = func(w http.ResponseWriter, r *http.Request) bool {
		b, _ := io.ReadAll(r.Body)
		if r.Header.Get("Content-Type") != "application/json" || json.Unmarshal(b, &got) != nil {
			t.Errorf("body %q type %q", b, r.Header.Get("Content-Type"))
		}
		return false
	}
	h.now = h.now.Add(time.Minute)
	if _, err := h.c.Do("PATCH", "repos/o/r", map[string]string{"k": "v"}); err != nil || got["k"] != "v" {
		t.Fatalf("%v %v", err, got)
	}
}

func TestSecondaryLimitWaitsAtLeastAMinuteAndHonoursRetryAfter(t *testing.T) {
	for _, c := range []struct {
		name       string
		retryAfter string
		want       time.Duration
	}{{"short retry-after: a minute at least", "5", time.Minute}, {"long retry-after is honoured", "180", 180 * time.Second}, {"no header", "", time.Minute}} {
		t.Run(c.name, func(t *testing.T) {
			n := 0
			f := &fakeGH{core: 5000, graphql: 5000, handler: func(w http.ResponseWriter, r *http.Request) bool {
				if n++; n == 1 {
					if c.retryAfter != "" {
						w.Header().Set("Retry-After", c.retryAfter)
					}
					w.WriteHeader(403)
					fmt.Fprint(w, `{"message":"You have exceeded a secondary rate limit."}`)
					return true
				}
				return false
			}}
			h := newHarness(t, f)
			resp, err := h.c.Do("POST", "repos/o/r/pulls", map[string]string{})
			if err != nil || resp.Status != 200 {
				t.Fatalf("%+v %v", resp, err)
			}
			if len(h.sleeps) != 1 || h.sleeps[0] != c.want {
				t.Fatalf("slept %v, want %v", h.sleeps, c.want)
			}
		})
	}
}

func TestSecondaryLimitGivesUpAfterTheRetries(t *testing.T) {
	calls := 0
	f := &fakeGH{core: 5000, graphql: 5000, handler: func(w http.ResponseWriter, r *http.Request) bool {
		calls++
		w.Header().Set("Retry-After", "1")
		w.Header().Set("X-RateLimit-Reset", "1700000000")
		w.WriteHeader(429)
		fmt.Fprint(w, `{"message":"slow down"}`)
		return true
	}}
	h := newHarness(t, f)
	_, err := h.c.Do("GET", "repos/o/r", nil)
	var rl *RateLimitError
	if !errors.As(err, &rl) || !rl.Secondary || rl.Status != 429 || rl.Reset != "2023-11-14T22:13:20Z" {
		t.Fatalf("%v", err)
	}
	if calls != 3 || len(h.sleeps) != 2 {
		t.Fatalf("calls %d sleeps %v: one try and two retries", calls, h.sleeps)
	}
	if !strings.Contains(err.Error(), "secondary rate limit (HTTP 429, resets 2023-11-14T22:13:20Z): slow down") {
		t.Errorf("%q", err)
	}
}

func TestSearchIsItsOwnResource(t *testing.T) {
	for p, want := range map[string]string{
		"search/issues?q=x": resSearch, "/search/code": resSearch,
		"repos/o/r": resCore, "graphql": resGraphQL, "user": resCore,
	} {
		if got := resourceOf(p); got != want {
			t.Errorf("resourceOf(%q) = %q, want %q", p, got, want)
		}
	}
}

func TestSearchIsPacedAndIgnoresTheCoreReserve(t *testing.T) {
	f := &fakeGH{core: 5000, graphql: 5000, handler: func(w http.ResponseWriter, r *http.Request) bool {
		w.Header().Set("X-RateLimit-Resource", "search")
		w.Header().Set("X-RateLimit-Remaining", "3") // below the client's reserve of 1000: not the core budget
		fmt.Fprint(w, `{}`)
		return true
	}}
	h := newHarness(t, f)
	for i := 0; i < 3; i++ {
		if _, err := h.c.Do("GET", "search/issues?q=x", nil); err != nil {
			t.Fatalf("search %d: %v", i, err)
		}
	}
	// 30 a minute: two seconds between searches, none before the first.
	if len(h.sleeps) != 2 || h.sleeps[0] != 2*time.Second || h.sleeps[1] != 2*time.Second {
		t.Fatalf("sleeps %v, want two of 2s", h.sleeps)
	}
}

func TestSearchLimitIsWaitedOutUntilItsReset(t *testing.T) {
	for name, tc := range map[string]struct {
		resetIn time.Duration
		want    time.Duration
	}{
		"soon":     {10 * time.Second, 10 * time.Second},
		"far away": {time.Hour, 65 * time.Second},
		"past":     {-5 * time.Second, 2 * time.Second}, // never less than the gap between searches
	} {
		calls := 0
		var h *harness
		f := &fakeGH{core: 5000, graphql: 5000}
		f.handler = func(w http.ResponseWriter, r *http.Request) bool {
			calls++
			w.Header().Set("X-RateLimit-Resource", "search")
			if calls == 1 {
				w.Header().Set("X-RateLimit-Remaining", "0")
				w.Header().Set("X-RateLimit-Reset", fmt.Sprint(h.now.Add(tc.resetIn).Unix()))
				w.WriteHeader(403)
				fmt.Fprint(w, `{"message":"API rate limit exceeded for user"}`)
				return true
			}
			w.Header().Set("X-RateLimit-Remaining", "29")
			fmt.Fprint(w, `{"ok":true}`)
			return true
		}
		h = newHarness(t, f)
		resp, err := h.c.Do("GET", "search/issues?q=x", nil)
		if err != nil || resp.Status != 200 || calls != 2 {
			t.Fatalf("%s: %v calls %d", name, err, calls)
		}
		if len(h.sleeps) != 1 || h.sleeps[0] != tc.want {
			t.Errorf("%s: sleeps %v, want [%v]", name, h.sleeps, tc.want)
		}
	}
}

func TestSearchLimitThatNeverLiftsIsAnErrorAfterTheRetries(t *testing.T) {
	f := &fakeGH{core: 5000, graphql: 5000, handler: func(w http.ResponseWriter, r *http.Request) bool {
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.WriteHeader(403)
		fmt.Fprint(w, `{"message":"API rate limit exceeded"}`)
		return true
	}}
	h := newHarness(t, f)
	_, err := h.c.Do("GET", "search/issues?q=x", nil)
	var rl *RateLimitError
	if !errors.As(err, &rl) {
		t.Fatalf("%v", err)
	}
}

func TestPrimaryLimitIsNotWaitedOut(t *testing.T) {
	calls := 0
	f := &fakeGH{core: 5000, graphql: 5000, handler: func(w http.ResponseWriter, r *http.Request) bool {
		calls++
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.WriteHeader(403)
		fmt.Fprint(w, `{"message":"API rate limit exceeded"}`)
		return true
	}}
	h := newHarness(t, f)
	_, err := h.c.Do("GET", "repos/o/r", nil)
	var rl *RateLimitError
	if !errors.As(err, &rl) || rl.Secondary || calls != 1 || len(h.sleeps) != 0 {
		t.Fatalf("%v calls %d sleeps %v", err, calls, h.sleeps)
	}
	if !strings.HasPrefix(err.Error(), "primary rate limit (HTTP 403, resets unknown)") {
		t.Errorf("%q", err)
	}
	// A 429 with no other word is a primary limit.
	f.handler = func(w http.ResponseWriter, r *http.Request) bool { w.WriteHeader(429); return true }
	h2 := newHarness(t, f)
	if _, err := h2.c.Do("GET", "x", nil); !errors.As(err, &rl) || rl.Secondary {
		t.Fatalf("%v", err)
	}
}

func TestAForbiddenThatIsNotARateLimitIsUnread(t *testing.T) {
	for _, status := range []int{401, 403} {
		f := &fakeGH{core: 5000, graphql: 5000, handler: func(w http.ResponseWriter, r *http.Request) bool {
			w.WriteHeader(status)
			fmt.Fprint(w, `{"message":"Resource not accessible by personal access token"}`)
			return true
		}}
		_, err := newHarness(t, f).c.Do("PUT", "repos/o/r/contents/x", map[string]string{})
		var ae *AccessError
		if !errors.As(err, &ae) || ae.Status != status || !strings.Contains(err.Error(), "UNREAD (HTTP") || !strings.Contains(err.Error(), "not accessible") {
			t.Fatalf("%d: %v", status, err)
		}
	}
}

func TestRedirectsAreNotFollowedAndPathsAreChecked(t *testing.T) {
	hits := 0
	f := &fakeGH{core: 5000, graphql: 5000, handler: func(w http.ResponseWriter, r *http.Request) bool {
		hits++
		http.Redirect(w, r, "https://elsewhere.invalid/x", http.StatusMovedPermanently)
		return true
	}}
	h := newHarness(t, f)
	resp, err := h.c.Do("GET", "repos/old/name", nil)
	if err != nil || resp.Status != 301 || hits != 1 {
		t.Fatalf("%+v %v hits %d", resp, err, hits)
	}
	for _, p := range []string{"", "  ", "https://evil.example/x", "//evil.example/x", "a b", "a#b", `a\b`, "a\nb"} {
		if _, err := h.c.Do("GET", p, nil); err == nil || !strings.Contains(err.Error(), "relative API path") {
			t.Errorf("%q: %v", p, err)
		}
	}
	for _, base := range []string{"http://api.github.com", "ftp://x", "http://127.0.0.1.evil.example:80"} {
		c := New("t", 1)
		c.Base = base
		if _, err := c.Do("GET", "x", nil); err == nil {
			t.Errorf("base %q accepted", base)
		}
	}
	c := New("t", 1)
	c.Base = "https://"
	if _, err := c.Do("GET", "x", nil); err == nil {
		t.Error("a base with no host was accepted")
	}
}

func TestTransportErrorRedactsTheToken(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	base := srv.URL
	srv.Close() // nothing listens any more
	c := New("SECRET-TOKEN", 1)
	c.Base = base + "/SECRET-TOKEN"
	_, err := c.Do("GET", "x", nil)
	if err == nil || strings.Contains(err.Error(), "SECRET-TOKEN") {
		t.Fatalf("%v", err)
	}
}

func TestAnswerTooLargeIsRefused(t *testing.T) {
	f := &fakeGH{core: 5000, graphql: 5000, handler: func(w http.ResponseWriter, r *http.Request) bool {
		w.Write(make([]byte, maxResponse+10))
		return true
	}}
	if _, err := newHarness(t, f).c.Do("GET", "big", nil); err == nil || !strings.Contains(err.Error(), "answer over") {
		t.Fatalf("%v", err)
	}
}

func TestGraphQL(t *testing.T) {
	var sent map[string]any
	f := &fakeGH{core: 5000, graphql: 5000, handler: func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != "POST" || r.URL.Path != "/graphql" {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &sent)
		fmt.Fprint(w, `{"data":{},"errors":[{"type":"NOT_FOUND"}]}`)
		return true
	}}
	h := newHarness(t, f)
	b, err := h.c.GraphQL("query($first: Int!){x}", map[string]any{"first": 25, "org": "acme"})
	if err != nil || !strings.Contains(string(b), "NOT_FOUND") {
		t.Fatalf("an HTTP 200 answer is returned whole, errors included: %q %v", b, err)
	}
	vars := sent["variables"].(map[string]any)
	if sent["query"] != "query($first: Int!){x}" || vars["first"] != float64(25) || vars["org"] != "acme" {
		t.Errorf("sent %v", sent)
	}
	if len(h.sleeps) != 0 {
		t.Errorf("graphql is not a paced write: %v", h.sleeps)
	}
	f.handler = func(w http.ResponseWriter, r *http.Request) bool {
		w.WriteHeader(502)
		fmt.Fprint(w, `<html>Bad Gateway</html>`)
		return true
	}
	if _, err := h.c.GraphQL("q", nil); err == nil || !strings.Contains(err.Error(), "HTTP 502") {
		t.Fatalf("%v", err)
	}
}

func TestRateLimitedJudgement(t *testing.T) {
	mk := func(status int, body string, kv ...string) *Response {
		h := http.Header{}
		for i := 0; i < len(kv); i += 2 {
			h.Set(kv[i], kv[i+1])
		}
		return &Response{Status: status, Header: h, Body: []byte(body)}
	}
	for name, c := range map[string]struct {
		r         *Response
		limited   bool
		secondary bool
	}{
		"200":                         {mk(200, `{}`), false, false},
		"404":                         {mk(404, `{}`), false, false},
		"plain 403":                   {mk(403, `{"message":"forbidden"}`), false, false},
		"plain 401":                   {mk(401, `{"message":"bad credentials"}`), false, false},
		"403 remaining 0":             {mk(403, `{}`, "X-RateLimit-Remaining", "0"), true, false},
		"403 remaining 5, no words":   {mk(403, `{}`, "X-RateLimit-Remaining", "5"), false, false},
		"403 words rate limit":        {mk(403, `{"message":"API rate limit exceeded"}`), true, false},
		"403 secondary words":         {mk(403, `{"message":"secondary rate limit"}`), true, true},
		"403 abuse words":             {mk(403, `{"message":"You have triggered an abuse detection mechanism"}`), true, true},
		"403 retry-after":             {mk(403, `{}`, "Retry-After", "30"), true, true},
		"429":                         {mk(429, `{}`), true, false},
		"429 retry-after":             {mk(429, `{}`, "Retry-After", "30"), true, true},
		"403 remaining 0 retry-after": {mk(403, `{}`, "X-RateLimit-Remaining", "0", "Retry-After", "9"), true, true},
	} {
		rl, sec := rateLimited(c.r)
		if (rl != nil) != c.limited || sec != c.secondary || (rl != nil && rl.Secondary != c.secondary) {
			t.Errorf("%s: limited %v secondary %v, want %v %v", name, rl != nil, sec, c.limited, c.secondary)
		}
	}
	if m := message([]byte(strings.Repeat("x", 400))); len(m) != 300 {
		t.Errorf("a long body is cut to 300, got %d", len(m))
	}
	if m := message([]byte(` plain `)); m != "plain" {
		t.Errorf("%q", m)
	}
	if m := message([]byte(`{"message":""}`)); m != `{"message":""}` {
		t.Errorf("%q", m)
	}
}

func TestErrorsAreTheRightOnes(t *testing.T) {
	if errors.Is(&ReserveError{}, errors.New("other")) || errors.Is(&ReserveError{}, ErrReserve) == false {
		t.Error("a ReserveError is ErrReserve and nothing else")
	}
	// Bases and paths are refused for their own reason, not by luck of a dead network.
	for base, want := range map[string]string{
		"http://api.github.com":            "https only",
		"ftp://x":                          "https only",
		"http://127.0.0.1.evil.example:80": "https only",
		"https://":                         "not a URL",
		"https://a b":                      "not a URL",
	} {
		c := New("t", 1)
		c.Base = base
		if _, err := c.Do("GET", "x", nil); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("base %q: %v, want %q", base, err, want)
		}
	}
	c := New("t", 1)
	if _, err := c.buildURL("%zz"); err == nil || !strings.Contains(err.Error(), "not a relative API path") {
		t.Errorf("a path that does not parse: %v", err)
	}
	for _, base := range []string{"http://127.0.0.1:1", "http://[::1]:1"} {
		if !isTestBase(base) {
			t.Errorf("%s is a test base", base)
		}
	}
}

func TestLearnOnAFreshClient(t *testing.T) {
	c := New("t", 10)
	h := http.Header{}
	h.Set("X-RateLimit-Remaining", "42")
	c.learn(resCore, h)
	if n, ok := c.left(resCore); !ok || n != 42 {
		t.Fatalf("%d %v", n, ok)
	}
}

func TestPrimeSaysWhatWentWrong(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `<html>`) }))
	defer srv.Close()
	c := New("t", 1)
	c.Base = srv.URL
	if _, err := c.Do("GET", "x", nil); err == nil || !strings.Contains(err.Error(), "read back as") {
		t.Fatalf("%v", err)
	}
	// A fresh client with a good answer holds a map to learn into.
	f := &fakeGH{core: 5000, graphql: 5000}
	h := newHarness(t, f)
	if err := h.c.prime(); err != nil {
		t.Fatal(err)
	}
	if n, _ := h.c.left(resCore); n != 5000 {
		t.Errorf("%d", n)
	}
}

func TestRequestFailures(t *testing.T) {
	f := &fakeGH{core: 5000, graphql: 5000}
	h := newHarness(t, f)
	if _, err := h.c.Do("BAD METHOD", "x", nil); err == nil {
		t.Error("an invalid method was sent")
	}
	if _, err := h.c.Do("POST", "x", make(chan int)); err == nil || !strings.Contains(err.Error(), "unsupported type") {
		t.Errorf("an unencodable payload: %v", err)
	}
	f.handler = func(w http.ResponseWriter, r *http.Request) bool {
		w.Header().Set("Content-Length", "100")
		w.Write([]byte("short"))
		return true
	}
	if _, err := h.c.Do("GET", "x", nil); err == nil {
		t.Error("a body cut short was taken for an answer")
	}
}

func TestRateLimitedIgnoresOtherStatuses(t *testing.T) {
	for _, r := range []*Response{
		{Status: 500, Header: http.Header{}, Body: []byte(`{"message":"rate limit exceeded"}`)},
		{Status: 200, Header: http.Header{"Retry-After": {"3"}}, Body: []byte(`rate limit`)},
		{Status: 404, Header: http.Header{"X-Ratelimit-Remaining": {"0"}}, Body: nil},
	} {
		if rl, sec := rateLimited(r); rl != nil || sec {
			t.Errorf("status %d judged a rate limit", r.Status)
		}
	}
}
