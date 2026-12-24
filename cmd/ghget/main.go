// Command ghget is the fleet's read-only GitHub REST client: it replaces
// `gh api` for GET requests, with the right token.
//
// `gh` uses its own login, which lacks scopes the fleet's token file has
// (admin:org): `gh api orgs/<org>/actions/permissions/fork-pr-contributor-approval`
// answered 403 in four organisations while ~/.github-token could read it.
//
// It can only send GET: the method is a constant in one place, there is no
// flag that sets a method or a body, and the path is refused if it is not a
// relative API path. The token comes from a 0600 file (default ~/.github-token),
// goes only in the Authorization header, and is redacted from anything printed.
// https only (http for 127.0.0.1 test servers); redirects are refused, so the
// token never follows a Location elsewhere.
//
// Exit status separates an answer from the absence of one:
//
//	0  answer read (JSON on stdout)
//	3  404: the thing is absent
//	4  401/403: UNREAD, not empty; the missing scope is printed
//	5  rate limited; the reset time is printed
//	2  usage or any other failure
//	6  redirect refused (default mode), 3xx without Location, or leaving https
//	7  more than --max-hops redirects (download mode)
//	8  body over --max-bytes (download mode)
//	9  --output exists and --force was not given
//
// Download mode (--output) follows redirects with the Authorization header
// dropped, https only; see the help text.
//
// References (read 2026-11-28):
//
//	https://docs.github.com/en/rest/using-the-rest-api/using-pagination-in-the-rest-api   (Link header, rel="next")
//	https://docs.github.com/en/rest/using-the-rest-api/rate-limits-for-the-rest-api       (x-ratelimit-remaining/reset, retry-after, 403/429)
//	https://docs.github.com/rest/actions/permissions#get-fork-pr-contributor-approval-permissions-for-an-organization
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/go-fleettools/fleettools/internal/apibase"
	"github.com/go-fleettools/fleettools/internal/cli"
	"github.com/go-fleettools/fleettools/internal/fleet"
	"github.com/go-fleettools/fleettools/internal/ghtoken"
	"github.com/spf13/cobra"
)

const (
	maxResponse = 64 << 20
	maxPages    = 1000
	timeout     = 60 * time.Second
	apiBase     = "https://api.github.com"
)

const longHelp = `Reads one GitHub REST path with the fleet token (GET only).

  ghget orgs/go-authn/actions/permissions/fork-pr-contributor-approval
  ghget orgs/go-authn/repos --paginate --field name

--paginate follows Link rel="next" and concatenates arrays (for an object
wrapping an array, such as {"total_count":..,"runner_groups":[..]}, the arrays
are concatenated and the other fields come from the first page).
--field a.b.c prints that member (a string without quotes) instead of the body.
When the path reaches an array and the next segment is not a number, the rest
of the path is mapped over every element, one result per line (so --field name
on an array of repos lists the names); a number indexes (--field 0.html_url).
An index past the end, or an element lacking the member, is an error naming it
(exit 2); an empty array under a mapped path prints nothing, says so on
stderr, and exits 0. An index is a plain decimal (+1, 01, -1 are refused).
Every result is ONE line: a plain string is printed as it is; a string with a
control character (newline, ESC, ...), an empty string, one starting with a
double quote, or one that reads as a JSON value (null, true, 12, [1]) is
printed as a JSON string literal, so it cannot be taken for another result or
for a number. Other values are compact JSON (null prints null, a string "null"
prints "null" with its quotes). A key containing a dot cannot be addressed.
--field is repeatable. With two or more, every line is <path><TAB><value>,
grouped by path in the order given (a path mapped over an array gives one line
per element, each labelled; the groups are not joined into rows), so
  ghget repos/o/r/pulls/1 --field merged --field title
prints "merged<TAB>true" then "title<TAB>...". A value never holds a tab. If one
path fails, nothing is printed (exit 2); a path that gives no line is named on
stderr. With several --field, an empty path or one with a control character is
refused (exit 2).

Exit status: 0 answer read; 3 404 absent; 4 401/403 UNREAD (the missing scope
is printed); 5 rate limited (the reset is printed); 2 usage or other failure.
The token is read only from a file (default ~/.github-token, owner-only).

Download mode, for endpoints that answer 302 (job logs, artifact zips):

  ghget --output job.log repos/o/r/actions/jobs/ID/logs
  ghget --output a.zip --max-bytes 50000000 repos/o/r/actions/artifacts/ID/zip

--output alone follows redirects: at most --max-hops (default 5), only to https,
and the Authorization header is NOT sent on any redirected request. The body is
capped by --max-bytes (default 256 MiB; 9223372036854775807 means no cap; 0 and
negative values are refused with exit 2), written to a temp file beside the
output and renamed; an existing file is refused unless --force. Any error
removes the partial file. The default mode refuses every redirect.
--output - writes the body to stdout (a file named "-" is never created; use
--output ./- for one). Stdout cannot be taken back, so a body over --max-bytes
exits 8 after exactly --max-bytes bytes; --force has no effect; --paginate and
--field are still refused with it. The "wrote N bytes" line goes to stderr.
More exit codes: 6 redirect refused / without Location / leaving https;
7 too many hops; 8 size cap hit; 9 output exists; 10 unknown commit.

Commit guard: a path under repos/O/R/ that names a commit is first resolved
with ONE extra GET of repos/O/R/commits/X per name (at most 8 names), because
GitHub answers an unknown sha with a well-formed EMPTY list
({"total_count":0}), which reads as "no runs". Guarded: the filters head_sha=,
commit_sha= and sha= (except commits?sha=, which takes a branch or tag), which
must be the FULL 40-hex sha, and the segments commits/X/..., git/commits/X/...
and statuses/X when X looks like a hex sha (any other ref is GitHub's to
resolve). A short prefix in a filter matches nothing on GitHub even when it
resolves: ghget refuses it and prints the full sha to use. Exit 10 means a 422,
a sha that resolves to another, or a filter that is not a full sha; a 404 on
the lookup is exit 3 (repository or commit absent); a query that does not parse
(a ";" or a bad %-escape) or more than 8 names is exit 2, before any request.
Not guarded: repositories/<id>/... paths. The path repos/O/R/commits/X itself
is not resolved twice.`

var newClient = func(d time.Duration) *http.Client {
	return &http.Client{
		Timeout:       d,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

var readToken = ghtoken.Read

var now = time.Now

func main() {
	fleet.WarnIfStale(os.Stderr)
	cli.Run(RootCmd())
}

type opts struct {
	base, tokFile, output string
	paginate, force       bool
	maxBytes              int64
	maxHops               int
	fields, allowHosts    []string
}

// RootCmd builds the command; tests drive it with SetArgs/SetOut/SetErr.
func RootCmd() *cobra.Command {
	var o opts
	cmd := &cobra.Command{
		Use:          "ghget <path> [--paginate] [--field a.b]...",
		Short:        "Read-only GitHub REST client (GET only) using the fleet token",
		Long:         longHelp,
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return run(cmd, args[0], o)
		},
	}
	f := cmd.Flags()
	f.StringVar(&o.base, "base", apiBase, "API base URL (https; the host must be api.github.com or in --allow-host)")
	f.StringArrayVar(&o.allowHosts, "allow-host", nil, "a GitHub Enterprise Server host the token may be sent to (repeatable)")
	f.StringVar(&o.tokFile, "token-file", "", "file holding the token (default ~/.github-token)")
	f.BoolVar(&o.paginate, "paginate", false, "follow Link rel=next and concatenate arrays")
	f.StringArrayVar(&o.fields, "field", nil, "print only this dotted member of the answer (repeatable: each line is then <path><TAB><value>)")
	f.StringVar(&o.output, "output", "", "download mode: follow redirects (token dropped on them) and write the body to this file (\"-\" is stdout)")
	f.BoolVar(&o.force, "force", false, "with --output: overwrite an existing file")
	f.Int64Var(&o.maxBytes, "max-bytes", defaultMaxBytes, "with --output: refuse a body larger than this (9223372036854775807 = no cap; 0 and negative values exit 2)")
	f.IntVar(&o.maxHops, "max-hops", defaultMaxHops, "with --output: refuse more redirect hops than this")
	return cmd
}

// ignoredEnv are the variables other GitHub clients take a token from. ghget
// never reads them (the token is in a file, never in the environment); it only
// names the ones that are set, never their values.
var ignoredEnv = []string{"GH_TOKEN", "GITHUB_TOKEN", "GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN", "GH_HOST"}

func warnIgnoredEnv(w io.Writer) {
	for _, k := range ignoredEnv {
		if _, ok := os.LookupEnv(k); ok {
			fmt.Fprintf(w, "ghget: warning: %s is set and is ignored; the token is read only from --token-file (default ~/.github-token)\n", k)
		}
	}
}

// isTestBase and checkBase delegate to the one shared validator.
func isTestBase(base string) bool { return apibase.IsLoopback(base) }

func checkBase(base string, allow []string) error { return apibase.Check(base, allow) }

// buildURL turns a user path into an absolute URL under base, refusing
// anything that is not a relative API path.
func buildURL(base, p string, paginate bool) (string, error) {
	if strings.TrimSpace(p) == "" || strings.ContainsAny(p, " \t\r\n\\") || strings.Contains(p, "://") ||
		strings.HasPrefix(p, "//") || strings.Contains(p, "#") {
		return "", fmt.Errorf("path %q: want a relative API path such as orgs/<org>/repos", p)
	}
	p = strings.TrimPrefix(p, "/")
	b, err := url.Parse(strings.TrimRight(base, "/"))
	if err != nil || b.Host == "" {
		return "", fmt.Errorf("base %q: not a URL", base)
	}
	u, err := url.Parse(b.String() + "/" + p)
	if err != nil || u.Host != b.Host {
		return "", fmt.Errorf("path %q: not a relative API path", p)
	}
	if paginate {
		q := u.Query()
		if q.Get("per_page") == "" {
			q.Set("per_page", "100")
			u.RawQuery = q.Encode()
		}
	}
	return u.String(), nil
}

type redactor struct{ tok string }

func (r redactor) s(x string) string {
	if r.tok == "" {
		return x
	}
	return strings.ReplaceAll(x, r.tok, "***")
}

func run(cmd *cobra.Command, path string, o opts) error {
	out := cmd.OutOrStdout()
	errw := cmd.ErrOrStderr()
	if err := checkBase(o.base, o.allowHosts); err != nil {
		return cli.Unanswerable("%v", err)
	}
	u, err := buildURL(o.base, path, o.paginate)
	if err != nil {
		return cli.Unanswerable("%v", err)
	}
	if err := checkFields(o.fields); err != nil {
		return cli.Unanswerable("%v", err)
	}
	// One empty --field is no --field: the whole body is printed.
	if len(o.fields) == 1 && o.fields[0] == "" {
		o.fields = nil
	}
	warnIgnoredEnv(errw)
	tok, err := readToken(o.tokFile)
	if err != nil {
		return cli.Unanswerable("%v", err)
	}
	rd := redactor{tok}
	if err := guardCommits(newClient(timeout), o.base, path, tok, rd, errw); err != nil {
		return err
	}
	if o.output != "" {
		if o.paginate || len(o.fields) > 0 {
			return cli.Unanswerable("--output cannot be combined with --paginate or --field")
		}
		return download(cmd, u, tok, o, rd)
	}
	c := newClient(timeout)

	var pages []json.RawMessage
	for n := 0; ; n++ {
		if n >= maxPages {
			return cli.Unanswerable("more than %d pages: refusing to continue", maxPages)
		}
		body, hdr, code, err := get(c, u, tok)
		if err != nil {
			return cli.Unanswerable("%s", rd.s(err.Error()))
		}
		if code < 200 || code > 299 {
			return statusExit(errw, rd, u, code, hdr, body)
		}
		pages = append(pages, json.RawMessage(body))
		if !o.paginate {
			break
		}
		next := nextLink(hdr.Get("Link"))
		if next == "" {
			break
		}
		if u, err = sameHost(o.base, next); err != nil {
			return cli.Unanswerable("%v", err)
		}
	}
	res, err := merge(pages)
	if err != nil {
		return cli.Unanswerable("%s", rd.s(err.Error()))
	}
	var lines []string
	switch len(o.fields) {
	case 0:
		lines = []string{string(res)}
	case 1:
		var empty bool
		if lines, empty, err = pick(res, o.fields[0]); err != nil {
			return cli.Unanswerable("%v", err)
		}
		if empty && len(lines) == 0 {
			fmt.Fprintln(errw, "ghget: 0 results (the path was not checked against any element)")
		}
	default:
		var empty []string
		if lines, empty, err = pickAll(res, o.fields); err != nil {
			return cli.Unanswerable("%v", err)
		}
		for _, f := range empty {
			fmt.Fprintf(errw, "ghget: --field %s: 0 results (the path was not checked against any element)\n", f)
		}
	}
	// A truncated answer must not exit 0.
	for _, s := range lines {
		if _, err := fmt.Fprintln(out, rd.s(s)); err != nil {
			return cli.Unanswerable("writing the answer: %v", err)
		}
	}
	return nil
}

// get is the only request this program sends, and the method is a constant.
func get(c *http.Client, u, tok string) ([]byte, http.Header, int, error) {
	req, err := http.NewRequest(http.MethodGet, u, nil)
	if err != nil {
		return nil, nil, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "ghget")
	resp, err := c.Do(req)
	if err != nil {
		return nil, nil, 0, fmt.Errorf("GET %s: %w", u, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil {
		return nil, nil, 0, fmt.Errorf("GET %s: %w", u, err)
	}
	if len(b) > maxResponse {
		return nil, nil, 0, fmt.Errorf("GET %s: answer over %d bytes", u, maxResponse)
	}
	return b, resp.Header, resp.StatusCode, nil
}

func statusExit(errw io.Writer, rd redactor, u string, code int, h http.Header, body []byte) error {
	msg := apiMessage(body)
	switch {
	case code >= 300 && code <= 399:
		return redirectRefused(rd, u, code, h)
	case code == 404:
		return &cli.Exit{Code: 3, Err: fmt.Errorf("404 absent: %s", rd.s(u))}
	case code == 429 || ((code == 403 || code == 401) && (h.Get("X-RateLimit-Remaining") == "0" || h.Get("Retry-After") != "")) ||
		(code == 403 && strings.Contains(strings.ToLower(msg), "rate limit")):
		reset := "unknown"
		if v := h.Get("X-RateLimit-Reset"); v != "" {
			if sec, err := strconv.ParseInt(v, 10, 64); err == nil {
				reset = time.Unix(sec, 0).UTC().Format(time.RFC3339)
			}
		} else if v := h.Get("Retry-After"); v != "" {
			if sec, err := strconv.Atoi(v); err == nil {
				reset = now().Add(time.Duration(sec) * time.Second).UTC().Format(time.RFC3339)
			}
		}
		return &cli.Exit{Code: 5, Err: fmt.Errorf("rate limited (HTTP %d); resets at %s: %s", code, reset, rd.s(msg))}
	case code == 401 || code == 403:
		need := h.Get("X-Accepted-OAuth-Scopes")
		have := h.Get("X-OAuth-Scopes")
		return &cli.Exit{Code: 4, Err: fmt.Errorf("UNREAD (HTTP %d, not an empty answer): %s; token scopes [%s], endpoint accepts [%s]",
			code, rd.s(msg), have, need)}
	}
	return &cli.Exit{Code: 2, Err: fmt.Errorf("HTTP %d: %s", code, rd.s(msg))}
}

func apiMessage(body []byte) string {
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

var nextRe = regexp.MustCompile(`<([^>]*)>\s*;\s*rel="next"`)

func nextLink(h string) string {
	if m := nextRe.FindStringSubmatch(h); m != nil {
		return m[1]
	}
	return ""
}

// sameHost accepts a next link only on the host of base, so the token is never
// sent to another.
func sameHost(base, next string) (string, error) {
	b, err := url.Parse(base)
	if err != nil {
		return "", err
	}
	n, err := url.Parse(next)
	if err != nil || n.Host != b.Host || n.Scheme != b.Scheme {
		return "", fmt.Errorf("next link %q is not on %s: refusing to send the token there", next, b.Host)
	}
	return n.String(), nil
}

// merge returns one page unchanged; several pages are concatenated (arrays),
// or, for objects, their array members are, the rest coming from the first.
func merge(pages []json.RawMessage) ([]byte, error) {
	if len(pages) == 1 {
		return bytes.TrimSpace(pages[0]), nil
	}
	var first any
	if err := json.Unmarshal(pages[0], &first); err != nil {
		return nil, fmt.Errorf("page 1 is not JSON: %w", err)
	}
	switch f := first.(type) {
	case []any:
		all := f
		for i, p := range pages[1:] {
			var a []any
			if err := json.Unmarshal(p, &a); err != nil {
				return nil, fmt.Errorf("page %d is not an array like page 1: %w", i+2, err)
			}
			all = append(all, a...)
		}
		return json.Marshal(all)
	case map[string]any:
		for i, p := range pages[1:] {
			var m map[string]any
			if err := json.Unmarshal(p, &m); err != nil {
				return nil, fmt.Errorf("page %d is not an object like page 1: %w", i+2, err)
			}
			for k, v := range m {
				if arr, ok := v.([]any); ok {
					if cur, ok := f[k].([]any); ok {
						f[k] = append(cur, arr...)
					}
				}
			}
		}
		return json.Marshal(f)
	}
	return nil, fmt.Errorf("cannot concatenate pages of a scalar")
}
