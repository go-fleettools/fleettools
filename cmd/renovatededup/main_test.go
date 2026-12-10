package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/go-fleettools/fleettools/internal/cli"
	"github.com/go-fleettools/fleettools/internal/ghclient"
	"github.com/go-fleettools/fleettools/internal/renovatecfg"
)

const orgCfg = `module.exports = { inheritConfig: true, inheritConfigRepoName: '{{parentOrg}}/.github', inheritConfigFileName: 'default.json' };`

type repoSpec struct {
	name     string
	text     string // renovate.json; "" = none
	archived bool
	fork     bool
	trunc    bool
	wf       any // the answer to .github/workflows: nil = the scan did not ask; noWF = no directory
}

// noWF is the answer for a repository with no .github/workflows directory.
var noWF = struct{ none bool }{true}

// wfYml is a tree holding one workflow.
var wfYml = map[string]any{"entries": []map[string]string{{"name": "ci.yml"}}}

type call struct {
	method, path string
	payload      any
}

// fake is an in-memory GitHub: answers derived from the repos, overridable per call.
type fake struct {
	repos    []repoSpec
	orgs     map[string][]repoSpec
	cfg      string
	over     map[string]func() (*ghclient.Response, error) // "METHOD substring"
	calls    []call
	gqlErr   error
	moved    map[string]bool
	contents map[string]string // repo -> text the contents API holds, when it differs
}

func resp(status int, body string) (*ghclient.Response, error) {
	return &ghclient.Response{Status: status, Header: http.Header{}, Body: []byte(body)}, nil
}

func (f *fake) GraphQL(query string, vars map[string]any) ([]byte, error) {
	if f.gqlErr != nil {
		return nil, f.gqlErr
	}
	org, _ := vars["org"].(string)
	repos := f.repos
	if f.orgs != nil {
		repos = f.orgs[org]
	}
	var nodes []string
	for _, r := range repos {
		n := map[string]any{"name": r.name, "isArchived": r.archived, "isFork": r.fork,
			"defaultBranchRef": map[string]any{"name": "main", "target": map[string]any{"oid": "head-" + r.name}}}
		if r.text != "" || r.trunc {
			n["f0"] = map[string]any{"text": r.text, "isTruncated": r.trunc}
		}
		if r.wf == noWF {
			n["wf"] = nil
		} else if r.wf != nil {
			n["wf"] = r.wf
		}
		b, _ := json.Marshal(n)
		nodes = append(nodes, string(b))
	}
	cfg, _ := json.Marshal(f.cfg)
	return []byte(fmt.Sprintf(`{"data":{"organization":{"cfg":{"object":{"text":%s,"isTruncated":false}},"repositories":{"pageInfo":{"hasNextPage":false,"endCursor":""},"nodes":[%s]}}}}`,
		cfg, strings.Join(nodes, ","))), nil
}

func (f *fake) text(name string) string {
	if t, ok := f.contents[name]; ok {
		return t
	}
	for _, rs := range append([][]repoSpec{f.repos}, mapVals(f.orgs)...) {
		for _, r := range rs {
			if r.name == name {
				return r.text
			}
		}
	}
	return ""
}

func mapVals(m map[string][]repoSpec) [][]repoSpec {
	var out [][]repoSpec
	for _, v := range m {
		out = append(out, v)
	}
	return out
}

func (f *fake) Do(method, path string, payload any) (*ghclient.Response, error) {
	f.calls = append(f.calls, call{method, path, payload})
	for k, fn := range f.over {
		if m, sub, _ := strings.Cut(k, " "); m == method && strings.Contains(path, sub) {
			return fn()
		}
	}
	parts := strings.Split(path, "/")
	name := ""
	if len(parts) > 2 {
		name = parts[2]
	}
	switch {
	case method == "GET" && strings.Contains(path, "/git/ref/heads/main"):
		sha := "head-" + name
		if f.moved[name] {
			sha = "other"
		}
		return resp(200, `{"object":{"sha":"`+sha+`"}}`)
	case method == "GET" && strings.Contains(path, "/pulls?"):
		return resp(200, `[]`)
	case method == "GET" && strings.Contains(path, "/git/ref/heads/"+branch):
		return resp(404, `{}`)
	case method == "GET" && strings.Contains(path, "/contents/"):
		return resp(200, fmt.Sprintf(`{"type":"file","encoding":"base64","sha":"blob-%s","content":%q}`,
			name, base64.StdEncoding.EncodeToString([]byte(f.text(name)))))
	case method == "POST" && strings.HasSuffix(path, "/git/refs"):
		return resp(201, `{}`)
	case method == "PUT" && strings.Contains(path, "/contents/"):
		return resp(200, `{}`)
	case method == "POST" && strings.HasSuffix(path, "/pulls"):
		return resp(201, `{"html_url":"https://github.com/`+parts[1]+`/`+name+`/pull/7"}`)
	case method == "DELETE":
		return resp(204, ``)
	}
	return resp(500, `unexpected `+method+" "+path)
}

func (f *fake) writes() []string {
	var w []string
	for _, c := range f.calls {
		if c.method != "GET" {
			w = append(w, c.method+" "+c.path)
		}
	}
	return w
}

func runCmd(f *fake, args ...string) (code int, out, errs string) {
	if f.cfg == "" {
		f.cfg = orgCfg
	}
	var o, e bytes.Buffer
	code = cli.Drive(rootWith(func() (api, error) { return f, nil }), args, &o, &e)
	return code, o.String(), e.String()
}

const stub = `{"extends":["github>acme/.github"]}`
const mixed = "{\n  \"extends\": [\"github>acme/.github\", \"config:base\"],\n  \"labels\": [\"deps\"]\n}\n"

func TestRequiredFlags(t *testing.T) {
	for name, args := range map[string][]string{
		"no flags":      {},
		"no orgs":       {"--max", "3"},
		"no max":        {"--orgs", "acme"},
		"empty orgs":    {"--orgs", "", "--max", "3"},
		"max zero":      {"--orgs", "acme", "--max", "0"},
		"max negative":  {"--orgs", "acme", "--max", "-1"},
		"bad org":       {"--orgs", "ac me", "--max", "3"},
		"only commas":   {"--orgs", ",,", "--max", "3"},
		"stray arg":     {"--orgs", "acme", "--max", "3", "extra"},
		"unknown flag":  {"--orgs", "acme", "--max", "3", "--all"},
		"org with path": {"--orgs", "acme/x", "--max", "3"},
	} {
		f := &fake{repos: []repoSpec{{name: "a", text: stub}}}
		code, out, errs := runCmd(f, args...)
		if code != 2 || len(f.calls) != 0 || strings.Contains(out, "OPENED") {
			t.Errorf("%s: code %d calls %d out %q err %q", name, code, len(f.calls), out, errs)
		}
	}
}

func TestMaxHasNoDefaultAndOrgsHasNoDefault(t *testing.T) {
	c := RootCmd()
	for _, n := range []string{"orgs", "max"} {
		if fl := c.Flags().Lookup(n); fl == nil || fl.DefValue != "" && fl.DefValue != "0" {
			t.Errorf("--%s: %+v", n, fl)
		}
	}
	if c.Flags().Lookup("dry-run") == nil || !strings.HasPrefix(c.Use, "renovatededup --orgs") {
		t.Errorf("use %q", c.Use)
	}
}

func TestDryRunWritesNothingAndPrintsTheDiff(t *testing.T) {
	f := &fake{repos: []repoSpec{{name: "a", text: stub}, {name: "b", text: mixed}}}
	code, out, errs := runCmd(f, "--orgs", "acme", "--max", "5", "--dry-run")
	if code != 0 || len(f.writes()) != 0 {
		t.Fatalf("code %d writes %v err %q\n%s", code, f.writes(), errs, out)
	}
	for _, want := range []string{"acme/a  PLAN  renovate.json STUB", "acme/b  PLAN  renovate.json MIXED", "-  \"extends\": [\"github>acme/.github\", \"config:base\"],", "+  \"extends\": [\"config:base\"],", "2 PR(s) planned"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, "OPENED") {
		t.Error("a dry run opened nothing")
	}
}

func TestOpensInOrderOnTheBranchNeverTheDefault(t *testing.T) {
	f := &fake{repos: []repoSpec{{name: "a", text: mixed}}}
	code, out, errs := runCmd(f, "--orgs", "acme", "--max", "5")
	if code != 0 {
		t.Fatalf("%d %q %q", code, out, errs)
	}
	want := []string{"POST repos/acme/a/git/refs", "PUT repos/acme/a/contents/renovate.json", "POST repos/acme/a/pulls"}
	if fmt.Sprint(f.writes()) != fmt.Sprint(want) {
		t.Fatalf("writes %v", f.writes())
	}
	for _, c := range f.calls {
		switch {
		case c.method == "POST" && strings.HasSuffix(c.path, "/git/refs"):
			p := c.payload.(map[string]string)
			if p["ref"] != "refs/heads/"+branch || p["sha"] != "head-a" {
				t.Errorf("ref payload %v", p)
			}
		case c.method == "PUT":
			p := c.payload.(map[string]string)
			got, _ := base64.StdEncoding.DecodeString(p["content"])
			if p["branch"] != branch || p["branch"] == "main" || p["sha"] != "blob-a" ||
				string(got) != "{\n  \"extends\": [\"config:base\"],\n  \"labels\": [\"deps\"]\n}\n" || !strings.HasPrefix(p["message"], prTitle) {
				t.Errorf("put payload %v (content %q)", p, got)
			}
		case c.method == "POST" && strings.HasSuffix(c.path, "/pulls"):
			p := c.payload.(map[string]any)
			if p["head"] != branch || p["base"] != "main" || p["title"] != prTitle || !strings.Contains(p["body"].(string), "acme/.github") {
				t.Errorf("pull payload %v", p)
			}
		}
	}
	if !strings.Contains(out, "acme/a  OPENED  https://github.com/acme/a/pull/7") || !strings.Contains(out, "1 PR(s) opened") {
		t.Errorf("%s", out)
	}
}

func TestCapReachedIsExit1AndStopsOpening(t *testing.T) {
	f := &fake{repos: []repoSpec{{name: "a", text: stub}, {name: "b", text: stub}, {name: "c", text: stub}}}
	code, out, _ := runCmd(f, "--orgs", "acme", "--max", "2")
	if code != 1 || strings.Count(out, "OPENED") != 2 || strings.Contains(out, "acme/c") || !strings.Contains(out, "cap of 2 reached") {
		t.Fatalf("%d\n%s", code, out)
	}
	// Exactly as many as the cap is done, not work left.
	f = &fake{repos: []repoSpec{{name: "a", text: stub}, {name: "b", text: stub}}}
	if code, out, _ := runCmd(f, "--orgs", "acme", "--max", "2"); code != 0 || strings.Count(out, "OPENED") != 2 {
		t.Fatalf("%d\n%s", code, out)
	}
	// The cap stops later organisations from being scanned at all.
	f = &fake{orgs: map[string][]repoSpec{"one": {{name: "a", text: `{"extends":["github>one/.github"]}`}}, "two": {{name: "b", text: `{"extends":["github>two/.github"]}`}}}}
	code, out, _ = runCmd(f, "--orgs", "one,two", "--max", "1")
	if code != 1 || !strings.Contains(out, "1 organisation(s) not scanned") || strings.Contains(out, "two/b") {
		t.Fatalf("%d\n%s", code, out)
	}
}

func TestSkips(t *testing.T) {
	for name, c := range map[string]struct {
		spec  repoSpec
		over  map[string]func() (*ghclient.Response, error)
		moved bool
		fresh string // contents the API holds instead
		code  int    // the exit status: 0, or 1 when a later run can settle it
		want  string
	}{
		"archived": {spec: repoSpec{name: "a", text: stub, archived: true}, want: "SKIP  archived"},
		"fork":     {spec: repoSpec{name: "a", text: stub, fork: true}, want: "SKIP  fork"},
		"no workflow": {spec: repoSpec{name: "a", text: stub, wf: noWF},
			want: "SKIP  no workflow (no CI to gate a merge; the duplicate matches nothing)"},
		"workflows dir without a yaml": {spec: repoSpec{name: "a", text: stub, wf: map[string]any{"entries": []map[string]string{{"name": "README.md"}}}},
			want: "SKIP  no workflow"},
		"json5": {spec: repoSpec{name: "a", text: `{"extends":["github>acme/.github",]}`}, want: "is not strict JSON, never rewritten"},
		"moved": {spec: repoSpec{name: "a", text: stub}, moved: true, code: 1, want: "default branch main moved since the scan (head-a -> other)"},
		"open pr": {spec: repoSpec{name: "a", text: stub}, over: map[string]func() (*ghclient.Response, error){
			"GET /pulls?": func() (*ghclient.Response, error) {
				return resp(200, `[{"html_url":"https://github.com/acme/a/pull/3"}]`)
			}},
			want: "an open PR from renovate-dedup-preset exists: https://github.com/acme/a/pull/3"},
		"preset before the entry": {spec: repoSpec{name: "a", text: `{"extends":["config:base","github>acme/.github"]}`},
			want: "SKIP  a preset precedes the duplicate entry: removing it changes precedence, fix by hand"},
		"file changed": {spec: repoSpec{name: "a", text: stub}, fresh: stub + " ", code: 1, want: "renovate.json differs from what the scan read"},
		"file gone": {spec: repoSpec{name: "a", text: stub}, over: map[string]func() (*ghclient.Response, error){
			"GET /contents/": func() (*ghclient.Response, error) { return resp(404, `{}`) }}, want: "renovate.json is gone"},
		"default branch gone": {spec: repoSpec{name: "a", text: stub}, over: map[string]func() (*ghclient.Response, error){
			"GET /git/ref/heads/main": func() (*ghclient.Response, error) { return resp(404, `{}`) }}, want: "default branch main is gone"},
	} {
		f := &fake{repos: []repoSpec{c.spec}, over: c.over}
		if c.moved {
			f.moved = map[string]bool{"a": true}
		}
		if c.fresh != "" {
			f.contents = map[string]string{"a": c.fresh}
		}
		code, out, _ := runCmd(f, "--orgs", "acme", "--max", "5")
		if code != c.code || !strings.Contains(out, "acme/a  SKIP") || !strings.Contains(out, c.want) || strings.Contains(out, "OPENED") {
			t.Errorf("%s: code %d\n%s", name, code, out)
		}
		for _, w := range f.writes() {
			if !strings.HasSuffix(w, "/git/refs") {
				t.Errorf("%s: wrote %s", name, w)
			}
		}
	}
}

func TestARepositoryWithAWorkflowIsStillOpened(t *testing.T) {
	f := &fake{repos: []repoSpec{{name: "a", text: stub, wf: wfYml}}}
	code, out, _ := runCmd(f, "--orgs", "acme", "--max", "5")
	if code != 0 || !strings.Contains(out, "acme/a  OPENED") || strings.Contains(out, "no workflow") {
		t.Errorf("code %d\n%s", code, out)
	}
}

func branchAt(sha string) map[string]func() (*ghclient.Response, error) {
	return map[string]func() (*ghclient.Response, error){
		"GET /git/ref/heads/" + branch: func() (*ghclient.Response, error) { return resp(200, `{"object":{"sha":"`+sha+`"}}`) }}
}

// A run that stopped between creating the branch and writing the file leaves a
// branch at the scanned head with nothing on it: the next run uses it.
func TestABranchLeftAtTheScannedHeadIsReused(t *testing.T) {
	f := &fake{repos: []repoSpec{{name: "a", text: stub}}, over: branchAt("head-a")}
	code, out, _ := runCmd(f, "--orgs", "acme", "--max", "5")
	want := []string{"PUT repos/acme/a/contents/renovate.json", "POST repos/acme/a/pulls"}
	if code != 0 || fmt.Sprint(f.writes()) != fmt.Sprint(want) || !strings.Contains(out, "acme/a  OPENED") {
		t.Fatalf("%d %v\n%s", code, f.writes(), out)
	}
	// If the write then fails, the branch is removed again, as for one we made.
	g := &fake{repos: []repoSpec{{name: "a", text: stub}}, over: branchAt("head-a")}
	g.over["PUT /contents/"] = func() (*ghclient.Response, error) { return resp(409, `{}`) }
	if code, _, _ := runCmd(g, "--orgs", "acme", "--max", "5"); code != 2 || !strings.HasSuffix(g.writes()[len(g.writes())-1], "heads/"+branch) {
		t.Fatalf("%d %v", code, g.writes())
	}
}

// Any other branch of that name has commits nobody here wrote: unread, never a
// quiet SKIP that exits 0 forever.
func TestABranchElsewhereWithNoPullRequestIsUnread(t *testing.T) {
	f := &fake{repos: []repoSpec{{name: "a", text: stub}}, over: branchAt("someone-elses-commit")}
	code, out, _ := runCmd(f, "--orgs", "acme", "--max", "5")
	if code != 2 || !strings.Contains(out, "acme/a  UNREAD  branch "+branch+" already exists at someone") || len(f.writes()) != 0 {
		t.Fatalf("%d %v\n%s", code, f.writes(), out)
	}
	// Created by someone between our look and our POST.
	g := &fake{repos: []repoSpec{{name: "a", text: stub}}, over: map[string]func() (*ghclient.Response, error){
		"POST /git/refs": func() (*ghclient.Response, error) { return resp(422, `{}`) }}}
	code, out, _ = runCmd(g, "--orgs", "acme", "--max", "5")
	if code != 2 || !strings.Contains(out, "acme/a  UNREAD  branch "+branch+" appeared") || len(g.writes()) != 1 {
		t.Fatalf("%d %v\n%s", code, g.writes(), out)
	}
}

// A pull request exists even when its answer cannot be read, so it counts.
func TestAnUnreadablePullRequestCountsAgainstMax(t *testing.T) {
	f := &fake{repos: []repoSpec{{name: "a", text: stub}, {name: "b", text: stub}}, over: map[string]func() (*ghclient.Response, error){
		"POST /pulls": func() (*ghclient.Response, error) { return resp(201, `{}`) }}}
	code, out, _ := runCmd(f, "--orgs", "acme", "--max", "1")
	if code != 2 || strings.Contains(out, "acme/b") || !strings.Contains(out, "1 PR(s) opened") {
		t.Fatalf("%d\n%s", code, out)
	}
}

func TestNothingToDoIsExit0(t *testing.T) {
	f := &fake{repos: []repoSpec{{name: "a", text: `{"extends":["config:base"]}`}, {name: "b"}}}
	code, out, _ := runCmd(f, "--orgs", "acme", "--max", "5")
	if code != 0 || len(f.calls) != 0 || !strings.Contains(out, "0 PR(s) opened") {
		t.Fatalf("%d calls %d\n%s", code, len(f.calls), out)
	}
	f = &fake{repos: []repoSpec{{name: "a", text: stub}}, cfg: "{ inheritConfig: false }"}
	if code, out, _ := runCmd(f, "--orgs", "acme", "--max", "5"); code != 0 || len(f.calls) != 0 || !strings.Contains(out, "inheritConfig off") {
		t.Fatalf("%d\n%s", code, out)
	}
}

func TestUnreadIsExit2(t *testing.T) {
	trunc := &fake{repos: []repoSpec{{name: "a", trunc: true}}}
	if code, out, _ := runCmd(trunc, "--orgs", "acme", "--max", "5"); code != 2 || !strings.Contains(out, "UNREAD  renovate.json: truncated") {
		t.Errorf("%d\n%s", code, out)
	}
	scan := &fake{repos: []repoSpec{{name: "a", text: stub}}, gqlErr: errors.New("boom")}
	code, out, _ := runCmd(scan, "--orgs", "acme", "--max", "5")
	if code != 2 || !strings.Contains(out, "acme  UNREAD  boom") || len(scan.writes()) != 0 {
		t.Errorf("%d\n%s", code, out)
	}
	badCfg := &fake{repos: []repoSpec{{name: "a", text: stub}}, cfg: "{ inheritConfig: process.env.X }"}
	if code, out, _ := runCmd(badCfg, "--orgs", "acme", "--max", "5"); code != 2 || !strings.Contains(out, "UNREAD  .github/config.js") || len(badCfg.calls) != 0 {
		t.Errorf("%d\n%s", code, out)
	}
	// 2 outranks 1: a cap reached AND something unread.
	both := &fake{repos: []repoSpec{{name: "b", trunc: true}, {name: "a", text: stub}, {name: "c", text: stub}}}
	if code, _, _ := runCmd(both, "--orgs", "acme", "--max", "1"); code != 2 {
		t.Errorf("code %d", code)
	}
	bad := &fake{repos: []repoSpec{{name: "a b", text: stub}}}
	if code, out, _ := runCmd(bad, "--orgs", "acme", "--max", "5"); code != 2 || !strings.Contains(out, "is not one this command will put in a URL") || len(bad.calls) != 0 {
		t.Errorf("%d\n%s", code, out)
	}
}

func TestReserveStopsTheRunAndSaysHowManyWereOpened(t *testing.T) {
	f := &fake{repos: []repoSpec{{name: "a", text: stub}, {name: "b", text: stub}, {name: "c", text: stub}}}
	f.over = map[string]func() (*ghclient.Response, error){
		"GET repos/acme/b/git/ref/heads/main": func() (*ghclient.Response, error) {
			return nil, &ghclient.ReserveError{Resource: "core", Left: 1000, Reserve: 1000}
		}}
	code, out, errs := runCmd(f, "--orgs", "acme", "--max", "9")
	if code != 2 || strings.Count(out, "OPENED") != 1 || strings.Contains(out, "acme/c") || !strings.Contains(errs, "stopped after 1 PR(s) opened") {
		t.Fatalf("%d\n%s\n%s", code, out, errs)
	}
	g := &fake{repos: []repoSpec{{name: "a", text: stub}, {name: "b", text: stub}}}
	g.over = map[string]func() (*ghclient.Response, error){
		"POST /pulls": func() (*ghclient.Response, error) { return nil, &ghclient.RateLimitError{Status: 403, Secondary: true} }}
	code, out, errs = runCmd(g, "--orgs", "acme", "--max", "9")
	if code != 2 || strings.Contains(out, "acme/b") || !strings.Contains(errs, "stopped after 0 PR(s) opened") {
		t.Fatalf("%d\n%s\n%s", code, out, errs)
	}
	// A rate limit while scanning stops the next organisation too.
	h := &fake{orgs: map[string][]repoSpec{"one": nil, "two": {{name: "b", text: stub}}}, gqlErr: &ghclient.RateLimitError{Status: 403}}
	code, out, _ = runCmd(h, "--orgs", "one,two", "--max", "9")
	if code != 2 || strings.Contains(out, "two  UNREAD") || !strings.Contains(out, "1 organisation(s) not scanned") {
		t.Fatalf("%d\n%s", code, out)
	}
}

func TestAFailureAfterTheBranchWasCreatedRemovesIt(t *testing.T) {
	f := &fake{repos: []repoSpec{{name: "a", text: stub}}, over: map[string]func() (*ghclient.Response, error){
		"PUT /contents/": func() (*ghclient.Response, error) { return resp(409, `{"message":"conflict"}`) }}}
	code, out, _ := runCmd(f, "--orgs", "acme", "--max", "5")
	want := []string{"POST repos/acme/a/git/refs", "PUT repos/acme/a/contents/renovate.json", "DELETE repos/acme/a/git/refs/heads/" + branch}
	if code != 2 || fmt.Sprint(f.writes()) != fmt.Sprint(want) || !strings.Contains(out, "UNREAD  writing renovate.json: HTTP 409") {
		t.Fatalf("%d %v\n%s", code, f.writes(), out)
	}
	// The pull request failing removes the branch as well; the file on it goes with it.
	g := &fake{repos: []repoSpec{{name: "a", text: stub}}, over: map[string]func() (*ghclient.Response, error){
		"POST /pulls": func() (*ghclient.Response, error) { return resp(422, `{"message":"no commits"}`) }}}
	if code, out, _ := runCmd(g, "--orgs", "acme", "--max", "5"); code != 2 || !strings.HasSuffix(g.writes()[len(g.writes())-1], "heads/"+branch) || !strings.Contains(out, "opening the pull request: HTTP 422") {
		t.Fatalf("%d %v\n%s", code, g.writes(), out)
	}
	// If the branch cannot be removed either, both are said.
	h := &fake{repos: []repoSpec{{name: "a", text: stub}}, over: map[string]func() (*ghclient.Response, error){
		"PUT /contents/": func() (*ghclient.Response, error) { return resp(500, `x`) },
		"DELETE":         func() (*ghclient.Response, error) { return nil, errors.New("net down") }}}
	if _, out, _ := runCmd(h, "--orgs", "acme", "--max", "5"); !strings.Contains(out, "could not be removed: net down") {
		t.Fatalf("%s", out)
	}
	// A pull request that was created but unreadable leaves branch and PR alone.
	k := &fake{repos: []repoSpec{{name: "a", text: stub}}, over: map[string]func() (*ghclient.Response, error){
		"POST /pulls": func() (*ghclient.Response, error) { return resp(201, `{}`) }}}
	if code, out, _ := runCmd(k, "--orgs", "acme", "--max", "5"); code != 2 || !strings.Contains(out, "no html_url") || strings.Contains(strings.Join(k.writes(), ","), "DELETE") {
		t.Fatalf("%d %v\n%s", code, k.writes(), out)
	}
	// A refused ref creation writes nothing more.
	m := &fake{repos: []repoSpec{{name: "a", text: stub}}, over: map[string]func() (*ghclient.Response, error){
		"POST /git/refs": func() (*ghclient.Response, error) { return resp(500, `x`) }}}
	if code, out, _ := runCmd(m, "--orgs", "acme", "--max", "5"); code != 2 || len(m.writes()) != 1 || !strings.Contains(out, "creating branch") {
		t.Fatalf("%d %v\n%s", code, m.writes(), out)
	}
}

func TestThreeRefusedTokensInARowStopTheRun(t *testing.T) {
	var rs []repoSpec
	for _, n := range []string{"a", "b", "c", "d", "e"} {
		rs = append(rs, repoSpec{name: n, text: stub})
	}
	f := &fake{repos: rs, over: map[string]func() (*ghclient.Response, error){
		"GET /git/ref/heads/main": func() (*ghclient.Response, error) { return nil, &ghclient.AccessError{Status: 403, Message: "no"} }}}
	code, out, errs := runCmd(f, "--orgs", "acme", "--max", "9")
	if code != 2 || strings.Count(out, "  UNREAD  ") != 3 || strings.Contains(out, "acme/d") || !strings.Contains(errs, "3 repositories in a row refused the token") {
		t.Fatalf("%d\n%s\n%s", code, out, errs)
	}
	// A success in between resets the count (dry run too).
	g := &fake{repos: rs}
	calls := 0
	g.over = map[string]func() (*ghclient.Response, error){
		"GET /git/ref/heads/main": func() (*ghclient.Response, error) {
			calls++
			if calls%2 == 1 {
				return nil, &ghclient.AccessError{Status: 403, Message: "no"}
			}
			return resp(200, `{"object":{"sha":"head-`+string(rune('a'+calls-1))+`"}}`)
		}}
	if code, _, errs := runCmd(g, "--orgs", "acme", "--max", "9", "--dry-run"); strings.Contains(errs, "in a row") {
		t.Fatalf("%d %s", code, errs)
	}
}

func TestStatusAndShapeErrorsAreUnread(t *testing.T) {
	for name, o := range map[string]map[string]func() (*ghclient.Response, error){
		"ref 500":      {"GET /git/ref/heads/main": func() (*ghclient.Response, error) { return resp(500, `x`) }},
		"ref garbage":  {"GET /git/ref/heads/main": func() (*ghclient.Response, error) { return resp(200, `<html>`) }},
		"pulls 500":    {"GET /pulls?": func() (*ghclient.Response, error) { return resp(500, `x`) }},
		"branch 500":   {"GET /git/ref/heads/" + branch: func() (*ghclient.Response, error) { return resp(500, `x`) }},
		"contents 500": {"GET /contents/": func() (*ghclient.Response, error) { return resp(500, `x`) }},
		"contents dir": {"GET /contents/": func() (*ghclient.Response, error) { return resp(200, `{"type":"dir"}`) }},
		"not base64": {"GET /contents/": func() (*ghclient.Response, error) {
			return resp(200, `{"type":"file","encoding":"base64","sha":"s","content":"!!"}`)
		}},
	} {
		f := &fake{repos: []repoSpec{{name: "a", text: stub}}, over: o}
		code, out, _ := runCmd(f, "--orgs", "acme", "--max", "5")
		if code != 2 || !strings.Contains(out, "UNREAD") || len(f.writes()) != 0 {
			t.Errorf("%s: %d %v\n%s", name, code, f.writes(), out)
		}
	}
}

func TestPrText(t *testing.T) {
	in := renovatecfg.Inherited{Repo: "acme/.github", File: "default.json"}
	commit, body := prText("acme", in, "renovate.json", renovatecfg.Stub, []string{"github>acme/.github"})
	for _, w := range []string{"acme/.github", "default.json", "- `github>acme/.github`", "kept on purpose", "`renovate.json`"} {
		if !strings.Contains(body, w) {
			t.Errorf("stub body lacks %q", w)
		}
	}
	// The tool never reads the organisation's requireConfig (go-authn/.github
	// sets "optional"), so no text it writes may assert a value for it.
	for _, text := range []string{body, longHelp} {
		for _, w := range []string{"defaults to", "is skipped)", "defaults to \"required\""} {
			if strings.Contains(text, w) {
				t.Errorf("text asserts what was never read: %q", w)
			}
		}
	}
	if !strings.HasPrefix(commit, prTitle+"\n\n") || strings.Contains(commit, "`") || strings.Contains(commit, "#") {
		t.Errorf("commit %q", commit)
	}
	_, mixedBody := prText("acme", in, ".github/renovate.json", renovatecfg.Mixed, []string{"a", "b"})
	if !strings.Contains(mixedBody, "Only the duplicate entry is removed") || strings.Contains(mixedBody, "requireConfig") || !strings.Contains(mixedBody, "- `a`\n- `b`\n") {
		t.Errorf("mixed body %q", mixedBody)
	}
}

func TestMiniDiff(t *testing.T) {
	before := "1\n2\n3\nOLD\n5\n6\n7\n"
	after := "1\n2\n3\nNEW\n5\n6\n7\n"
	want := "--- p\n+++ p\n 2\n 3\n-OLD\n+NEW\n 5\n 6\n"
	if got := miniDiff("p", before, after); got != want {
		t.Errorf("%q", got)
	}
	// A removed line, near both ends.
	if got := miniDiff("p", "a\nb\n", "a\n"); got != "--- p\n+++ p\n a\n-b\n \n" {
		t.Errorf("%q", got)
	}
	if got := miniDiff("p", "x", "y"); got != "--- p\n+++ p\n-x\n+y\n" {
		t.Errorf("%q", got)
	}
	if got := indent("a\nb\n"); got != "    a\n    b\n" {
		t.Errorf("%q", got)
	}
	if got := ellipsis([]byte(strings.Repeat("x", 300))); len(got) != 203 {
		t.Errorf("%d", len(got))
	}
}

func TestParseOrgsDedupesCaseInsensitively(t *testing.T) {
	got, err := parseOrgs("Acme, acme ,other,")
	if err != nil || fmt.Sprint(got) != "[Acme other]" {
		t.Fatalf("%v %v", got, err)
	}
}

// rawFake answers GraphQL with whatever the test says, and the rest like fake.
type rawFake struct {
	*fake
	answers []string
	vars    []map[string]any
}

func (r *rawFake) GraphQL(q string, vars map[string]any) ([]byte, error) {
	r.vars = append(r.vars, vars)
	i := len(r.vars) - 1
	if i >= len(r.answers) {
		i = len(r.answers) - 1
	}
	return []byte(r.answers[i]), nil
}

func drive(a api, args ...string) (int, string, string) {
	var o, e bytes.Buffer
	code := cli.Drive(rootWith(func() (api, error) { return a, nil }), args, &o, &e)
	return code, o.String(), e.String()
}

func page(cfg string, hasNext bool, cursor string, nodes ...string) string {
	c, _ := json.Marshal(cfg)
	return fmt.Sprintf(`{"data":{"organization":{"cfg":{"object":{"text":%s,"isTruncated":false}},"repositories":{"pageInfo":{"hasNextPage":%v,"endCursor":%q},"nodes":[%s]}}}}`,
		c, hasNext, cursor, strings.Join(nodes, ","))
}

func nodeOf(name, text string) string {
	t, _ := json.Marshal(text)
	return fmt.Sprintf(`{"name":%q,"isArchived":false,"isFork":false,"defaultBranchRef":{"name":"main","target":{"oid":"head-%s"}},"f0":{"text":%s,"isTruncated":false}}`, name, name, t)
}

func TestScanFollowsTheCursor(t *testing.T) {
	r := &rawFake{fake: &fake{repos: []repoSpec{{name: "a", text: stub}, {name: "b", text: stub}}}, answers: []string{
		page(orgCfg, true, "CUR1", nodeOf("a", stub)),
		page(orgCfg, false, "", nodeOf("b", stub)),
	}}
	code, out, _ := drive(r, "--orgs", "acme", "--max", "9", "--dry-run")
	if code != 0 || strings.Count(out, "PLAN") != 2 || len(r.vars) != 2 {
		t.Fatalf("%d %d\n%s", code, len(r.vars), out)
	}
	if _, has := r.vars[0]["cursor"]; has || r.vars[1]["cursor"] != "CUR1" || r.vars[0]["org"] != "acme" || r.vars[0]["first"] != 100 {
		t.Errorf("vars %v", r.vars)
	}
}

func TestScanFailuresAreUnread(t *testing.T) {
	for name, c := range map[string]struct{ answer, want string }{
		"no cursor":      {page(orgCfg, true, "", nodeOf("a", stub)), "gave no cursor"},
		"not json":       {`<html>`, "decoding the GraphQL answer"},
		"truncated cfg":  {`{"data":{"organization":{"cfg":{"object":{"text":"x","isTruncated":true}},"repositories":{"pageInfo":{},"nodes":[]}}}}`, "config.js is truncated"},
		"unparsable cfg": {page("{ inheritConfig: process.env.X }", false, ""), ".github/config.js"},
	} {
		r := &rawFake{fake: &fake{}, answers: []string{c.answer}}
		code, out, _ := drive(r, "--orgs", "acme", "--max", "9")
		if code != 2 || !strings.Contains(out, c.want) || len(r.fake.calls) != 0 {
			t.Errorf("%s: %d\n%s", name, code, out)
		}
	}
}

func TestAnOrganisationWithoutDotGithubHasNothingInherited(t *testing.T) {
	ans := `{"errors":[{"type":"NOT_FOUND","path":["organization","cfg"],"message":"x"}],"data":{"organization":{"cfg":null,"repositories":{"pageInfo":{"hasNextPage":false,"endCursor":""},"nodes":[` + nodeOf("a", stub) + `]}}}}`
	r := &rawFake{fake: &fake{}, answers: []string{ans}}
	code, out, _ := drive(r, "--orgs", "acme", "--max", "9")
	if code != 0 || !strings.Contains(out, "no .github repository") || len(r.fake.calls) != 0 || strings.Contains(out, "PLAN") {
		t.Fatalf("%d\n%s", code, out)
	}
}

func TestTokenOrClientFailureIsExit2(t *testing.T) {
	var o, e bytes.Buffer
	c := rootWith(func() (api, error) { return nil, errors.New("no token file") })
	if code := cli.Drive(c, []string{"--orgs", "acme", "--max", "1"}, &o, &e); code != 2 || !strings.Contains(e.String(), "no token file") {
		t.Fatalf("%d %q", code, e.String())
	}
}

func TestACursorThatNeverEndsIsRefused(t *testing.T) {
	r := &rawFake{fake: &fake{}, answers: []string{page(orgCfg, true, "SAME")}}
	code, out, _ := drive(r, "--orgs", "acme", "--max", "9")
	if code != 2 || !strings.Contains(out, "more than 5000 pages") || len(r.vars) != maxPages {
		t.Fatalf("%d, %d pages\n%s", code, len(r.vars), out)
	}
}

func TestTheRealClientFailsWithoutAToken(t *testing.T) {
	old := readToken
	defer func() { readToken = old }()
	readToken = func(string) (string, error) { return "", errors.New("token file unreadable") }
	var o, e bytes.Buffer
	if code := cli.Drive(RootCmd(), []string{"--orgs", "acme", "--max", "1"}, &o, &e); code != 2 || !strings.Contains(e.String(), "token file unreadable") {
		t.Fatalf("%d %q", code, e.String())
	}
}

func TestACleanOrConfiglessRepositoryIsNotEvenSkipped(t *testing.T) {
	f := &fake{repos: []repoSpec{{name: "a", text: `{"extends":["config:base"]}`}, {name: "b"}}}
	code, out, _ := runCmd(f, "--orgs", "acme", "--max", "5")
	if code != 0 || !strings.Contains(out, "0 skipped") || strings.Contains(out, "SKIP") {
		t.Fatalf("%d\n%s", code, out)
	}
}

func TestACopyThatClassifyCountsAndEditRefuses(t *testing.T) {
	// A repeated key: a JSON reader sees the last, Edit refuses to guess.
	f := &fake{repos: []repoSpec{{name: "a", text: `{"extends":["x"],"extends":["github>acme/.github"]}`}}}
	code, out, _ := runCmd(f, "--orgs", "acme", "--max", "5")
	if code != 0 || !strings.Contains(out, "SKIP  renovate.json cannot be edited safely: ") || len(f.writes()) != 0 {
		t.Fatalf("%d\n%s", code, out)
	}
}

func TestAFailedPullListIsUnread(t *testing.T) {
	f := &fake{repos: []repoSpec{{name: "a", text: stub}}, over: map[string]func() (*ghclient.Response, error){
		"GET /pulls?": func() (*ghclient.Response, error) { return nil, errors.New("net down") }}}
	code, out, _ := runCmd(f, "--orgs", "acme", "--max", "5")
	if code != 2 || !strings.Contains(out, "UNREAD  net down") || len(f.writes()) != 0 {
		t.Fatalf("%d\n%s", code, out)
	}
}

func TestBlankOrgsIsRefused(t *testing.T) {
	f := &fake{}
	if code, out, errs := runCmd(f, "--orgs", " ", "--max", "1"); code != 2 || len(f.calls) != 0 {
		t.Fatalf("%d %q %q", code, out, errs)
	}
}
