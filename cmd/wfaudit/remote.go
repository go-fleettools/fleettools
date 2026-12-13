package main

// remote.go is `wfaudit --repos OWNER[/REPO]...`: the same audit as a local
// scan, run against GitHub's REST API with no clone (go-fleettools/fleettools#590).
//
// Per repository: one branches call (the head commit SHA and its tree), one
// recursive git-trees call, one blob call per .github/workflows/*.y{a,}ml.
//
// References (opened 2026-12-13):
//
//	https://docs.github.com/en/rest/git/trees   recursive tree; "truncated" is true past 100,000 entries or 7 MB
//	https://docs.github.com/en/rest/repos/repos list org / user repositories (archived, fork, default_branch)
//	https://docs.github.com/en/rest/using-the-rest-api/best-practices-for-using-the-rest-api
//
// Every repository that is not read is named: UNREAD owner/repo <status>, and
// the exit status is 2. The client is internal/ghclient (token FILE only, the
// hourly reserve, rate-limit and secondary-limit handling); it sends no
// If-None-Match, so conditional requests are not used.

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-fleettools/fleettools/internal/apibase"
	"github.com/go-fleettools/fleettools/internal/ghclient"
	"github.com/go-fleettools/fleettools/internal/ghorg"
	"github.com/go-fleettools/fleettools/internal/ghtoken"
)

// Bounds on what a repository can make this command read: workflow files are
// untrusted input, and a tree can hold any number of them.
const (
	maxWorkflowsPerRepo = 200
	maxRemoteBlob       = 1 << 20
	maxListPages        = 200
)

// remoteGap is the pause before every request, remoteSleep how it is spent;
// tests set the gap to zero.
var (
	remoteGap   = 100 * time.Millisecond
	remoteSleep = time.Sleep
)

var knownRules = []string{
	"artipacked", "cover-total-rounded", "dangerous-trigger", "excessive-permissions",
	"go-install-version", "go-run-version", "no-permissions", "secrets-under-privileged-trigger",
}

var (
	workflowPathRE = regexp.MustCompile(`^\.github/workflows/[^/]+\.ya?ml$`)
	hex40RE        = regexp.MustCompile(`^[0-9a-f]{40}$`)
	nextRelRE      = regexp.MustCompile(`<([^>]*)>\s*;\s*rel="next"`)
)

type remoteOpts struct {
	rule, tokenFile, base string
	includeForks, asJSON  bool
	failOn                bool
	reserve               int
}

type repoInfo struct {
	FullName      string `json:"full_name"`
	Archived      bool   `json:"archived"`
	Fork          bool   `json:"fork"`
	DefaultBranch string `json:"default_branch"`
}

// repoResult is what one repository came to.
type repoResult struct {
	Repo     string    `json:"repo"`
	Status   string    `json:"status"` // OK, FINDINGS, SKIPPED, UNREAD
	Detail   string    `json:"detail,omitempty"`
	SHA      string    `json:"sha,omitempty"`
	Findings []Finding `json:"-"`
	Owner    bool      `json:"-"` // the row is an owner-level listing failure, not a repository
}

type remote struct {
	c       *ghclient.Client
	o       remoteOpts
	stopped string // "budget-reserve" or "rate-limit" once the run must stop
	errw    io.Writer

	me         string   // the token holder's login, once read
	loginRead  bool     // `user` was requested
	publicOnly []string // owners listed through users/X/repos: public repositories only
}

// clean keeps a value from another party (a path, a message made of a job name)
// on ONE line: a newline in a file name must not forge a status line.
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return '?'
		}
		return r
	}, s)
}

func runRemote(out, errw io.Writer, o remoteOpts, args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(errw, "usage: wfaudit --repos [--rule NAME] [--include-forks] [--json] OWNER[/REPO]...")
		return 2
	}
	if o.rule != "" {
		ok := false
		for _, k := range knownRules {
			ok = ok || k == o.rule
		}
		if !ok {
			fmt.Fprintf(errw, "wfaudit: unknown --rule %q (known: %s)\n", o.rule, strings.Join(knownRules, ", "))
			return 2
		}
	}
	if o.reserve < 0 {
		fmt.Fprintln(errw, "wfaudit: --reserve must not be negative")
		return 2
	}
	for _, a := range args {
		parts := strings.Split(a, "/")
		if len(parts) > 2 {
			fmt.Fprintf(errw, "wfaudit: %q: want OWNER or OWNER/REPO\n", a)
			return 2
		}
		for _, p := range parts {
			if !ghorg.ValidName(p) {
				fmt.Fprintf(errw, "wfaudit: %q: not a GitHub owner/repository name\n", a)
				return 2
			}
		}
	}
	if err := apibase.Check(o.base, nil); err != nil {
		fmt.Fprintln(errw, "wfaudit:", err)
		return 2
	}
	tok, err := ghtoken.Read(o.tokenFile)
	if err != nil {
		fmt.Fprintln(errw, "wfaudit:", err)
		return 2
	}
	c := ghclient.New(tok, o.reserve)
	c.Base = o.base
	c.Sleep = remoteSleep
	r := &remote{c: c, o: o, errw: errw}

	var results []repoResult
	var ownerOf = map[string]string{} // repo -> the owner it is totalled under
	seen := map[string]bool{}
	add := func(ri repoInfo, owner string) {
		key := strings.ToLower(ri.FullName)
		if seen[key] {
			return
		}
		seen[key] = true
		ownerOf[ri.FullName] = owner
		results = append(results, r.audit(ri))
	}
	for _, a := range args {
		owner, _, single := strings.Cut(a, "/")
		if single {
			ri, status := r.one(a)
			if status != "" {
				ownerOf[a] = owner
				results = append(results, repoResult{Repo: a, Status: "UNREAD", Detail: status})
				continue
			}
			add(ri, owner)
			continue
		}
		list, status := r.list(a)
		for _, ri := range list {
			if !validName(ri.FullName, a) {
				name := clean(ri.FullName)
				ownerOf[name] = a
				results = append(results, repoResult{Repo: name, Status: "UNREAD", Detail: "invalid-full-name"})
				continue
			}
			add(ri, a)
		}
		if status != "" {
			ownerOf[a] = a
			results = append(results, repoResult{Repo: a, Status: "UNREAD", Detail: status, Owner: true})
		}
	}
	return report(out, errw, o, results, ownerOf, r.publicOnly)
}

func (r *remote) get(path string) (*ghclient.Response, string) {
	if r.stopped != "" {
		return nil, r.stopped
	}
	if remoteGap > 0 {
		remoteSleep(remoteGap)
	}
	resp, err := r.c.Do("GET", path, nil)
	var ae *ghclient.AccessError
	var rl *ghclient.RateLimitError
	switch {
	case errors.Is(err, ghclient.ErrReserve):
		r.stopped = "budget-reserve"
		fmt.Fprintf(r.errw, "wfaudit: %v; the repositories not read are listed as UNREAD (--reserve %d)\n", err, r.o.reserve)
		return nil, r.stopped
	case errors.As(err, &rl):
		r.stopped = "rate-limit"
		fmt.Fprintf(r.errw, "wfaudit: %v; the repositories not read are listed as UNREAD\n", err)
		return nil, r.stopped
	case errors.As(err, &ae):
		return nil, strconv.Itoa(ae.Status)
	case err != nil:
		fmt.Fprintln(r.errw, "wfaudit:", err)
		return nil, "error"
	}
	if resp.Status < 200 || resp.Status > 299 {
		return nil, strconv.Itoa(resp.Status)
	}
	return resp, ""
}

// login is the authenticated user's login, read once ("" when it cannot be
// read: the owner is then not known to be the token holder, so a user listing
// is labelled public-only).
func (r *remote) login() string {
	if !r.loginRead {
		r.loginRead = true
		if resp, status := r.get("user"); status == "" {
			var u struct {
				Login string `json:"login"`
			}
			if json.Unmarshal(resp.Body, &u) == nil {
				r.me = u.Login
			}
		}
	}
	return r.me
}

func (r *remote) one(full string) (repoInfo, string) {
	resp, status := r.get("repos/" + full)
	if status != "" {
		return repoInfo{}, status
	}
	var ri repoInfo
	owner, _, _ := strings.Cut(full, "/")
	if err := json.Unmarshal(resp.Body, &ri); err != nil || !validName(ri.FullName, owner) || !strings.EqualFold(ri.FullName, full) {
		return repoInfo{}, "malformed"
	}
	return ri, ""
}

// list reads every repository of an organisation, or of a user when it is not
// one. A page that fails after the first leaves the repositories already read
// AND a status, so the owner is reported UNREAD with the rest still audited.
func (r *remote) list(owner string) ([]repoInfo, string) {
	var all []repoInfo
	userPath := "users/" + owner + "/repos?per_page=100"
	for i, p := range []string{"orgs/" + owner + "/repos?type=all&per_page=100", ""} {
		if i == 1 {
			// users/X/repos lists PUBLIC repositories only, even for the token's
			// own login; the token holder's own listing is user/repos.
			if strings.EqualFold(r.login(), owner) {
				p = "user/repos?affiliation=owner&per_page=100"
			} else {
				p = userPath
				r.publicOnly = append(r.publicOnly, owner)
			}
		}
		all = nil
		next, status := p, ""
		pages := 0
		for ; next != ""; pages++ {
			if pages >= maxListPages {
				return all, "pages>" + strconv.Itoa(maxListPages)
			}
			var resp *ghclient.Response
			if resp, status = r.get(next); status != "" {
				break
			}
			var page []repoInfo
			if err := json.Unmarshal(resp.Body, &page); err != nil {
				return all, "malformed"
			}
			all = append(all, page...)
			var ok bool
			if next, ok = r.nextPath(resp.Header.Get("Link")); !ok {
				return all, "next-link-off-base"
			}
		}
		// Only a 404 on the FIRST page says the owner is a user: a 404 later
		// is an incomplete organisation listing, never a fallback.
		if status == "404" && pages == 0 && strings.HasPrefix(p, "orgs/") {
			continue
		}
		return all, status
	}
	return all, "404"
}

// nextPath turns a Link rel="next" into a path under the base; a link to any
// other host is dropped, so the token is never sent there.
// ok is false for a next link that is not under the base: it is not followed,
// and the caller must say the listing is incomplete. Scheme, host and port are
// compared parsed and lower-cased (the default port dropped), so the spellings
// apibase accepts (":443", upper-case host) still match what GitHub sends.
func (r *remote) nextPath(link string) (string, bool) {
	m := nextRelRE.FindStringSubmatch(link)
	if m == nil {
		return "", true
	}
	b, err1 := url.Parse(r.o.base)
	l, err2 := url.Parse(m[1])
	if err1 != nil || err2 != nil || !sameOrigin(b, l) {
		return "", false
	}
	prefix := strings.TrimRight(b.Path, "/") + "/"
	if !strings.HasPrefix(l.Path, prefix) {
		return "", false
	}
	p := strings.TrimPrefix(l.Path, prefix)
	if l.RawQuery != "" {
		p += "?" + l.RawQuery
	}
	return p, true
}

func sameOrigin(a, b *url.URL) bool {
	return strings.EqualFold(a.Scheme, b.Scheme) && hostPort(a) == hostPort(b)
}

func hostPort(u *url.URL) string {
	port := u.Port()
	if port == "" || (port == "443" && strings.EqualFold(u.Scheme, "https")) || (port == "80" && strings.EqualFold(u.Scheme, "http")) {
		port = ""
	}
	return strings.ToLower(u.Hostname()) + ":" + port
}

// validName says full_name from the API is OWNER/REPO, well formed, and (when
// owner is not "") belongs to that owner.
func validName(full, owner string) bool {
	o, rn, ok := strings.Cut(full, "/")
	if !ok || !ghorg.ValidName(o) || !ghorg.ValidName(rn) {
		return false
	}
	return owner == "" || strings.EqualFold(o, owner)
}

func (r *remote) audit(ri repoInfo) repoResult {
	res := repoResult{Repo: ri.FullName}
	switch {
	case ri.Archived:
		res.Status, res.Detail = "SKIPPED", "archived"
		return res
	case ri.Fork && !r.o.includeForks:
		res.Status, res.Detail = "SKIPPED", "fork"
		return res
	}
	unread := func(why string) repoResult {
		res.Status, res.Detail = "UNREAD", why
		return res
	}
	if ri.DefaultBranch == "" {
		return unread("no-default-branch")
	}
	resp, status := r.get("repos/" + ri.FullName + "/branches/" + ghorg.EscapePath(ri.DefaultBranch))
	if status != "" {
		return unread(status)
	}
	var br struct {
		Commit struct {
			SHA    string `json:"sha"`
			Commit struct {
				Tree struct {
					SHA string `json:"sha"`
				} `json:"tree"`
			} `json:"commit"`
		} `json:"commit"`
	}
	if err := json.Unmarshal(resp.Body, &br); err != nil || !hex40RE.MatchString(br.Commit.SHA) || !hex40RE.MatchString(br.Commit.Commit.Tree.SHA) {
		return unread("malformed")
	}
	res.SHA = br.Commit.SHA
	if resp, status = r.get("repos/" + ri.FullName + "/git/trees/" + br.Commit.Commit.Tree.SHA + "?recursive=1"); status != "" {
		return unread(status)
	}
	var tree struct {
		Truncated bool `json:"truncated"`
		Tree      []struct {
			Path string `json:"path"`
			Mode string `json:"mode"`
			Type string `json:"type"`
			SHA  string `json:"sha"`
			Size int64  `json:"size"`
		} `json:"tree"`
	}
	if err := json.Unmarshal(resp.Body, &tree); err != nil {
		return unread("malformed")
	}
	if tree.Truncated {
		return unread("tree-truncated")
	}
	type wf struct{ path, sha string }
	var wfs []wf
	for _, e := range tree.Tree {
		if e.Type != "blob" || (e.Mode != "100644" && e.Mode != "100755") || !workflowPathRE.MatchString(e.Path) {
			continue
		}
		if e.Size > maxRemoteBlob {
			return unread(fmt.Sprintf("blob-over-%d %s", maxRemoteBlob, clean(e.Path)))
		}
		if !hex40RE.MatchString(e.SHA) {
			return unread("malformed")
		}
		wfs = append(wfs, wf{e.Path, e.SHA})
		if len(wfs) > maxWorkflowsPerRepo {
			return unread(fmt.Sprintf("workflows-over-%d", maxWorkflowsPerRepo))
		}
	}
	sort.Slice(wfs, func(i, j int) bool { return wfs[i].path < wfs[j].path })
	var bad []string
	for _, w := range wfs {
		if resp, status = r.get("repos/" + ri.FullName + "/git/blobs/" + w.sha); status != "" {
			res.Status, res.Detail = "UNREAD", status+" "+clean(w.path)
			return res
		}
		src, why := decodeBlob(resp.Body)
		if why != "" {
			res.Status, res.Detail = "UNREAD", why+" "+clean(w.path)
			return res
		}
		found, err := Audit(w.path, src)
		if err != nil {
			// this FILE is unread; the others are still audited, as main.go does
			bad = append(bad, clean(w.path))
			continue
		}
		for _, f := range found {
			if r.o.rule == "" || f.Rule == r.o.rule {
				res.Findings = append(res.Findings, f)
			}
		}
	}
	res.Status = "OK"
	if len(res.Findings) > 0 {
		res.Status = "FINDINGS"
	}
	if len(bad) > 0 {
		res.Status, res.Detail = "UNREAD", "unparsable "+strings.Join(bad, ", ")
	}
	return res
}

func decodeBlob(body []byte) ([]byte, string) {
	var b struct {
		Content  string `json:"content"`
		Encoding string `json:"encoding"`
	}
	if err := json.Unmarshal(body, &b); err != nil || b.Encoding != "base64" {
		return nil, "malformed-blob"
	}
	if len(b.Content) > maxRemoteBlob*2 {
		return nil, fmt.Sprintf("blob-over-%d", maxRemoteBlob)
	}
	raw, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(b.Content, "\n", ""))
	if err != nil {
		return nil, "malformed-blob"
	}
	if len(raw) > maxRemoteBlob {
		return nil, fmt.Sprintf("blob-over-%d", maxRemoteBlob)
	}
	return raw, ""
}

type orgTotal struct {
	Repos, OK, WithFindings, Unread, Archived, Forks int
	High, Medium, Info                               int
}

func report(out, errw io.Writer, o remoteOpts, results []repoResult, ownerOf map[string]string, publicOnly []string) int {
	totals := map[string]*orgTotal{}
	var owners []string
	unread, serious := 0, 0
	for _, rr := range results {
		owner := ownerOf[rr.Repo]
		t := totals[owner]
		if t == nil {
			t = &orgTotal{}
			totals[owner] = t
			owners = append(owners, owner)
		}
		if !rr.Owner {
			t.Repos++
		}
		switch {
		case rr.Status == "SKIPPED" && rr.Detail == "archived":
			t.Archived++
		case rr.Status == "SKIPPED":
			t.Forks++
		case rr.Status == "UNREAD":
			t.Unread++
			unread++
		case rr.Status == "OK":
			t.OK++
		}
		if len(rr.Findings) > 0 {
			t.WithFindings++
		}
		for _, f := range rr.Findings {
			switch f.Severity {
			case High:
				t.High++
				serious++
			case Medium:
				t.Medium++
				serious++
			default:
				t.Info++
			}
		}
	}
	sort.Strings(owners)

	if o.asJSON {
		type jf struct {
			Path, Rule, Severity, Message string
			Line                          int
		}
		type jr struct {
			repoResult
			Findings []jf `json:"findings"`
		}
		doc := struct {
			Repos      []jr                `json:"repos"`
			Totals     map[string]orgTotal `json:"totals"`
			PublicOnly []string            `json:"public_only"`
		}{Totals: map[string]orgTotal{}, PublicOnly: append([]string{}, publicOnly...)}
		for _, rr := range results {
			j := jr{repoResult: rr, Findings: []jf{}}
			for _, f := range rr.Findings {
				j.Findings = append(j.Findings, jf{f.File, f.Rule, f.Severity.String(), f.Message, f.Line})
			}
			doc.Repos = append(doc.Repos, j)
		}
		for k, v := range totals {
			doc.Totals[k] = *v
		}
		b, _ := json.MarshalIndent(doc, "", "  ")
		fmt.Fprintln(out, string(b))
	} else {
		for _, rr := range results {
			for _, f := range rr.Findings {
				fmt.Fprintf(out, "%s@%s %s:%d %s %s %s\n", clean(rr.Repo), rr.SHA[:7], clean(f.File), f.Line, f.Rule, f.Severity, clean(f.Message))
			}
		}
		for _, rr := range results {
			switch rr.Status {
			case "UNREAD":
				fmt.Fprintf(out, "UNREAD %s %s\n", clean(rr.Repo), clean(rr.Detail))
			case "SKIPPED":
				fmt.Fprintf(out, "%s SKIPPED %s\n", clean(rr.Repo), rr.Detail)
			case "FINDINGS":
				fmt.Fprintf(out, "%s FINDINGS %d\n", clean(rr.Repo), len(rr.Findings))
			default:
				fmt.Fprintf(out, "%s OK\n", clean(rr.Repo))
			}
		}
		for _, ow := range publicOnly {
			fmt.Fprintf(out, "PUBLIC-ONLY %s: listed through users/%s/repos, which returns public repositories only; private ones are NOT audited (name them owner/repo, or run as that user)\n", clean(ow), clean(ow))
		}
		for _, ow := range owners {
			t := totals[ow]
			fmt.Fprintf(out, "TOTAL %s repos=%d ok=%d findings=%d (HIGH %d, MEDIUM %d, INFO %d) skipped-archived=%d skipped-fork=%d unread=%d\n",
				ow, t.Repos, t.OK, t.WithFindings, t.High, t.Medium, t.Info, t.Archived, t.Forks, t.Unread)
		}
	}
	switch {
	case len(results) == 0:
		fmt.Fprintln(errw, "wfaudit: no repository was listed: a scan that read nothing must not look clean")
		return 2
	case unread > 0:
		fmt.Fprintf(errw, "wfaudit: %d UNREAD: the answer is incomplete\n", unread)
		return 2
	case o.failOn && serious > 0:
		return 1
	}
	return 0
}
