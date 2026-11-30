// Package ghclient is the fleet's GitHub client for a command that WRITES and
// must not use `gh`: it authenticates from the token file only, guards the
// per-resource hourly budget from the rate-limit headers, spaces its writes, and
// backs off when GitHub answers with a secondary rate limit.
//
// References (opened 2026-11-28):
//
//	https://docs.github.com/en/rest/using-the-rest-api/rate-limits-for-the-rest-api
//	  primary limit: x-ratelimit-remaining / -reset / -resource headers;
//	  secondary: at most 80 content-generating requests per minute and 500 per
//	  hour, 100 concurrent, 900 points per minute with POST/PATCH/PUT/DELETE at 5
//	  points; on a 403 or 429 honour retry-after, else wait at least a minute.
//
// The guard is NOT internal/fleet/budget.go: that one reads `rate_limit`
// through the retired `gh`. This one reads the same counter once through its
// own token, then learns every later value from the headers of the answers it
// already gets, so the guard costs no request of its own. The floor is
// fleet.DefaultReserve, the number the rest of the fleet stops at.
//
// The token goes only in the Authorization header. Redirects are refused, so it
// never follows a Location elsewhere; https only (http for 127.0.0.1 test
// servers).
package ghclient

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// APIBase is GitHub's REST and GraphQL host.
const APIBase = "https://api.github.com"

const (
	maxResponse = 64 << 20
	timeout     = 60 * time.Second
	resCore     = "core"
	resGraphQL  = "graphql"
	resSearch   = "search"
)

// ErrReserve is what an error is when a budget has run down to its reserve.
var ErrReserve = errors.New("stopped at the budget reserve")

// ReserveError names the resource that ran down.
type ReserveError struct {
	Resource      string
	Left, Reserve int
}

func (e *ReserveError) Error() string {
	return fmt.Sprintf("stopped at the %s budget reserve: %d left, %d reserved for everything else", e.Resource, e.Left, e.Reserve)
}

// Is makes errors.Is(err, ErrReserve) true.
func (e *ReserveError) Is(target error) bool { return target == ErrReserve }

// RateLimitError is a rate limit GitHub answered with, after the retries.
type RateLimitError struct {
	Secondary bool
	Status    int
	Message   string
	Reset     string // when known
}

func (e *RateLimitError) Error() string {
	kind := "primary"
	if e.Secondary {
		kind = "secondary"
	}
	return fmt.Sprintf("%s rate limit (HTTP %d, resets %s): %s", kind, e.Status, e.Reset, e.Message)
}

// AccessError is a 401 or 403 that is not a rate limit: the answer is UNREAD,
// not empty.
type AccessError struct {
	Status  int
	Message string
}

func (e *AccessError) Error() string {
	return fmt.Sprintf("UNREAD (HTTP %d, not an empty answer): %s", e.Status, e.Message)
}

// Response is an answer that is not an error of the client's own.
type Response struct {
	Status int
	Header http.Header
	Body   []byte
}

// Client is not safe for two goroutines asking at once, by design: every write
// here is serial.
type Client struct {
	Base     string
	Token    string
	HTTP     *http.Client
	Reserve  int           // stop when a resource has this many calls left or fewer
	WriteGap time.Duration // minimum time between two writes
	// SearchGap is the minimum time between two searches: the Search API allows
	// 30 a minute.
	SearchGap time.Duration
	Backoff   time.Duration // minimum wait after a secondary limit
	Retries   int           // retries after a secondary limit
	Sleep     func(time.Duration)
	Now       func() time.Time

	mu         sync.Mutex
	remaining  map[string]int
	primed     bool
	lastWrite  time.Time
	lastSearch time.Time
}

// New returns a client with the fleet's defaults: a reserve of reserve calls,
// writes at least a second apart, a minute's back-off, two retries.
func New(token string, reserve int) *Client {
	return &Client{
		Base:      APIBase,
		Token:     token,
		HTTP:      &http.Client{Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		Reserve:   reserve,
		WriteGap:  time.Second,
		SearchGap: 2 * time.Second,
		Backoff:   time.Minute,
		Retries:   2,
		Sleep:     time.Sleep,
		Now:       time.Now,
	}
}

func isTestBase(base string) bool {
	return strings.HasPrefix(base, "http://127.0.0.1:") || strings.HasPrefix(base, "http://[::1]:")
}

func (c *Client) buildURL(p string) (string, error) {
	if !strings.HasPrefix(c.Base, "https://") && !isTestBase(c.Base) {
		return "", fmt.Errorf("base %q: https only", c.Base)
	}
	if strings.TrimSpace(p) == "" || strings.ContainsAny(p, " \t\r\n\\#") || strings.Contains(p, "://") || strings.HasPrefix(p, "//") {
		return "", fmt.Errorf("path %q: want a relative API path such as repos/<owner>/<repo>", p)
	}
	b, err := url.Parse(strings.TrimRight(c.Base, "/"))
	if err != nil || b.Host == "" {
		return "", fmt.Errorf("base %q: not a URL", c.Base)
	}
	u, err := url.Parse(b.String() + "/" + strings.TrimPrefix(p, "/"))
	if err != nil || u.Host != b.Host {
		return "", fmt.Errorf("path %q: not a relative API path", p)
	}
	return u.String(), nil
}

func resourceOf(path string) string {
	p := strings.TrimPrefix(path, "/")
	if p == "graphql" {
		return resGraphQL
	}
	// The Search API has its own budget, 30 calls a minute, and no hourly one:
	// filing it under core made a search 403 look like the primary limit.
	if strings.HasPrefix(p, "search/") {
		return resSearch
	}
	return resCore
}

// searchWait is how long to hold for the search budget: until its reset, never
// less than the gap between two searches and never more than a minute and a
// bit (the budget refills every minute), whatever the header says.
func (c *Client) searchWait(h http.Header) time.Duration {
	wait := maxSearchWait
	if v, err := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64); err == nil {
		wait = time.Unix(v, 0).Sub(c.Now())
	}
	if wait < c.SearchGap {
		wait = c.SearchGap
	}
	if wait > maxSearchWait {
		wait = maxSearchWait
	}
	return wait
}

// maxSearchWait bounds a wait for the search budget.
const maxSearchWait = 65 * time.Second

func (c *Client) left(resource string) (int, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	n, ok := c.remaining[resource]
	return n, ok
}

func (c *Client) learn(resource string, h http.Header) {
	if r := h.Get("X-RateLimit-Resource"); r != "" {
		resource = r
	}
	n, err := strconv.Atoi(h.Get("X-RateLimit-Remaining"))
	if err != nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.remaining == nil {
		c.remaining = map[string]int{}
	}
	c.remaining[resource] = n
}

// prime reads the budgets once. `GET rate_limit` is not counted against them.
func (c *Client) prime() (err error) {
	c.mu.Lock()
	done := c.primed
	c.primed = true
	c.mu.Unlock()
	if done {
		return nil
	}
	defer func() { // a failed read is tried again, never taken for a read
		if err != nil {
			c.mu.Lock()
			c.primed = false
			c.mu.Unlock()
		}
	}()
	resp, err := c.once(http.MethodGet, "rate_limit", nil)
	if err != nil {
		return fmt.Errorf("reading the hourly budget: %w", err)
	}
	if resp.Status != http.StatusOK {
		return fmt.Errorf("reading the hourly budget: HTTP %d: %s", resp.Status, message(resp.Body))
	}
	var rl struct {
		Resources map[string]struct {
			Remaining *int `json:"remaining"`
		} `json:"resources"`
	}
	if err := json.Unmarshal(resp.Body, &rl); err != nil {
		return fmt.Errorf("the hourly budget read back as %q", resp.Body)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.remaining == nil {
		c.remaining = map[string]int{}
	}
	for _, r := range []string{resCore, resGraphQL} {
		v, ok := rl.Resources[r]
		if !ok || v.Remaining == nil {
			return fmt.Errorf("the hourly budget has no %s figure", r)
		}
		c.remaining[r] = *v.Remaining
	}
	return nil
}

// Do sends one request and returns its answer whatever its status, except for a
// rate limit that outlasts the retries, a 401/403 that is not one, and a
// resource at its reserve: those are errors, never an empty answer. payload, if
// not nil, is sent as JSON.
func (c *Client) Do(method, path string, payload any) (*Response, error) {
	if err := c.prime(); err != nil {
		return nil, err
	}
	res := resourceOf(path)
	write := method != http.MethodGet && res == resCore
	for attempt := 0; ; attempt++ {
		// The reserve is an hourly figure; the search budget is per minute and
		// is waited out below, so it has no reserve.
		if n, ok := c.left(res); ok && n <= c.Reserve && res != resSearch {
			return nil, &ReserveError{Resource: res, Left: n, Reserve: c.Reserve}
		}
		if write {
			c.pace()
		}
		if res == resSearch {
			c.paceSearch()
		}
		resp, err := c.once(method, path, payload)
		if write {
			c.mu.Lock()
			c.lastWrite = c.Now()
			c.mu.Unlock()
		}
		if res == resSearch {
			c.mu.Lock()
			c.lastSearch = c.Now()
			c.mu.Unlock()
		}
		if err != nil {
			return nil, err
		}
		c.learn(res, resp.Header)
		rl, secondary := rateLimited(resp)
		switch {
		case rl == nil && (resp.Status == 401 || resp.Status == 403):
			return nil, &AccessError{Status: resp.Status, Message: message(resp.Body)}
		case rl == nil:
			return resp, nil
		case res == resSearch && !secondary && attempt < c.Retries:
			c.Sleep(c.searchWait(resp.Header))
			continue
		case !secondary || attempt >= c.Retries:
			return nil, rl
		}
		wait := c.Backoff
		if ra, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && time.Duration(ra)*time.Second > wait {
			wait = time.Duration(ra) * time.Second
		}
		c.Sleep(wait)
	}
}

// paceSearch waits until SearchGap has passed since the last search.
func (c *Client) paceSearch() {
	c.mu.Lock()
	last := c.lastSearch
	c.mu.Unlock()
	// Before the first search last is the zero time: Sub saturates, d is negative.
	if d := c.SearchGap - c.Now().Sub(last); d > 0 {
		c.Sleep(d)
	}
}

// pace waits until WriteGap has passed since the last write.
func (c *Client) pace() {
	c.mu.Lock()
	last := c.lastWrite
	c.mu.Unlock()
	// Before the first write last is the zero time: Sub saturates, d is negative.
	if d := c.WriteGap - c.Now().Sub(last); d > 0 {
		c.Sleep(d)
	}
}

// rateLimited judges a 403 or 429. A retry-after header or the words "secondary
// rate limit" make it the secondary limit, which waits; remaining 0 is the
// primary one, which does not.
func rateLimited(r *Response) (*RateLimitError, bool) {
	if r.Status != 403 && r.Status != 429 {
		return nil, false
	}
	msg := message(r.Body)
	low := strings.ToLower(msg)
	secondary := r.Header.Get("Retry-After") != "" || strings.Contains(low, "secondary rate limit") || strings.Contains(low, "abuse")
	primary := r.Header.Get("X-RateLimit-Remaining") == "0" || strings.Contains(low, "rate limit")
	if r.Status == 429 {
		primary = true
	}
	if !secondary && !primary {
		return nil, false
	}
	reset := "unknown"
	if v, err := strconv.ParseInt(r.Header.Get("X-RateLimit-Reset"), 10, 64); err == nil {
		reset = time.Unix(v, 0).UTC().Format(time.RFC3339)
	}
	return &RateLimitError{Secondary: secondary, Status: r.Status, Message: msg, Reset: reset}, secondary
}

func message(body []byte) string {
	var m struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(body, &m) == nil && m.Message != "" {
		return m.Message
	}
	s := strings.TrimSpace(string(body))
	if len(s) > 300 {
		s = s[:300]
	}
	return s
}

// once sends one request, with no accounting.
func (c *Client) once(method, path string, payload any) (*Response, error) {
	u, err := c.buildURL(path)
	if err != nil {
		return nil, err
	}
	var rd io.Reader
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, u, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "fleettools-ghclient")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %s", method, path, strings.ReplaceAll(err.Error(), c.Token, "***"))
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", method, path, err)
	}
	if len(b) > maxResponse {
		return nil, fmt.Errorf("%s %s: answer over %d bytes", method, path, maxResponse)
	}
	return &Response{Status: resp.StatusCode, Header: resp.Header, Body: b}, nil
}

// GraphQL runs one query and returns the raw answer of an HTTP 200, errors
// member included: the caller judges which GraphQL errors it tolerates. Any
// other status is an error that names it ("HTTP 502"), which is what the
// page-halving of the scan looks for.
func (c *Client) GraphQL(query string, vars map[string]any) ([]byte, error) {
	resp, err := c.Do(http.MethodPost, "graphql", map[string]any{"query": query, "variables": vars})
	if err != nil {
		return nil, err
	}
	if resp.Status != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d: %s", resp.Status, message(resp.Body))
	}
	return resp.Body, nil
}
