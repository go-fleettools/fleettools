// Command sumwait blocks until the Go checksum database knows each
// module@version it is given, and exits 0 only then.
//
// ⛔ WHY THIS EXISTS. Right after a module is tagged, `go install mod/cmd/x@vN`
// fails with "verifying module: reading https://sum.golang.org/lookup/mod@vN:
// 404 Not Found" for about thirty minutes (seen 2026-11-29 20:57 and 21:20 for
// github.com/go-slides/slides@v0.31.0, tagged 20:50). The sumdb must never be
// bypassed (GONOSUMDB, GOFLAGS=-insecure), and a shell loop is refused by
// guard-bash, so the fleet needed a program that waits.
//
// ⛔ IT ASKS THE WAY THE go COMMAND DOES, so that its answer is about the same
// cache `go install` hits. Source: cmd/go/internal/modfetch/sumdb.go (Go 1.27.4)
// dbDial/initBase, and golang.org/x/mod/sumdb/client.go (lookup URL =
// "/lookup/" + EscapePath(path) + "@" + EscapeVersion(version)):
//   - GOSUMDB "off" refuses; "name [url]" or "key [url]"; an explicit URL
//     bypasses every proxy;
//   - otherwise each GOPROXY entry is probed at <proxy>/sumdb/<name>/supported;
//     a 200 means the proxied access ONLY, a 404/410 moves to the next entry
//     (any error moves on after a "|", never after a ","), and "direct", "off"
//     or the end of the list means https://<name> directly.
//
// ⛔ THREE ANSWERS, NEVER TWO. 200 with a well-formed record is INDEXED; 404 and
// 410 are NOT YET; anything else (another status, a network error, a body that
// is not a record) is UNREAD. An unread answer is not an absence, so a run
// whose last answer for a module was unread exits 2, never 1.
//
// ⛔ THE RECORD'S SIGNATURE IS NOT VERIFIED here: the go command does that when
// it installs. This command answers "does the database hold a record", and the
// record's shape is checked (id, the module's two go.sum lines, a signed tree).
//
// ⛔ THE LOOP IS BOUNDED BY A COUNT AND A DEADLINE, BOTH COMPUTED BEFORE THE
// FIRST ROUND (#327): what the database answers is not a bound this command
// controls. See cmd/waitload.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-fleettools/fleettools/internal/cli"
	"github.com/go-fleettools/fleettools/internal/fleet"
	"github.com/spf13/cobra"
	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"
)

const (
	minInterval = 15 * time.Second
	maxTimeout  = 24 * time.Hour
	maxBackoff  = 10 * time.Minute
	callTimeout = 30 * time.Second
	maxBody     = 64 << 10
	excerptLen  = 200
	finalMargin = 5 * time.Second
)

// The seams, replaced by tests and by nothing in main.
var (
	now    = time.Now
	sleep  = time.Sleep
	goEnv  = readGoEnv
	client = &http.Client{Timeout: callTimeout}
	// jitter lengthens a delay by up to a quarter, so that agents started
	// together do not hit the shared database in step. It never shortens it:
	// the round count is bounded by deadline/interval.
	jitter = func(d time.Duration) time.Duration { return d + rand.N(d/4+1) }
	// allowHTTP is true only in tests, which serve plain http on loopback.
	allowHTTP = false
)

// backoff is the delay after round n (1-based): interval doubled each round,
// capped at maxBackoff (but never under the interval), then jittered.
func backoff(interval time.Duration, n int) time.Duration {
	d := interval
	for i := 1; i < n && d < maxBackoff; i++ {
		d *= 2
	}
	if d > maxBackoff {
		d = max(maxBackoff, interval)
	}
	return jitter(d)
}

// excerpt is a bounded, printable-ASCII, single-line view of a response body.
func excerpt(b []byte) string {
	if len(b) > excerptLen {
		b = b[:excerptLen]
	}
	out := make([]byte, 0, len(b))
	for _, c := range b {
		switch {
		case c >= 0x20 && c < 0x7f:
			out = append(out, c)
		case c == '\n' || c == '\t' || c == '\r':
			out = append(out, ' ')
		default:
			out = append(out, '?')
		}
	}
	return strings.TrimSpace(string(out))
}

func main() {
	fleet.WarnIfStale(os.Stderr)
	cli.Run(RootCmd())
}

// RootCmd is the command, driven by the tests through cli.Drive.
func RootCmd() *cobra.Command {
	c := cli.New("sumwait [--deadline D] [--interval D] module@version...",
		"Block until the Go checksum database has recorded each module@version",
		`Blocks until the checksum database holds a record for every module@version
named, asking the way the go command does: GOPROXY, GOSUMDB, GONOSUMDB and
GOPRIVATE are read from `+"`go env`"+`; by default the proxy's
/sumdb/sum.golang.org/ is used after its /supported probe answers 200, and the
database is reached directly otherwise. The database is never bypassed.

For about 30 minutes after a tag, `+"`go install mod/cmd/x@vN`"+` fails with
"verifying module: ... 404 Not Found". Run this first:

  sumwait github.com/go-slides/slides@v0.31.0 && GOBIN=~/.local/bin go install github.com/go-slides/slides/cmd/slides@v0.31.0

Each answer is one of three. INDEXED: 200 with a well-formed record (the
signature is the go command's to verify). NOT YET: 404 or 410. UNREAD: any other
status, a network error or a body that is not a record; it is retried, reported
distinctly, and never counted as "not indexed".

--deadline (default 90m, at most 24h) is a hard bound in elapsed time and in
rounds, enforced by a context that also cuts a request in flight. --interval
(default 1m, at least 15s) is the first delay between rounds; it doubles each
round up to 10m, plus up to a quarter of jitter. --server URL asks that https
base instead of the one GOPROXY/GOSUMDB name (http is refused everywhere).
Every response body is read up to 64 KiB.

Refused with status 2, because there is nothing to wait for and that is not a
pass: GOSUMDB=off, and a module that GONOSUMDB or GOPRIVATE matches.

exit 0 every module is indexed; one line per module with the elapsed time
exit 1 the deadline passed with some module still 404 or 410; they are named,
       with the last body excerpt and "blocked until at least <time>"
exit 2 a usage error, a refusal, or a module whose LAST answer was unread
       (named: unread is not absent)`)
	timeout := c.Flags().Duration("deadline", 90*time.Minute, "give up after this long (at most 24h)")
	interval := c.Flags().Duration("interval", time.Minute, "first delay between rounds, doubled each round (at least 15s)")
	server := c.Flags().String("server", "", "https base of the checksum database, instead of GOPROXY/GOSUMDB")
	c.RunE = func(c *cobra.Command, args []string) error {
		if cli.HelpRequested(c) {
			return nil
		}
		if *timeout <= 0 || *timeout > maxTimeout {
			return cli.Unanswerable("--deadline %s must be in (0, %s]", *timeout, maxTimeout)
		}
		if *server != "" {
			if u, err := url.Parse(*server); err != nil || u.Scheme != "https" || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
				return cli.Unanswerable("--server %q must be an https URL with a host", *server)
			}
		}
		if *interval < minInterval {
			return cli.Unanswerable("--interval %s is under the %s floor: the database is shared", *interval, minInterval)
		}
		if len(args) == 0 {
			return cli.Unanswerable("name at least one module@version: a wait is a condition")
		}
		mods := make([]module.Version, 0, len(args))
		for _, a := range args {
			m, err := parseArg(a)
			if err != nil {
				return cli.Unanswerable("%v", err)
			}
			mods = append(mods, m)
		}
		return wait(c, mods, *timeout, *interval, *server)
	}
	return c
}

// parseArg splits module@version at the LAST '@' and validates the pair with
// module.Check, which also refuses "latest" and non-canonical versions.
func parseArg(a string) (module.Version, error) {
	// Without an '@' the whole argument is the path and the version is empty,
	// so the one guard below needs no index arithmetic.
	path, ver := a, ""
	if i := strings.LastIndex(a, "@"); i >= 0 {
		path, ver = a[:i], a[i+1:]
	}
	if path == "" || ver == "" {
		return module.Version{}, fmt.Errorf("%q is not module@version", a)
	}
	m := module.Version{Path: path, Version: ver}
	if err := module.Check(m.Path, m.Version); err != nil {
		return module.Version{}, fmt.Errorf("%q: %v", a, err)
	}
	// The go command only ever looks up a canonical version, "v1" never.
	if v := strings.TrimSuffix(m.Version, "+incompatible"); semver.Canonical(v) != v {
		return module.Version{}, fmt.Errorf("%q: version %q is not canonical", a, m.Version)
	}
	return m, nil
}

// config is what `go env` says about the checksum database.
type config struct {
	proxy, sumdb, nosumdb string
}

func readGoEnv() (config, error) {
	out, err := exec.Command("go", "env", "-json", "GOPROXY", "GOSUMDB", "GONOSUMDB", "GOPRIVATE").Output()
	if err != nil {
		return config{}, fmt.Errorf("go env: %v", err)
	}
	return parseGoEnv(out)
}

// parseGoEnv reads the JSON `go env -json` prints.
func parseGoEnv(out []byte) (config, error) {
	var m map[string]string
	if err := json.Unmarshal(out, &m); err != nil {
		return config{}, fmt.Errorf("go env: %v", err)
	}
	c := config{proxy: m["GOPROXY"], sumdb: m["GOSUMDB"], nosumdb: m["GONOSUMDB"]}
	// cmd/go: GONOSUMDB defaults to GOPRIVATE; both are checked here, which is
	// the safe side (a refusal, never a wrong pass).
	if p := m["GOPRIVATE"]; p != "" && p != c.nosumdb {
		if c.nosumdb != "" {
			c.nosumdb += ","
		}
		c.nosumdb += p
	}
	return c, nil
}

// target is where lookups go: either a fixed base, or a proxy list to probe.
type target struct {
	name     string
	direct   string // https://<name>
	explicit string // GOSUMDB's own URL, bypassing proxies
	proxies  []proxyEntry
	base     string          // resolved once a probe answered
	ctx      context.Context // bounds every request
	fatal    error           // a configuration refusal: no later round can differ
}

// errConfig marks a refusal that comes from the configuration alone (an entry
// that is not https, not an http(s) URL): retrying cannot change it.
var errConfig = errors.New("configuration refused")

type proxyEntry struct {
	url      string
	fallback bool // a "|" follows: any error moves on
}

// newTarget never returns a nil target, so that a caller which drops the
// error check fails an assertion (an unusable target answers "unread") rather
// than a nil dereference.
func newTarget(cfg config) (*target, error) {
	t, err := parseTarget(cfg)
	if t == nil {
		t = &target{ctx: context.Background()}
	}
	return t, err
}

func parseTarget(cfg config) (*target, error) {
	f := strings.Fields(cfg.sumdb)
	// name is "" for an empty GOSUMDB, so that no guard below indexes f[0].
	name := strings.Join(f[:min(1, len(f))], "")
	if name == "" {
		return nil, errors.New("GOSUMDB is empty")
	}
	if name == "off" {
		return nil, errors.New("GOSUMDB=off: there is no checksum database to wait for")
	}
	if len(f) > 2 {
		return nil, errors.New("invalid GOSUMDB: too many fields")
	}
	if name == "sum.golang.google.cn" {
		name, f = "sum.golang.org", []string{"sum.golang.org", "https://sum.golang.google.cn"}
	}
	if i := strings.Index(name, "+"); i >= 0 { // a full verifier key: name+hash+key
		name = name[:i]
	}
	d, err := url.Parse("https://" + name)
	if err != nil {
		d = new(url.URL) // no host: refused just below
	}
	if d.Host == "" || strings.HasSuffix(name, "/") {
		return nil, fmt.Errorf("invalid sumdb name %q (must be host[/path])", name)
	}
	t := &target{name: name, direct: d.String(), ctx: context.Background()}
	if len(f) == 2 {
		if _, err := url.Parse(f[1]); err != nil {
			return nil, fmt.Errorf("invalid GOSUMDB URL: %v", err)
		}
		t.explicit = strings.TrimRight(f[1], "/")
		return t, nil
	}
	t.proxies = splitProxies(cfg.proxy)
	return t, nil
}

func splitProxies(s string) []proxyEntry {
	var out []proxyEntry
	for s != "" {
		i := strings.IndexAny(s, ",|")
		e := proxyEntry{}
		var p string
		if i < 0 {
			p, s = s, ""
		} else {
			p, e.fallback, s = s[:i], s[i] == '|', s[i+1:]
		}
		if p = strings.TrimSpace(p); p == "" {
			continue
		}
		e.url = strings.TrimRight(p, "/")
		out = append(out, e)
	}
	return out
}

// answer is one reading of the database about one module.
type answer int

const (
	unread answer = iota
	notYet
	indexed
)

func get(parent context.Context, rawurl string) (int, []byte, error) {
	ctx, cancel := context.WithTimeout(parent, callTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawurl, nil)
	if err != nil || (req.URL.Scheme != "https" && !allowHTTP) {
		return 0, nil, fmt.Errorf("%w: refusing %q: only https is asked", errConfig, rawurl)
	}
	resp, err := client.Do(req)
	if resp == nil { // always so on error; keeps the guard below panic-free
		resp = &http.Response{Body: http.NoBody}
	}
	defer resp.Body.Close()
	if err != nil {
		return 0, nil, err
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	if len(b) > maxBody {
		return resp.StatusCode, nil, errors.New("body over 64 KiB")
	}
	return resp.StatusCode, b, nil
}

// resolve fixes the base URL as initBase does. An error is UNREAD.
func (t *target) resolve() error {
	if t.base != "" {
		return nil
	}
	if t.explicit != "" {
		t.base = t.explicit
		return nil
	}
	for _, p := range t.proxies {
		if p.url == "direct" || p.url == "off" {
			break
		}
		if p.url == "noproxy" || !strings.HasPrefix(p.url, "http://") && !strings.HasPrefix(p.url, "https://") {
			if p.fallback {
				continue
			}
			return fmt.Errorf("%w: proxy %q is not an http(s) URL", errConfig, p.url)
		}
		code, _, err := get(t.ctx, p.url+"/sumdb/"+t.name+"/supported")
		switch {
		case errors.Is(err, errConfig) && !p.fallback:
			// Only https is asked here (the go command would also use http):
			// a "," entry cannot be skipped without answering from another
			// server than the go command, so this is refused, not retried.
			return err
		case err == nil && code == http.StatusOK:
			t.base = p.url + "/sumdb/" + t.name
			return nil
		case err == nil && (code == http.StatusNotFound || code == http.StatusGone):
			continue
		case p.fallback:
			continue
		case err != nil:
			return fmt.Errorf("%s/sumdb/%s/supported: %v", p.url, t.name, err)
		default:
			return fmt.Errorf("%s/sumdb/%s/supported: HTTP %d", p.url, t.name, code)
		}
	}
	t.base = t.direct
	return nil
}

// escapes is the lookup's path element, as x/mod sumdb/client.go builds it.
func escapes(m module.Version) (string, error) {
	ep, err := module.EscapePath(m.Path)
	if err != nil {
		return "", err
	}
	ev, err := module.EscapeVersion(m.Version)
	if err != nil {
		return "", err
	}
	return ep + "@" + ev, nil
}

// lookup asks about one module. The detail explains an unread.
func (t *target) lookup(m module.Version) (answer, string) {
	if err := t.resolve(); err != nil {
		if errors.Is(err, errConfig) {
			t.fatal = err
		}
		return unread, err.Error()
	}
	esc, err := escapes(m)
	if err != nil {
		return unread, err.Error()
	}
	u := t.base + "/lookup/" + esc
	code, body, err := get(t.ctx, u)
	switch {
	case errors.Is(err, errConfig):
		t.fatal = err
		return unread, err.Error()
	case err != nil:
		return unread, err.Error()
	case code == http.StatusNotFound || code == http.StatusGone:
		return notYet, excerpt(body)
	case code != http.StatusOK:
		return unread, fmt.Sprintf("HTTP %d from %s", code, u)
	}
	if err := checkRecord(m, body); err != nil {
		return unread, fmt.Sprintf("malformed record from %s: %v", u, err)
	}
	return indexed, ""
}

// checkRecord checks the shape of a /lookup body (x/mod sumdb/server.go):
// "<id>\n<go.sum line>\n<go.mod line>\n\n<signed tree note>".
func checkRecord(m module.Version, body []byte) error {
	head, tree, ok := strings.Cut(string(body), "\n\n")
	if !ok || strings.TrimSpace(tree) == "" {
		return errors.New("no signed tree after the records")
	}
	lines := strings.Split(head, "\n")
	if _, err := strconv.ParseUint(lines[0], 10, 63); err != nil {
		return errors.New("first line is not a record id")
	}
	var zip, gomod bool
	for _, l := range lines[1:] {
		f := strings.Fields(l)
		if len(f) != 3 || f[0] != m.Path || !strings.HasPrefix(f[2], "h1:") {
			continue
		}
		switch f[1] {
		case m.Version:
			zip = true
		case m.Version + "/go.mod":
			gomod = true
		}
	}
	if !zip || !gomod {
		return errors.New("the module's go.sum lines are missing")
	}
	return nil
}

type state struct {
	m      module.Version
	ans    answer
	detail string
	done   time.Duration
}

func wait(c *cobra.Command, mods []module.Version, timeout, interval time.Duration, server string) error {
	cfg, err := goEnv()
	if err != nil {
		return cli.Unanswerable("cannot read the go environment: %v", err)
	}
	if server != "" {
		cfg.sumdb = "sum.golang.org " + server
	}
	for _, m := range mods {
		if module.MatchPrefixPatterns(cfg.nosumdb, m.Path) {
			return cli.Unanswerable("%s matches GONOSUMDB/GOPRIVATE (%s): the go command will not consult the checksum database for it, so there is nothing to wait for", m.Path, cfg.nosumdb)
		}
	}
	t, err := newTarget(cfg)
	if err != nil {
		return cli.Unanswerable("%v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	t.ctx = ctx
	begin := now()
	deadline := begin.Add(timeout)
	// Delays are never under the interval, so the rounds that fit the deadline
	// number at most timeout/interval, plus the last one scheduled before it.
	limit := int(timeout/interval) + 2
	out := cli.Out(c)

	st := make([]*state, len(mods))
	for i, m := range mods {
		st[i] = &state{m: m, ans: notYet}
	}
	last := false
	for n := 1; ; n++ {
		pending := 0
		if last {
			// The last round starts shortly before the deadline, and a slow 404
			// (the database fetching from the origin) must not be cut by it and
			// turned into UNREAD: it gets a full call timeout of its own.
			var stop context.CancelFunc
			t.ctx, stop = context.WithTimeout(context.Background(), callTimeout)
			defer stop()
		}
		for _, s := range st {
			if s.ans == indexed {
				continue
			}
			s.ans, s.detail = t.lookup(s.m)
			if s.ans == indexed {
				s.done = now().Sub(begin)
				fmt.Fprintf(out, "sumwait: %s@%s indexed after %s\n", s.m.Path, s.m.Version, s.done.Round(time.Second))
				continue
			}
			pending++
		}
		if t.fatal != nil {
			return cli.Unanswerable("%v: nothing to wait for", t.fatal)
		}
		if pending == 0 {
			return nil
		}
		delay := backoff(interval, n)
		remaining := deadline.Sub(now())
		if n >= limit || last || remaining <= 2*finalMargin {
			return finish(c, t, st, now(), now().Sub(begin), n)
		}
		if delay > remaining-finalMargin {
			// One last round shortly before the deadline, then stop.
			delay, last = remaining-finalMargin, true
		}
		sleep(delay)
	}
}

// proxyNote says whether the first usable GOPROXY entry lists the module, from
// one bounded GET of <proxy>/<escaped path>/@v/list (the GOPROXY protocol's
// list endpoint). It is informational: a misspelled path waits as long as lag
// does, and this is what tells them apart. "" when there is no proxy to ask.
func (t *target) proxyNote(m module.Version) string {
	if t.explicit != "" {
		return ""
	}
	for _, p := range t.proxies {
		if p.url == "direct" || p.url == "off" {
			return ""
		}
		if p.url == "noproxy" || !strings.HasPrefix(p.url, "http://") && !strings.HasPrefix(p.url, "https://") {
			continue
		}
		ep, err := module.EscapePath(m.Path)
		if err != nil {
			return ""
		}
		ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
		defer cancel()
		code, _, err := get(ctx, p.url+"/"+ep+"/@v/list")
		switch {
		case err != nil:
			return fmt.Sprintf("proxy %s could not be asked whether it lists this module: %v", p.url, err)
		case code == http.StatusNotFound || code == http.StatusGone:
			return fmt.Sprintf("proxy %s does not list this module: check the path", p.url)
		case code == http.StatusOK:
			return fmt.Sprintf("proxy %s lists this module: the path is known, so this is lag", p.url)
		}
		return fmt.Sprintf("proxy %s answered HTTP %d about this module", p.url, code)
	}
	return ""
}

func finish(c *cobra.Command, t *target, st []*state, at time.Time, elapsed time.Duration, rounds int) error {
	out := cli.Out(c)
	var absent, unreadMods []string
	for _, s := range st {
		id := s.m.Path + "@" + s.m.Version
		switch s.ans {
		case notYet:
			absent = append(absent, id)
			fmt.Fprintf(out, "sumwait: %s still 404 (not yet indexed), last body: %q\n", id, s.detail)
			if n := t.proxyNote(s.m); n != "" {
				fmt.Fprintf(out, "sumwait: %s: %s\n", id, n)
			}
		case unread:
			unreadMods = append(unreadMods, id)
			fmt.Fprintf(out, "sumwait: %s UNREAD, last answer: %s\n", id, s.detail)
		}
	}
	sort.Strings(absent)
	fmt.Fprintf(out, "sumwait: TIMEOUT after %s, %d round(s)\n", elapsed.Round(time.Second), rounds)
	if len(unreadMods) > 0 {
		return cli.Unanswerable("unread is not absent: %s could not be read", strings.Join(unreadMods, ", "))
	}
	fmt.Fprintf(out, "sumwait: blocked until at least %s\n", at.UTC().Format(time.RFC3339))
	return cli.Found("the deadline passed with %s still not indexed", strings.Join(absent, ", "))
}
