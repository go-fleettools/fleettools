package main

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-fleettools/fleettools/internal/cli"
)

// fake serves a canned GitHub: path -> (status, body).
type fake map[string]struct {
	st   int
	body string
}

func (f fake) serve(t *testing.T) *httptest.Server {
	t.Helper()
	f = maps.Clone(f) // a test may edit its map after serving; the handler reads a snapshot
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("no token on %s", r.URL)
		}
		e, ok := f[r.URL.Path+"?"+r.URL.RawQuery]
		if !ok {
			e, ok = f[r.URL.Path]
		}
		if !ok {
			e.st = 404
		}
		switch e.st {
		case -1: // drop the connection
			panic(http.ErrAbortHandler)
		case -2: // promise more bytes than are sent
			w.Header().Set("Content-Length", "100")
			fmt.Fprint(w, e.body)
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler)
		}
		w.WriteHeader(e.st)
		fmt.Fprint(w, e.body)
	}))
	t.Cleanup(s.Close)
	return s
}

func drive(t *testing.T, base string, args ...string) (string, int) {
	t.Helper()
	out, code, _ := driveErr(t, base, args...)
	return out, code
}

func driveErr(t *testing.T, base string, args ...string) (string, int, error) {
	t.Helper()
	old := readToken
	readToken = func(string) (string, error) { return "tok", nil }
	t.Cleanup(func() { readToken = old })
	return driveWith(base, args...)
}

func driveWith(base string, args ...string) (string, int, error) {
	var out bytes.Buffer
	cmd := RootCmd()
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(append([]string{"--base", base}, args...))
	err := cmd.Execute()
	code := 0
	var e *cli.Exit
	if errors.As(err, &e) {
		code = e.Code
	} else if err != nil {
		code = 2
	}
	return out.String(), code, err
}

type resp = struct {
	st   int
	body string
}

func TestRefusalsSayWhy(t *testing.T) {
	_, _, err := driveErr(t, "http://example.com", "o")
	if err == nil || !strings.Contains(err.Error(), "https only") {
		t.Errorf("plain http: %v", err)
	}
	_, _, err = driveErr(t, "https://api.github.com", "a/b")
	if err == nil || !strings.Contains(err.Error(), "plain name") {
		t.Errorf("bad org: %v", err)
	}
	_, _, err = driveErr(t, "https://api.github.com", "")
	if err == nil || !strings.Contains(err.Error(), "plain name") {
		t.Errorf("empty org: %v", err)
	}
}

func TestTokenFailureIsUnanswerable(t *testing.T) {
	old := readToken
	readToken = func(string) (string, error) { return "", errors.New("no token file") }
	t.Cleanup(func() { readToken = old })
	_, code, err := driveWith("https://api.github.com", "o")
	if code != 2 || err == nil || !strings.Contains(err.Error(), "no token file") {
		t.Fatalf("code %d err %v", code, err)
	}
}

func TestHelpDoesNotWork(t *testing.T) {
	out, code := drive(t, "https://api.github.com", "--help")
	if code != 0 || strings.Contains(out, "summary:") || !strings.Contains(out, "runnerguard") {
		t.Fatalf("code %d\n%s", code, out)
	}
}

func TestTransportFailuresAreNamedNotHTTP0(t *testing.T) {
	// bad URL: the request cannot even be built
	out, code := drive(t, "http://127.0.0.1:1%zz", "o")
	if code != 2 || strings.Contains(out, "HTTP 0") || !strings.Contains(out, "UNREAD") {
		t.Errorf("unbuildable: code %d\n%s", code, out)
	}
	// nothing listening
	s := fake{}.serve(t)
	s.Close()
	out, code = drive(t, s.URL, "o")
	if code != 2 || strings.Contains(out, "HTTP 0") || !strings.Contains(out, "refused") {
		t.Errorf("closed: code %d\n%s", code, out)
	}
	// body cut short
	f := world("all_external_contributors", "on: push\n")
	f["/orgs/o/actions/permissions/fork-pr-contributor-approval"] = resp{-2, `{"approval`}
	s2 := f.serve(t)
	out, code = drive(t, s2.URL, "o")
	if code != 2 || !strings.Contains(out, "unexpected EOF") {
		t.Errorf("cut: code %d\n%s", code, out)
	}
}

func TestOversizedAnswerIsUnread(t *testing.T) {
	f := world("all_external_contributors", "on: push\n")
	f["/orgs/o/actions/permissions/fork-pr-contributor-approval"] = resp{200, strings.Repeat("x", maxResponse+10)}
	s := f.serve(t)
	out, code := drive(t, s.URL, "o")
	if code != 2 || !strings.Contains(out, "answer over") {
		t.Fatalf("code %d\n%s", code, out[:min(len(out), 400)])
	}
}

func TestJSONThatIsNotJSONIsUnread(t *testing.T) {
	f := world("all_external_contributors", "on: push\n")
	f["/orgs/o/actions/permissions/fork-pr-contributor-approval"] = resp{200, `not json`}
	s := f.serve(t)
	out, code := drive(t, s.URL, "o")
	if code != 2 || !strings.Contains(out, "invalid character") {
		t.Fatalf("code %d\n%s", code, out)
	}
}

func TestGroupsArePagedUntilTotal(t *testing.T) {
	f := world("all_external_contributors", "on: pull_request_target\njobs:\n  b:\n    runs-on: x\n")
	delete(f, "/orgs/o/actions/runner-groups")
	f["/orgs/o/actions/runner-groups?per_page=100&page=1"] = resp{200, `{"total_count":2,"runner_groups":[{"id":3,"name":"first","visibility":"selected","allows_public_repositories":true}]}`}
	f["/orgs/o/actions/runner-groups?per_page=100&page=2"] = resp{200, `{"total_count":2,"runner_groups":[{"id":4,"name":"second","visibility":"selected","allows_public_repositories":true}]}`}
	f["/orgs/o/actions/runner-groups/4/repositories"] = resp{200, reposOne}
	s := f.serve(t)
	out, code := drive(t, s.URL, "o")
	if code != 1 || !strings.Contains(out, `group "first"`) || !strings.Contains(out, `group "second"`) {
		t.Fatalf("code %d\n%s", code, out)
	}
}

func TestGroupsThatNeverEndAreUnread(t *testing.T) {
	f := world("all_external_contributors", "on: push\n")
	f["/orgs/o/actions/runner-groups"] = resp{200, `{"total_count":9999,"runner_groups":[{"id":3,"name":"g","visibility":"selected","allows_public_repositories":false}]}`}
	s := f.serve(t)
	out, code := drive(t, s.URL, "o")
	if code != 2 || !strings.Contains(out, "more than 50 pages") {
		t.Fatalf("code %d\n%s", code, out)
	}
}

func TestGroupRepositoriesUnreadIsNamed(t *testing.T) {
	f := world("all_external_contributors", "on: push\n")
	f["/orgs/o/actions/runner-groups/3/repositories"] = resp{500, ``}
	s := f.serve(t)
	out, code := drive(t, s.URL, "o")
	if code != 2 || !strings.Contains(out, `group "o-linux": repositories`) {
		t.Fatalf("selected: code %d\n%s", code, out)
	}
	f["/orgs/o/actions/runner-groups"] = resp{200, `{"total_count":1,"runner_groups":[{"id":1,"name":"Default","visibility":"all","allows_public_repositories":true}]}`}
	f["/orgs/o/repos"] = resp{500, ``}
	s2 := f.serve(t)
	out, code = drive(t, s2.URL, "o")
	if code != 2 || !strings.Contains(out, `group "Default": repositories`) {
		t.Fatalf("all: code %d\n%s", code, out)
	}
}

func TestWorkflowListingFailuresAreUnread(t *testing.T) {
	dir := "/repos/o/pub/contents/.github/workflows"
	for name, r := range map[string]resp{
		"500":     {500, ``},
		"dropped": {-1, ``},
		"notjson": {200, `{`},
	} {
		f := world("all_external_contributors", "on: push\n")
		f[dir] = r
		s := f.serve(t)
		out, code := drive(t, s.URL, "o")
		if code != 2 || !strings.Contains(out, "o/pub: workflows") {
			t.Errorf("%s: code %d\n%s", name, code, out)
		}
		want := map[string]string{"500": "HTTP 500", "dropped": "EOF", "notjson": "unexpected end of JSON"}[name]
		if !strings.Contains(out, want) || strings.Contains(out, "HTTP 0") {
			t.Errorf("%s: want %q, not HTTP 0:\n%s", name, want, out)
		}
	}
}

func TestWorkflowFileNotReadIsUnread(t *testing.T) {
	f := world("all_external_contributors", "on: push\n")
	f["/repos/o/pub/contents/.github/workflows/ci.yml"] = resp{-1, ``}
	s := f.serve(t)
	out, code := drive(t, s.URL, "o")
	if code != 2 || !strings.Contains(out, "file not read") {
		t.Errorf("dropped: code %d\n%s", code, out)
	}
	f["/repos/o/pub/contents/.github/workflows/ci.yml"] = resp{500, ``}
	s2 := f.serve(t)
	out, code = drive(t, s2.URL, "o")
	if code != 2 || !strings.Contains(out, "file not read") {
		t.Errorf("500: code %d\n%s", code, out)
	}
}

func TestTooManyWorkflowsIsUnread(t *testing.T) {
	var sb strings.Builder
	sb.WriteString("[")
	for i := 0; i <= maxWorkflows; i++ {
		if i > 0 {
			sb.WriteString(",")
		}
		fmt.Fprintf(&sb, `{"name":"w%d.yml","type":"file"}`, i)
	}
	sb.WriteString("]")
	f := world("all_external_contributors", "on: push\n")
	f["/repos/o/pub/contents/.github/workflows"] = resp{200, sb.String()}
	s := f.serve(t)
	out, code := drive(t, s.URL, "o")
	if code != 2 || !strings.Contains(out, "more than 200 workflows") {
		t.Fatalf("code %d\n%s", code, out[:min(len(out), 600)])
	}
}

const groupsOne = `{"total_count":1,"runner_groups":[{"id":3,"name":"o-linux","visibility":"selected","allows_public_repositories":true,"restricted_to_workflows":false,"selected_workflows":[]}]}`
const reposOne = `{"total_count":2,"repositories":[{"name":"pub","private":false},{"name":"priv","private":true}]}`
const dirOne = `[{"name":"ci.yml","type":"file"},{"name":"README","type":"file"}]`

func world(policy, wf string) fake {
	return fake{
		"/orgs/o/actions/permissions/fork-pr-contributor-approval": {200, `{"approval_policy":"` + policy + `"}`},
		"/orgs/o/actions/runner-groups":                            {200, groupsOne},
		"/orgs/o/actions/runner-groups/3/repositories":             {200, reposOne},
		"/repos/o/pub/contents/.github/workflows":                  {200, dirOne},
		"/repos/o/pub/contents/.github/workflows/ci.yml":           {200, wf},
	}
}

func TestCleanOrgExitsZero(t *testing.T) {
	s := world("all_external_contributors", "on: pull_request\njobs:\n  a:\n    runs-on: o-linux\n").serve(t)
	out, code := drive(t, s.URL, "o")
	if code != 0 || !strings.Contains(out, "summary: 0 finding(s), 0 unread") {
		t.Fatalf("code %d\n%s", code, out)
	}
	if strings.Contains(out, "priv") {
		t.Errorf("a private repository was listed as admitted:\n%s", out)
	}
}

func TestWeakApprovalIsFlagged(t *testing.T) {
	s := world("first_time_contributors", "on: push\njobs: {}\n").serve(t)
	out, code := drive(t, s.URL, "o")
	if code != 1 || !strings.Contains(out, `FLAG   ORG o: fork pull request approval is "first_time_contributors"`) {
		t.Fatalf("code %d\n%s", code, out)
	}
}

func TestPullRequestTargetReachingSelfHostedIsFlagged(t *testing.T) {
	for name, wf := range map[string]string{
		"map":  "on:\n  pull_request_target:\n    types: [opened]\njobs:\n  b:\n    runs-on: o-linux\n",
		"list": "on: [push, pull_request_target]\njobs:\n  b:\n    runs-on: [self-hosted, linux]\n",
		"str":  "on: pull_request_target\njobs:\n  b:\n    runs-on:\n      group: o-linux\n",
	} {
		s := world("all_external_contributors", wf).serve(t)
		out, code := drive(t, s.URL, "o")
		if code != 1 || !strings.Contains(out, `FLAG   JOB o group "o-linux": o/pub ci.yml job "b"`) {
			t.Errorf("%s: code %d\n%s", name, code, out)
		}
	}
}

func TestPullRequestTargetOnGitHubHostedIsClean(t *testing.T) {
	s := world("all_external_contributors", "on: pull_request_target\njobs:\n  b:\n    runs-on: ubuntu-latest\n  c:\n    runs-on: [windows-2022]\n").serve(t)
	out, code := drive(t, s.URL, "o")
	if code != 0 {
		t.Fatalf("code %d\n%s", code, out)
	}
}

func TestExpressionAndReusableAreUnreadNotClean(t *testing.T) {
	s := world("all_external_contributors", "on: pull_request_target\njobs:\n  b:\n    runs-on: ${{ matrix.os }}\n  c:\n    uses: ./.github/workflows/x.yml\n").serve(t)
	out, code := drive(t, s.URL, "o")
	if code != 2 || !strings.Contains(out, "runs-on is an expression") || !strings.Contains(out, "reusable workflow") {
		t.Fatalf("code %d\n%s", code, out)
	}
}

func TestAFindingBeatsUnread(t *testing.T) {
	f := world("first_time_contributors", "on: pull_request_target\njobs:\n  b:\n    runs-on: ${{ x }}\n")
	s := f.serve(t)
	_, code := drive(t, s.URL, "o")
	if code != 1 {
		t.Fatalf("code %d, want 1", code)
	}
}

func TestUnreadSettingIsNotClean(t *testing.T) {
	f := world("all_external_contributors", "on: push\njobs: {}\n")
	f["/orgs/o/actions/permissions/fork-pr-contributor-approval"] = struct {
		st   int
		body string
	}{403, `{}`}
	s := f.serve(t)
	out, code := drive(t, s.URL, "o")
	if code != 2 || !strings.Contains(out, "UNREAD o: fork pull request approval") {
		t.Fatalf("code %d\n%s", code, out)
	}
}

func TestUnreadGroupsListStopsTheOrg(t *testing.T) {
	f := world("all_external_contributors", "on: push\n")
	delete(f, "/orgs/o/actions/runner-groups")
	s := f.serve(t)
	out, code := drive(t, s.URL, "o")
	if code != 2 || !strings.Contains(out, "runner groups") {
		t.Fatalf("code %d\n%s", code, out)
	}
}

func TestGroupThatDoesNotAdmitPublicIsNotWalked(t *testing.T) {
	f := world("all_external_contributors", "on: pull_request_target\njobs:\n  b:\n    runs-on: x\n")
	f["/orgs/o/actions/runner-groups"] = struct {
		st   int
		body string
	}{200, `{"total_count":1,"runner_groups":[{"id":3,"name":"g","visibility":"selected","allows_public_repositories":false}]}`}
	s := f.serve(t)
	out, code := drive(t, s.URL, "o")
	if code != 0 || !strings.Contains(out, "public repositories not admitted") {
		t.Fatalf("code %d\n%s", code, out)
	}
}

func TestVisibilityAllWalksTheOrgsRepos(t *testing.T) {
	f := world("all_external_contributors", "on: pull_request_target\njobs:\n  b:\n    runs-on: x\n")
	f["/orgs/o/actions/runner-groups"] = struct {
		st   int
		body string
	}{200, `{"total_count":1,"runner_groups":[{"id":1,"name":"Default","visibility":"all","allows_public_repositories":true}]}`}
	f["/orgs/o/repos"] = struct {
		st   int
		body string
	}{200, `[{"name":"pub","private":false}]`}
	s := f.serve(t)
	out, code := drive(t, s.URL, "o")
	if code != 1 || !strings.Contains(out, "FLAG   JOB") {
		t.Fatalf("code %d\n%s", code, out)
	}
}

func TestWhatIfAllWalksReposTheGroupDoesNotAdmit(t *testing.T) {
	f := world("all_external_contributors", "on: pull_request_target\njobs:\n  b:\n    runs-on: x\n")
	f["/orgs/o/repos"] = struct {
		st   int
		body string
	}{200, `[{"name":"pub","private":false},{"name":"other","private":false}]`}
	f["/repos/o/other/contents/.github/workflows"] = f["/repos/o/pub/contents/.github/workflows"]
	f["/repos/o/other/contents/.github/workflows/ci.yml"] = f["/repos/o/pub/contents/.github/workflows/ci.yml"]
	s := f.serve(t)
	out, code := drive(t, s.URL, "--what-if-all", "o")
	if code != 1 || !strings.Contains(out, "o/other ci.yml") {
		t.Fatalf("code %d\n%s", code, out)
	}
	if out, code := drive(t, s.URL, "o"); strings.Contains(out, "o/other") {
		t.Fatalf("without the flag, code %d\n%s", code, out)
	}
}

func TestNoWorkflowDirectoryIsClean(t *testing.T) {
	f := world("all_external_contributors", "")
	delete(f, "/repos/o/pub/contents/.github/workflows")
	s := f.serve(t)
	if out, code := drive(t, s.URL, "o"); code != 0 {
		t.Fatalf("code %d\n%s", code, out)
	}
}

func TestUnparseableWorkflowIsUnread(t *testing.T) {
	s := world("all_external_contributors", "on: [\n").serve(t)
	out, code := drive(t, s.URL, "o")
	if code != 2 || !strings.Contains(out, "not parseable") {
		t.Fatalf("code %d\n%s", code, out)
	}
}

func TestRefusals(t *testing.T) {
	if _, code := drive(t, "http://example.com", "o"); code != 2 {
		t.Errorf("plain http base: code %d", code)
	}
	if _, code := drive(t, "https://api.github.com", "a/b"); code != 2 {
		t.Errorf("bad org: code %d", code)
	}
}

func TestTriggerForms(t *testing.T) {
	if !triggers("pull_request_target")["pull_request_target"] || triggers(nil)["x"] {
		t.Error("triggers")
	}
}

func TestOnTrueKeyIsRead(t *testing.T) {
	v := judge("w.yml", []byte("true:\n  pull_request_target:\njobs:\n  a:\n    runs-on: mine\n"))
	if len(v.Jobs) != 1 {
		t.Errorf("%+v", v)
	}
}

func TestMissingOnIsUnread(t *testing.T) {
	if v := judge("w.yml", []byte("jobs: {}\n")); len(v.Unrd) != 1 {
		t.Errorf("%+v", v)
	}
}
