// Command runnerguard audits who can run code on an organisation's
// self-hosted runners.
//
// For each organisation it lists every runner group that admits a PUBLIC
// repository and flags it when
//
//   - the organisation's fork pull request approval is weaker than
//     all_external_contributors (a stranger's pull request then runs on our
//     machines without anyone looking at it), or
//   - a workflow on a repository's default branch can reach a self-hosted job
//     from a pull_request_target trigger (that trigger runs with the base
//     repository's secrets and token, on a runner we own, on behalf of anyone).
//
// "Unread" is a verdict of its own, never "clean": a setting that could not be
// read, a workflow that could not be parsed, a job whose runs-on is an
// expression or a reusable workflow, whose inside this command does not open.
//
// Everything is a GET. The token comes from a 0600 file (default
// ~/.github-token, scope admin:org plus repo read) and goes only in the
// Authorization header; https only (http for 127.0.0.1 test servers);
// redirects refused; responses bounded.
//
// References (opened 2026-11-28):
//
//	https://docs.github.com/en/actions/security-for-github-actions/security-guides/security-hardening-for-github-actions
//	  "self-hosted runners should almost never be used for public repositories"
//	https://docs.github.com/en/rest/actions/self-hosted-runner-groups
//	  GET /orgs/{org}/actions/runner-groups, .../{id}/repositories; fields
//	  visibility, allows_public_repositories, restricted_to_workflows, selected_workflows
//	GET /orgs/{org}/actions/permissions/fork-pr-contributor-approval -> {"approval_policy": ...}
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/go-fleettools/fleettools/internal/cli"
	"github.com/go-fleettools/fleettools/internal/fleet"
	"github.com/go-fleettools/fleettools/internal/ghtoken"
	"github.com/spf13/cobra"
	yaml "go.yaml.in/yaml/v3"
)

const (
	maxResponse  = 4 << 20
	timeout      = 30 * time.Second
	apiBase      = "https://api.github.com"
	wantApproval = "all_external_contributors"
	maxWorkflows = 200
	maxRepos     = 2000
	maxPages     = 50
)

const longHelp = `Audits who can run code on an organisation's self-hosted runners.

  runnerguard <org>... [--what-if-all] [--base URL] [--token-file F]

--what-if-all audits as if every group admitted every repository of the
organisation: run it BEFORE widening a group with ghrunnergroup.

For each organisation: the fork pull request approval policy, then every runner
group that admits a public repository, then every workflow on those
repositories' default branch. Flags (exit 1):

  ORG    approval policy weaker than all_external_contributors
  JOB    a self-hosted job reachable from a pull_request_target trigger

UNREAD lines (exit 2 when nothing is flagged) mean a setting, a file or a
runs-on expression could not be read: they are not a clean result.
Exit status: 0 every organisation read and clean; 1 a finding; 2 unread.`

var newClient = func(d time.Duration) *http.Client {
	return &http.Client{
		Timeout:       d,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

var readToken = ghtoken.Read

func main() {
	fleet.WarnIfStale(os.Stderr)
	cli.Run(RootCmd())
}

type opts struct {
	base, tokFile string
	whatIfAll     bool
	allowHosts    []string
}

// RootCmd builds the command; tests drive it with SetArgs/SetOut/SetErr.
func RootCmd() *cobra.Command {
	var o opts
	cmd := cli.New("runnerguard <org>...", "Flag runner groups open to strangers' code", longHelp)
	cmd.Args = cobra.MinimumNArgs(1)
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		return run(cmd, args, o)
	}
	f := cmd.Flags()
	f.StringVar(&o.base, "base", apiBase, "API base URL (https; the host must be api.github.com or in --allow-host)")
	f.StringArrayVar(&o.allowHosts, "allow-host", nil, "a GitHub Enterprise Server host the token may be sent to (repeatable)")
	f.StringVar(&o.tokFile, "token-file", "", "file holding the token (default ~/.github-token)")
	f.BoolVar(&o.whatIfAll, "what-if-all", false, "audit as if every group admitted every repository of the organisation (widening check)")
	return cmd
}

// Tally counts the verdicts of a whole run.
type Tally struct{ Flags, Unread int }

func run(cmd *cobra.Command, args []string, o opts) error {
	out := cmd.OutOrStdout()
	if err := checkBase(o.base, o.allowHosts); err != nil {
		return cli.Unanswerable("%v", err)
	}
	for _, a := range args {
		if a == "" || strings.ContainsAny(a, "/ ?#\r\n") {
			return cli.Unanswerable("organisation %q: want a plain name", a)
		}
	}
	tok, err := readToken(o.tokFile)
	if err != nil {
		return cli.Wrap(err)
	}
	g := &api{c: newClient(timeout), base: o.base, tok: tok, whatIfAll: o.whatIfAll}
	var t Tally
	for _, org := range args {
		auditOrg(context.Background(), out, g, org, &t)
	}
	fmt.Fprintf(out, "summary: %d finding(s), %d unread\n", t.Flags, t.Unread)
	switch {
	case t.Flags > 0:
		return &cli.Exit{Code: 1}
	case t.Unread > 0:
		return &cli.Exit{Code: 2}
	}
	return nil
}

type api struct {
	c         *http.Client
	base, tok string
	whatIfAll bool
}

// get returns the status and body; a transport failure is an error.
func (a *api) get(ctx context.Context, path, accept string) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", a.base+path, nil)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+a.tok)
	if accept == "" {
		accept = "application/vnd.github+json"
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	resp, err := a.c.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	if len(b) > maxResponse {
		return resp.StatusCode, nil, fmt.Errorf("GET %s: answer over %d bytes", path, maxResponse)
	}
	return resp.StatusCode, b, nil
}

// getJSON reads one JSON object; any status but 200 is an error (unread).
func (a *api) getJSON(ctx context.Context, path string, v any) error {
	st, b, err := a.get(ctx, path, "")
	if err != nil {
		return err
	}
	if st != 200 {
		return fmt.Errorf("GET %s: HTTP %d", path, st)
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("GET %s: %w", path, err)
	}
	return nil
}

type group struct {
	ID          int64    `json:"id"`
	Name        string   `json:"name"`
	Visibility  string   `json:"visibility"`
	Public      bool     `json:"allows_public_repositories"`
	Restricted  bool     `json:"restricted_to_workflows"`
	SelectedWFs []string `json:"selected_workflows"`
}

type repo struct {
	Name    string `json:"name"`
	Private bool   `json:"private"`
}

func listGroups(ctx context.Context, a *api, org string) ([]group, error) {
	var all []group
	for page := 1; page <= maxPages; page++ {
		var r struct {
			Total  int     `json:"total_count"`
			Groups []group `json:"runner_groups"`
		}
		if err := a.getJSON(ctx, fmt.Sprintf("/orgs/%s/actions/runner-groups?per_page=100&page=%d", org, page), &r); err != nil {
			return nil, err
		}
		all = append(all, r.Groups...)
		if len(r.Groups) == 0 || len(all) >= r.Total {
			return all, nil
		}
	}
	return nil, fmt.Errorf("runner groups: more than %d pages, not read", maxPages)
}

func groupRepos(ctx context.Context, a *api, org string, g group) ([]repo, error) {
	var all []repo
	for page := 1; len(all) <= maxRepos; page++ {
		var path string
		var batch []repo
		total := -1
		if g.Visibility == "all" || a.whatIfAll {
			path = fmt.Sprintf("/orgs/%s/repos?type=all&per_page=100&page=%d", org, page)
			if err := a.getJSON(ctx, path, &batch); err != nil {
				return nil, err
			}
		} else {
			path = fmt.Sprintf("/orgs/%s/actions/runner-groups/%d/repositories?per_page=100&page=%d", org, g.ID, page)
			var r struct {
				Total int    `json:"total_count"`
				Repos []repo `json:"repositories"`
			}
			if err := a.getJSON(ctx, path, &r); err != nil {
				return nil, err
			}
			batch, total = r.Repos, r.Total
		}
		all = append(all, batch...)
		if len(batch) == 0 || (total >= 0 && len(all) >= total) || (total < 0 && len(batch) < 100) {
			return all, nil
		}
	}
	return nil, fmt.Errorf("group %q: more than %d repositories, not read", g.Name, maxRepos)
}

// Verdicts of a workflow file.
type wfVerdict struct {
	Path  string
	Jobs  []string // self-hosted jobs reachable from pull_request_target
	Unrd  []string // reasons this file could not be judged on that point
	Hosts []string // labels seen on self-hosted jobs (information)
}

var hostedRe = regexp.MustCompile(`^(ubuntu|windows|macos)-[A-Za-z0-9._-]+$`)

// judge parses one workflow and reports what pull_request_target reaches.
func judge(path string, src []byte) wfVerdict {
	v := wfVerdict{Path: path}
	var doc map[any]any
	if err := yaml.Unmarshal(src, &doc); err != nil {
		v.Unrd = append(v.Unrd, "not parseable: "+err.Error())
		return v
	}
	on, ok := doc["on"]
	if !ok {
		on, ok = doc[true]
	}
	if !ok {
		v.Unrd = append(v.Unrd, "no `on:` key")
		return v
	}
	if !triggers(on)["pull_request_target"] {
		return v
	}
	jobs, _ := doc["jobs"].(map[string]any)
	if jobsAny, ok := doc["jobs"].(map[any]any); ok && jobs == nil {
		jobs = map[string]any{}
		for k, val := range jobsAny {
			jobs[fmt.Sprint(k)] = val
		}
	}
	names := make([]string, 0, len(jobs))
	for n := range jobs {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		j, _ := jobs[n].(map[string]any)
		if j == nil {
			if jm, ok := jobs[n].(map[any]any); ok {
				j = map[string]any{}
				for k, val := range jm {
					j[fmt.Sprint(k)] = val
				}
			}
		}
		if _, reuse := j["uses"]; reuse {
			v.Unrd = append(v.Unrd, fmt.Sprintf("job %s calls a reusable workflow: its runs-on is not opened", n))
			continue
		}
		labels, dynamic := runsOn(j["runs-on"])
		if dynamic {
			v.Unrd = append(v.Unrd, fmt.Sprintf("job %s: runs-on is an expression", n))
			continue
		}
		if len(labels) == 0 {
			v.Unrd = append(v.Unrd, fmt.Sprintf("job %s: no runs-on", n))
			continue
		}
		if !allHosted(labels) {
			v.Jobs = append(v.Jobs, n)
			v.Hosts = append(v.Hosts, strings.Join(labels, ","))
		}
	}
	return v
}

func allHosted(labels []string) bool {
	for _, l := range labels {
		if l == "self-hosted" || !hostedRe.MatchString(l) {
			return false
		}
	}
	return true
}

// triggers returns the event names an `on:` value subscribes to.
func triggers(on any) map[string]bool {
	t := map[string]bool{}
	switch x := on.(type) {
	case string:
		t[x] = true
	case []any:
		for _, e := range x {
			t[fmt.Sprint(e)] = true
		}
	case map[string]any:
		for k := range x {
			t[k] = true
		}
	case map[any]any:
		for k := range x {
			t[fmt.Sprint(k)] = true
		}
	}
	return t
}

// runsOn returns the labels of a runs-on value; dynamic is true when any part
// is an expression. A {group: ...} value is a runner group: self-hosted.
func runsOn(v any) (labels []string, dynamic bool) {
	add := func(s string) {
		if strings.Contains(s, "${{") {
			dynamic = true
			return
		}
		labels = append(labels, s)
	}
	switch x := v.(type) {
	case string:
		add(x)
	case []any:
		for _, e := range x {
			add(fmt.Sprint(e))
		}
	case map[string]any:
		if g, ok := x["group"]; ok {
			add("group:" + fmt.Sprint(g))
		}
		if l, ok := x["labels"]; ok {
			sub, d := runsOn(l)
			labels, dynamic = append(labels, sub...), dynamic || d
		}
	case map[any]any:
		m := map[string]any{}
		for k, val := range x {
			m[fmt.Sprint(k)] = val
		}
		return runsOn(m)
	}
	return labels, dynamic
}

type contentEntry struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

// repoVerdicts lists and judges the workflows of a repository's default branch.
func repoVerdicts(ctx context.Context, a *api, org, name string) ([]wfVerdict, error) {
	base := fmt.Sprintf("/repos/%s/%s/contents/.github/workflows", org, name)
	st, b, err := a.get(ctx, base, "")
	if err != nil {
		return nil, err
	}
	if st == 404 {
		return nil, nil // no workflow directory: nothing can run
	}
	if st != 200 {
		return nil, fmt.Errorf("GET %s: HTTP %d", base, st)
	}
	var ents []contentEntry
	if err := json.Unmarshal(b, &ents); err != nil {
		return nil, fmt.Errorf("GET %s: %w", base, err)
	}
	var out []wfVerdict
	n := 0
	for _, e := range ents {
		if e.Type != "file" || !(strings.HasSuffix(e.Name, ".yml") || strings.HasSuffix(e.Name, ".yaml")) {
			continue
		}
		if n++; n > maxWorkflows {
			return out, fmt.Errorf("%s/%s: more than %d workflows, the rest not read", org, name, maxWorkflows)
		}
		p := base + "/" + url.PathEscape(e.Name)
		st, body, err := a.get(ctx, p, "application/vnd.github.raw+json")
		if err != nil || st != 200 {
			v := wfVerdict{Path: e.Name, Unrd: []string{"file not read"}}
			out = append(out, v)
			continue
		}
		out = append(out, judge(e.Name, body))
	}
	return out, nil
}

func auditOrg(ctx context.Context, out io.Writer, a *api, org string, t *Tally) {
	unread := func(format string, x ...any) {
		t.Unread++
		fmt.Fprintf(out, "UNREAD %s\n", fmt.Sprintf(format, x...))
	}
	flag := func(kind, format string, x ...any) {
		t.Flags++
		fmt.Fprintf(out, "FLAG   %s %s\n", kind, fmt.Sprintf(format, x...))
	}
	var ap struct {
		Policy string `json:"approval_policy"`
	}
	if err := a.getJSON(ctx, "/orgs/"+org+"/actions/permissions/fork-pr-contributor-approval", &ap); err != nil {
		unread("%s: fork pull request approval: %v", org, err)
	} else if ap.Policy != wantApproval {
		flag("ORG", "%s: fork pull request approval is %q, want %q", org, ap.Policy, wantApproval)
	} else {
		fmt.Fprintf(out, "ok     %s: fork pull request approval %s\n", org, ap.Policy)
	}
	groups, err := listGroups(ctx, a, org)
	if err != nil {
		unread("%s: runner groups: %v", org, err)
		return
	}
	cache := map[string][]wfVerdict{}
	cacheErr := map[string]error{}
	for _, g := range groups {
		restr := "unrestricted"
		if g.Restricted {
			restr = fmt.Sprintf("restricted_to_workflows=%v", g.SelectedWFs)
		}
		if !g.Public {
			fmt.Fprintf(out, "ok     %s group %q (id %d, %s): public repositories not admitted\n", org, g.Name, g.ID, g.Visibility)
			continue
		}
		repos, err := groupRepos(ctx, a, org, g)
		if err != nil {
			unread("%s group %q: repositories: %v", org, g.Name, err)
			continue
		}
		var pub []string
		for _, r := range repos {
			if !r.Private {
				pub = append(pub, r.Name)
			}
		}
		sort.Strings(pub)
		fmt.Fprintf(out, "group  %s %q (id %d, visibility=%s, allows_public=true, %s): %d public repo(s) admitted %v\n",
			org, g.Name, g.ID, g.Visibility, restr, len(pub), pub)
		for _, r := range pub {
			key := org + "/" + r
			vs, seen := cache[key]
			if !seen {
				vs, cacheErr[key] = repoVerdicts(ctx, a, org, r)
				cache[key] = vs
			}
			if e := cacheErr[key]; e != nil {
				unread("%s group %q: %s: workflows: %v", org, g.Name, key, e)
			}
			for _, v := range vs {
				for i, j := range v.Jobs {
					flag("JOB", "%s group %q: %s %s job %q (runs-on %s) is reachable from pull_request_target", org, g.Name, key, v.Path, j, v.Hosts[i])
				}
				for _, u := range v.Unrd {
					unread("%s group %q: %s %s: %s", org, g.Name, key, v.Path, u)
				}
			}
		}
	}
}

// isTestBase reports a loopback http base, which tests use. The base is
// parsed, not prefix-matched: "http://127.0.0.1:1@evil.example/" starts with
// the loopback prefix but its host is evil.example.
func isTestBase(base string) bool {
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "http" || u.User != nil || u.Port() == "" {
		return false
	}
	h := u.Hostname()
	return h == "127.0.0.1" || h == "::1"
}

// checkBase refuses, before any request, a base the fleet token may not be
// sent to: only https://api.github.com, a host named in --allow-host (a GitHub
// Enterprise Server), or a loopback http test base. The refusal names the host.
func checkBase(base string, allow []string) error {
	if isTestBase(base) {
		return nil
	}
	u, err := url.Parse(base)
	if err != nil {
		return fmt.Errorf("base %q: not a URL", base)
	}
	if u.Scheme != "https" || u.User != nil || (u.Port() != "" && u.Port() != "443") {
		return fmt.Errorf("base %q: https only, with no credentials and no custom port (host %s)", base, u.Hostname())
	}
	h := strings.ToLower(u.Hostname())
	if h == "api.github.com" {
		return nil
	}
	for _, a := range allow {
		if strings.EqualFold(a, h) {
			return nil
		}
	}
	return fmt.Errorf("base host %q is not api.github.com and not in --allow-host: the token is never sent to it", h)
}
