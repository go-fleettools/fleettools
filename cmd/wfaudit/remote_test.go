package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	tokenValue = "ghp_remotetesttoken000000000000000000"
	wfWrite    = "name: ci\non: [push]\npermissions: write-all\njobs:\n  b:\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo hi\n"
	wfClean    = "name: ci\non: [push]\npermissions:\n  contents: read\njobs:\n  b:\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo hi\n"
	// two rules: dangerous-trigger (MEDIUM) and excessive-permissions (HIGH)
	wfTwo = "name: ci\non: pull_request_target\npermissions: write-all\njobs:\n  b:\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo hi\n"
)

type fakeResp struct {
	status int
	body   string
	link   string
}

// fakeGH is the REST API as far as wfaudit --repos reads it. Nothing here is
// the real API: the tests never leave 127.0.0.1.
type fakeGH struct {
	t         *testing.T
	srv       *httptest.Server
	mu        sync.Mutex
	paths     []string
	auths     []string
	routes    map[string]fakeResp
	remaining int
	counter   int
}

func newFake(t *testing.T) *fakeGH {
	f := &fakeGH{t: t, routes: map[string]fakeResp{}, remaining: 5000}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeGH) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.URL.Path == "/rate_limit" {
		fmt.Fprintf(w, `{"resources":{"core":{"remaining":%d},"graphql":{"remaining":%d}}}`, f.remaining, f.remaining)
		return
	}
	f.paths = append(f.paths, r.URL.RequestURI())
	f.auths = append(f.auths, r.Header.Get("Authorization"))
	f.remaining--
	w.Header().Set("X-RateLimit-Remaining", strconv.Itoa(f.remaining))
	rt, ok := f.routes[r.URL.RequestURI()]
	if !ok {
		rt = fakeResp{status: 404, body: `{"message":"Not Found"}`}
	}
	if rt.link != "" {
		w.Header().Set("Link", rt.link)
	}
	if rt.status != 0 {
		w.WriteHeader(rt.status)
	}
	fmt.Fprint(w, rt.body)
}

func (f *fakeGH) hex() string {
	f.counter++
	return fmt.Sprintf("%040x", 0xabc0000+f.counter)
}

func (f *fakeGH) route(uri string, status int, body string) {
	f.routes[uri] = fakeResp{status: status, body: body}
}

type fakeRepo struct {
	full             string
	archived, fork   bool
	private          bool
	branch           string
	files            map[string]string // path -> content, under .github/workflows
	sha              string            // filled by add
	treeOverride     string            // replaces the tree answer
	blobStatus       int
	blobBodyOverride string
}

func (r fakeRepo) info() string {
	b := r.branch
	if b == "" {
		b = "main"
	}
	return fmt.Sprintf(`{"full_name":%q,"archived":%t,"fork":%t,"private":%t,"default_branch":%q}`, r.full, r.archived, r.fork, r.private, b)
}

// add registers the repository's own routes and returns its head SHA.
func (f *fakeGH) add(r fakeRepo) string {
	if r.branch == "" {
		r.branch = "main"
	}
	sha, tree := f.hex(), f.hex()
	f.route("/repos/"+r.full, 200, r.info())
	f.route("/repos/"+r.full+"/branches/"+r.branch, 200,
		fmt.Sprintf(`{"commit":{"sha":%q,"commit":{"tree":{"sha":%q}}}}`, sha, tree))
	type ent struct {
		Path string `json:"path"`
		Mode string `json:"mode"`
		Type string `json:"type"`
		SHA  string `json:"sha"`
		Size int64  `json:"size"`
	}
	ents := []ent{{"README.md", "100644", "blob", f.hex(), 3}, {".github", "040000", "tree", f.hex(), 0}}
	for p, content := range r.files {
		b := f.hex()
		ents = append(ents, ent{p, "100644", "blob", b, int64(len(content))})
		body := fmt.Sprintf(`{"encoding":"base64","content":%q}`, base64.StdEncoding.EncodeToString([]byte(content)))
		if r.blobBodyOverride != "" {
			body = r.blobBodyOverride
		}
		st := 200
		if r.blobStatus != 0 {
			st = r.blobStatus
		}
		f.route("/repos/"+r.full+"/git/blobs/"+b, st, body)
	}
	tb, _ := json.Marshal(map[string]any{"truncated": false, "tree": ents})
	body := string(tb)
	if r.treeOverride != "" {
		body = r.treeOverride
	}
	f.route("/repos/"+r.full+"/git/trees/"+tree+"?recursive=1", 200, body)
	return sha
}

func (f *fakeGH) list(kind, owner string, repos ...fakeRepo) {
	var infos []string
	for _, r := range repos {
		infos = append(infos, r.info())
	}
	q := "?per_page=100"
	if kind == "orgs" {
		q = "?type=all&per_page=100"
	}
	f.route("/"+kind+"/"+owner+"/repos"+q, 200, "["+strings.Join(infos, ",")+"]")
}

func (f *fakeGH) seen(path string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, p := range f.paths {
		if strings.HasPrefix(p, path) {
			return true
		}
	}
	return false
}

func tokenFile(t *testing.T) string {
	p := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(p, []byte(tokenValue+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func remoteRun(t *testing.T, f *fakeGH, args ...string) (int, string, string) {
	t.Helper()
	oldGap, oldSleep := remoteGap, remoteSleep
	remoteGap = 0
	remoteSleep = func(d time.Duration) {}
	t.Cleanup(func() { remoteGap, remoteSleep = oldGap, oldSleep })
	var out, errb strings.Builder
	all := append([]string{"--repos", "--api-base", f.srv.URL, "--token-file", tokenFile(t)}, args...)
	code := run(all, &out, &errb, nil)
	return code, out.String(), errb.String()
}

func mustHave(t *testing.T, out string, lines ...string) {
	t.Helper()
	have := map[string]bool{}
	for _, l := range strings.Split(out, "\n") {
		have[l] = true
	}
	for _, l := range lines {
		if !have[l] {
			t.Errorf("missing line %q in:\n%s", l, out)
		}
	}
}

func TestRemoteOrgArchivedForkPrivate(t *testing.T) {
	f := newFake(t)
	live := fakeRepo{full: "acme/live", files: map[string]string{".github/workflows/ci.yml": wfWrite}}
	priv := fakeRepo{full: "acme/priv", private: true, files: map[string]string{".github/workflows/ci.yaml": wfClean}}
	old := fakeRepo{full: "acme/old", archived: true, files: map[string]string{".github/workflows/ci.yml": wfWrite}}
	fk := fakeRepo{full: "acme/fk", fork: true, files: map[string]string{".github/workflows/ci.yml": wfWrite}}
	sha := f.add(live)
	f.add(priv)
	f.add(old)
	f.add(fk)
	f.list("orgs", "acme", live, priv, old, fk)

	code, out, errs := remoteRun(t, f, "acme")
	if code != 0 {
		t.Fatalf("exit %d, stderr %q, stdout:\n%s", code, errs, out)
	}
	mustHave(t, out,
		"acme/live@"+sha[:7]+" .github/workflows/ci.yml:3 excessive-permissions HIGH the workflow grants write-all: every scope, to every step",
		"acme/live FINDINGS 1", "acme/priv OK", "acme/old SKIPPED archived", "acme/fk SKIPPED fork",
		"TOTAL acme repos=4 ok=1 findings=1 (HIGH 1, MEDIUM 0, INFO 0) skipped-archived=1 skipped-fork=1 unread=0")
	if strings.Count(out, "@") != 1 {
		t.Errorf("exactly one finding line wanted:\n%s", out)
	}
	// findings first, then the status lines, then the totals
	iF, iS, iT := strings.Index(out, "acme/live@"), strings.Index(out, "acme/live FINDINGS"), strings.Index(out, "TOTAL")
	if !(iF < iS && iS < iT) {
		t.Errorf("order findings/status/totals broken:\n%s", out)
	}
	if f.seen("/repos/acme/old/") || f.seen("/repos/acme/fk/") {
		t.Errorf("a skipped repository was read: %v", f.paths)
	}
	if !f.seen("/repos/acme/priv/git/trees/") {
		t.Errorf("the private repository was not read: %v", f.paths)
	}
	for _, a := range f.auths {
		if a != "Bearer "+tokenValue {
			t.Fatalf("Authorization %q is not the token file's", a)
		}
	}
	if strings.Contains(out+errs, tokenValue) {
		t.Error("the token is printed")
	}
}

func TestRemoteIncludeForks(t *testing.T) {
	f := newFake(t)
	fk := fakeRepo{full: "acme/fk", fork: true, files: map[string]string{".github/workflows/ci.yml": wfWrite}}
	f.add(fk)
	f.list("orgs", "acme", fk)
	_, out, _ := remoteRun(t, f, "acme", "--include-forks")
	mustHave(t, out, "acme/fk FINDINGS 1")
	if strings.Contains(out, "SKIPPED") {
		t.Errorf("fork skipped despite --include-forks:\n%s", out)
	}
}

func TestRemoteUnread403And404(t *testing.T) {
	f := newFake(t)
	f.route("/repos/acme/forbidden", 403, `{"message":"Resource not accessible by personal access token"}`)
	f.route("/repos/acme/blind", 401, `{"message":"Bad credentials"}`)
	f.add(fakeRepo{full: "acme/fine", files: map[string]string{".github/workflows/ci.yml": wfClean}})
	for _, p := range []string{"/orgs/ghost/repos?type=all&per_page=100", "/users/ghost/repos?per_page=100"} {
		f.route(p, 404, `{"message":"Not Found"}`)
	}
	code, out, errs := remoteRun(t, f, "acme/forbidden", "acme/gone", "acme/blind", "acme/fine", "ghost")
	if code != 2 {
		t.Fatalf("exit %d, want 2 (UNREAD); stderr %q", code, errs)
	}
	mustHave(t, out, "UNREAD acme/forbidden 403", "UNREAD acme/gone 404", "UNREAD acme/blind 401", "UNREAD ghost 404", "acme/fine OK",
		"TOTAL acme repos=4 ok=1 findings=0 (HIGH 0, MEDIUM 0, INFO 0) skipped-archived=0 skipped-fork=0 unread=3",
		"TOTAL ghost repos=0 ok=0 findings=0 (HIGH 0, MEDIUM 0, INFO 0) skipped-archived=0 skipped-fork=0 unread=1")
	if !strings.Contains(errs, "4 UNREAD") {
		t.Errorf("stderr should count the UNREAD: %q", errs)
	}
}

func TestRemoteUnreadInsideRepository(t *testing.T) {
	// a tree call and a blob call that fail leave the repository UNREAD
	f := newFake(t)
	blob := fakeRepo{full: "acme/blob403", blobStatus: 403, files: map[string]string{".github/workflows/ci.yml": wfWrite}}
	f.add(blob)
	f.route("/repos/acme/tree404/branches/main", 200, `{"commit":{"sha":"`+f.hex()+`","commit":{"tree":{"sha":"`+f.hex()+`"}}}}`)
	f.route("/repos/acme/tree404", 200, `{"full_name":"acme/tree404","default_branch":"main"}`)
	f.route("/repos/acme/nobranch", 200, `{"full_name":"acme/nobranch","default_branch":"main"}`)
	code, out, _ := remoteRun(t, f, "acme/blob403", "acme/tree404", "acme/nobranch")
	if code != 2 {
		t.Fatalf("exit %d", code)
	}
	mustHave(t, out, "UNREAD acme/blob403 403 .github/workflows/ci.yml", "UNREAD acme/tree404 404", "UNREAD acme/nobranch 404")
}

func TestRemoteRateLimitStopsAndNamesTheRest(t *testing.T) {
	f := newFake(t)
	f.route("/repos/acme/a", 429, `{"message":"API rate limit exceeded"}`)
	f.add(fakeRepo{full: "acme/b", files: map[string]string{".github/workflows/ci.yml": wfClean}})
	code, out, errs := remoteRun(t, f, "acme/a", "acme/b")
	if code != 2 {
		t.Fatalf("exit %d", code)
	}
	mustHave(t, out, "UNREAD acme/a rate-limit")
	// the second one is not read: the limit is the account's, not the repository's
	if f.seen("/repos/acme/b") || !strings.Contains(errs, "rate limit") {
		t.Errorf("run did not stop at the rate limit: paths %v stderr %q", f.paths, errs)
	}
	mustHave(t, out, "UNREAD acme/b rate-limit")
}

func TestRemoteBudgetReserveAtStart(t *testing.T) {
	f := newFake(t)
	f.remaining = 10
	f.add(fakeRepo{full: "acme/a", files: map[string]string{".github/workflows/ci.yml": wfWrite}})
	code, out, errs := remoteRun(t, f, "acme/a")
	if code != 2 {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(errs, "stopped at the core budget reserve: 10 left, 1000 reserved for everything else") ||
		!strings.Contains(errs, "listed as UNREAD") {
		t.Errorf("stderr lacks the reserve message: %q", errs)
	}
	mustHave(t, out, "UNREAD acme/a budget-reserve")
	if len(f.paths) != 0 {
		t.Errorf("a request was sent below the reserve: %v", f.paths)
	}
}

func TestRemoteBudgetReserveMidRun(t *testing.T) {
	f := newFake(t)
	f.remaining = 8
	a := fakeRepo{full: "acme/a", files: map[string]string{".github/workflows/ci.yml": wfWrite}}
	b := fakeRepo{full: "acme/b", files: map[string]string{".github/workflows/ci.yml": wfWrite}}
	f.add(a)
	f.add(b)
	f.list("orgs", "acme", a, b)
	// 8 left; list -> 7, branches -> 6, tree -> 5: at the reserve of 5 nothing more is sent
	code, out, errs := remoteRun(t, f, "acme", "--reserve", "5")
	if code != 2 {
		t.Fatalf("exit %d", code)
	}
	mustHave(t, out, "UNREAD acme/a budget-reserve .github/workflows/ci.yml", "UNREAD acme/b budget-reserve")
	if !strings.Contains(errs, "stopped at the core budget reserve: 5 left, 5 reserved") || !strings.Contains(errs, "--reserve 5") {
		t.Errorf("stderr: %q", errs)
	}
	if len(f.paths) != 3 {
		t.Errorf("want exactly 3 requests before the stop, got %v", f.paths)
	}
}

func TestRemoteFindingAgainstHeadSHAAndTreeSHA(t *testing.T) {
	f := newFake(t)
	r := fakeRepo{full: "solo/lib", branch: "release/1", files: map[string]string{".github/workflows/ci.yml": wfWrite}}
	sha := f.add(r)
	code, out, errs := remoteRun(t, f, "solo/lib")
	if code != 0 {
		t.Fatalf("exit %d: %q %s", code, errs, out)
	}
	mustHave(t, out, "solo/lib@"+sha[:7]+" .github/workflows/ci.yml:3 excessive-permissions HIGH the workflow grants write-all: every scope, to every step")
	if len(f.paths) != 4 || f.paths[0] != "/repos/solo/lib" || f.paths[1] != "/repos/solo/lib/branches/release/1" ||
		!strings.HasPrefix(f.paths[2], "/repos/solo/lib/git/trees/") || !strings.HasSuffix(f.paths[2], "?recursive=1") ||
		!strings.HasPrefix(f.paths[3], "/repos/solo/lib/git/blobs/") {
		t.Errorf("one repo, one branches call, one tree call, one blob: %v", f.paths)
	}
}

func TestRemoteMixedOrgUserAndRepo(t *testing.T) {
	f := newFake(t)
	a := fakeRepo{full: "acme/a", files: map[string]string{".github/workflows/ci.yml": wfClean}}
	b := fakeRepo{full: "bob/mine", files: map[string]string{".github/workflows/ci.yml": wfWrite}}
	l := fakeRepo{full: "solo/lib", files: map[string]string{".github/workflows/ci.yml": wfClean}}
	f.add(a)
	f.add(b)
	f.add(l)
	f.list("orgs", "acme", a)
	f.route("/orgs/bob/repos?type=all&per_page=100", 404, `{"message":"Not Found"}`) // a user, not an org
	f.list("users", "bob", b)
	// acme/a is named twice: once through its org, once alone
	code, out, errs := remoteRun(t, f, "acme", "solo/lib", "bob", "acme/a")
	if code != 0 {
		t.Fatalf("exit %d: %q\n%s", code, errs, out)
	}
	mustHave(t, out, "acme/a OK", "solo/lib OK", "bob/mine FINDINGS 1",
		"TOTAL acme repos=1 ok=1 findings=0 (HIGH 0, MEDIUM 0, INFO 0) skipped-archived=0 skipped-fork=0 unread=0",
		"TOTAL bob repos=1 ok=0 findings=1 (HIGH 1, MEDIUM 0, INFO 0) skipped-archived=0 skipped-fork=0 unread=0",
		"TOTAL solo repos=1 ok=1 findings=0 (HIGH 0, MEDIUM 0, INFO 0) skipped-archived=0 skipped-fork=0 unread=0")
	if strings.Count(out, "acme/a OK") != 1 {
		t.Errorf("a repository named twice is audited twice:\n%s", out)
	}
	if code, _, _ = remoteRun(t, f, "bob", "--fail"); code != 1 {
		t.Errorf("--fail with a HIGH finding: exit %d, want 1", code)
	}
}

func TestRemotePaginationFollowsOnlyTheBase(t *testing.T) {
	f := newFake(t)
	a := fakeRepo{full: "acme/a", files: map[string]string{".github/workflows/ci.yml": wfClean}}
	b := fakeRepo{full: "acme/b", files: map[string]string{".github/workflows/ci.yml": wfClean}}
	f.add(a)
	f.add(b)
	f.routes["/orgs/acme/repos?type=all&per_page=100"] = fakeResp{200, "[" + a.info() + "]", `<` + f.srv.URL + `/orgs/acme/repos?type=all&per_page=100&page=2>; rel="next"`}
	f.routes["/orgs/acme/repos?type=all&per_page=100&page=2"] = fakeResp{200, "[" + b.info() + "]", `<https://evil.example/x>; rel="next"`}
	code, out, errs := remoteRun(t, f, "acme")
	if code != 2 {
		t.Fatalf("exit %d, want 2 (an unfollowed next link is an incomplete listing): %q", code, errs)
	}
	mustHave(t, out, "acme/a OK", "acme/b OK", "UNREAD acme next-link-off-base")
	if f.seen("/x") {
		t.Errorf("the off-base link was requested")
	}
	r := &remote{o: remoteOpts{base: "http://127.0.0.1:1"}}
	if got, ok := r.nextPath(`<http://127.0.0.1:1/orgs/x/repos?page=2>; rel="next"`); got != "orgs/x/repos?page=2" || !ok {
		t.Errorf("nextPath = %q %v", got, ok)
	}
	for _, l := range []string{`<https://evil.example/x>; rel="next"`, `<http://127.0.0.1:12/x>; rel="next"`, `<https://127.0.0.1:1/x>; rel="next"`} {
		if got, ok := r.nextPath(l); got != "" || ok {
			t.Errorf("nextPath(%q) = %q %v, want refused", l, got, ok)
		}
	}
	for _, l := range []string{`<http://127.0.0.1:1/x>; rel="prev"`, ""} {
		if got, ok := r.nextPath(l); got != "" || !ok {
			t.Errorf("nextPath(%q) = %q %v, want no next", l, got, ok)
		}
	}
}

// The spellings apibase accepts must still match the Link header GitHub sends.
func TestRemoteNextLinkMatchesAcceptedBaseSpellings(t *testing.T) {
	const link = `<https://api.github.com/organizations/1/repos?type=all&per_page=100&page=2>; rel="next"`
	for _, base := range []string{"https://api.github.com:443", "https://API.github.com", "https://api.github.com/", "https://api.github.com"} {
		r := &remote{o: remoteOpts{base: base}}
		if got, ok := r.nextPath(link); !ok || got != "organizations/1/repos?type=all&per_page=100&page=2" {
			t.Errorf("base %q: nextPath = %q %v", base, got, ok)
		}
	}
	r := &remote{o: remoteOpts{base: "https://api.github.com:8443"}}
	if _, ok := r.nextPath(link); ok {
		t.Errorf("another port matched")
	}
	r = &remote{o: remoteOpts{base: "https://ghe.example/api/v3"}}
	if got, ok := r.nextPath(`<https://ghe.example/api/v3/orgs/x/repos?page=2>; rel="next"`); !ok || got != "orgs/x/repos?page=2" {
		t.Errorf("path base: %q %v", got, ok)
	}
	if _, ok := r.nextPath(`<https://ghe.example/api/v33/orgs/x/repos?page=2>; rel="next"`); ok {
		t.Errorf("a sibling path matched the base path")
	}
}

// Only a 404 on the FIRST page means the owner is a user.
func TestRemoteOrgLaterPage404IsUnreadNotAFallback(t *testing.T) {
	f := newFake(t)
	a := fakeRepo{full: "acme/a", files: map[string]string{".github/workflows/ci.yml": wfClean}}
	b := fakeRepo{full: "acme/pub", files: map[string]string{".github/workflows/ci.yml": wfClean}}
	f.add(a)
	f.add(b)
	f.routes["/orgs/acme/repos?type=all&per_page=100"] = fakeResp{200, "[" + a.info() + "]", `<` + f.srv.URL + `/orgs/acme/repos?type=all&per_page=100&page=2>; rel="next"`}
	f.list("users", "acme", b) // page 2 of the org is not routed: 404
	code, out, _ := remoteRun(t, f, "acme")
	if code != 2 {
		t.Errorf("exit %d, want 2:\n%s", code, out)
	}
	mustHave(t, out, "acme/a OK", "UNREAD acme 404")
	if f.seen("/users/") || strings.Contains(out, "acme/pub") {
		t.Errorf("fell back to the users listing:\n%s", out)
	}
}

func TestRemoteFullNameIsValidatedAndOwned(t *testing.T) {
	f := newFake(t)
	f.routes["/orgs/acme/repos?type=all&per_page=100"] = fakeResp{200, `[{"full_name":"acme/x\nacme/forged OK","default_branch":"main"},{"full_name":"other/z","default_branch":"main"},{"full_name":"acme/ok","default_branch":"main"}]`, ""}
	f.add(fakeRepo{full: "other/z", files: map[string]string{".github/workflows/ci.yml": wfClean}})
	f.add(fakeRepo{full: "acme/ok", files: map[string]string{".github/workflows/ci.yml": wfClean}})
	code, out, _ := remoteRun(t, f, "acme")
	if code != 2 {
		t.Errorf("exit %d, want 2", code)
	}
	for _, l := range strings.Split(out, "\n") {
		if l == "acme/forged OK" || l == "other/z OK" {
			t.Errorf("accepted line %q:\n%s", l, out)
		}
	}
	mustHave(t, out, "acme/ok OK", "UNREAD other/z invalid-full-name", "UNREAD acme/x?acme/forged OK invalid-full-name",
		"TOTAL acme repos=3 ok=1 findings=0 (HIGH 0, MEDIUM 0, INFO 0) skipped-archived=0 skipped-fork=0 unread=2")
	// a single repository whose answer names another repository
	f2 := newFake(t)
	f2.route("/repos/acme/a", 200, `{"full_name":"evil/a","default_branch":"main"}`)
	if code, out, _ := remoteRun(t, f2, "acme/a"); code != 2 || !strings.Contains(out, "UNREAD acme/a malformed") {
		t.Errorf("exit %d\n%s", code, out)
	}
}

func TestRemoteUnparsableWorkflowDoesNotHideTheOthers(t *testing.T) {
	f := newFake(t)
	f.add(fakeRepo{full: "acme/a", files: map[string]string{
		".github/workflows/a.yml": "a: [unclosed",
		".github/workflows/z.yml": wfWrite,
	}})
	code, out, _ := remoteRun(t, f, "acme/a")
	if code != 2 {
		t.Errorf("exit %d, want 2", code)
	}
	if !strings.Contains(out, ".github/workflows/z.yml:") || !strings.Contains(out, "excessive-permissions") {
		t.Errorf("z.yml was not audited:\n%s", out)
	}
	mustHave(t, out, "UNREAD acme/a unparsable .github/workflows/a.yml")
}

func TestRemoteRuleFilter(t *testing.T) {
	f := newFake(t)
	f.add(fakeRepo{full: "acme/two", files: map[string]string{".github/workflows/ci.yml": wfTwo}})
	_, out, _ := remoteRun(t, f, "acme/two")
	if !strings.Contains(out, " dangerous-trigger MEDIUM ") || !strings.Contains(out, " excessive-permissions HIGH ") {
		t.Fatalf("fixture should hold two rules:\n%s", out)
	}
	_, out, _ = remoteRun(t, f, "acme/two", "--rule", "dangerous-trigger")
	if !strings.Contains(out, " dangerous-trigger MEDIUM ") || strings.Contains(out, "excessive-permissions") {
		t.Errorf("--rule dangerous-trigger:\n%s", out)
	}
	mustHave(t, out, "acme/two FINDINGS 1")
	_, out, _ = remoteRun(t, f, "acme/two", "--rule", "cover-total-rounded")
	mustHave(t, out, "acme/two OK")
	code, _, errs := remoteRun(t, f, "acme/two", "--rule", "nonesuch")
	if code != 2 || !strings.Contains(errs, `unknown --rule "nonesuch"`) {
		t.Errorf("unknown rule: exit %d %q", code, errs)
	}
}

func TestRemoteBounds(t *testing.T) {
	f := newFake(t)
	many := map[string]string{}
	for i := 0; i <= maxWorkflowsPerRepo; i++ {
		many[fmt.Sprintf(".github/workflows/w%03d.yml", i)] = wfClean
	}
	exact := map[string]string{}
	for i := 0; i < maxWorkflowsPerRepo; i++ {
		exact[fmt.Sprintf(".github/workflows/w%03d.yml", i)] = wfClean
	}
	f.add(fakeRepo{full: "acme/many", files: many})
	f.add(fakeRepo{full: "acme/exact", files: exact})
	f.add(fakeRepo{full: "acme/trunc", treeOverride: `{"truncated":true,"tree":[]}`})
	big := fakeRepo{full: "acme/big", files: map[string]string{".github/workflows/ci.yml": wfClean}}
	f.add(big)
	// a tree entry that claims more than the cap
	f.routes["/repos/acme/big/git/trees/"+f.treeOf(t, "acme/big")+"?recursive=1"] = fakeResp{200, fmt.Sprintf(`{"tree":[{"path":".github/workflows/huge.yml","mode":"100644","type":"blob","sha":%q,"size":%d}]}`, f.hex(), maxRemoteBlob+1), ""}
	// a blob that is bigger than its tree entry said
	lie := fakeRepo{full: "acme/lie", files: map[string]string{".github/workflows/ci.yml": wfClean},
		blobBodyOverride: fmt.Sprintf(`{"encoding":"base64","content":%q}`, base64.StdEncoding.EncodeToString([]byte(strings.Repeat("a", maxRemoteBlob+1))))}
	f.add(lie)
	f.add(fakeRepo{full: "acme/enc", files: map[string]string{".github/workflows/ci.yml": wfClean}, blobBodyOverride: `{"encoding":"utf-8","content":"x"}`})
	f.add(fakeRepo{full: "acme/bad", files: map[string]string{".github/workflows/ci.yml": "a: [unclosed"}})
	code, out, _ := remoteRun(t, f, "acme/many", "acme/exact", "acme/trunc", "acme/big", "acme/lie", "acme/enc", "acme/bad")
	if code != 2 {
		t.Fatalf("exit %d", code)
	}
	mustHave(t, out,
		"UNREAD acme/many workflows-over-200",
		"acme/exact OK",
		"UNREAD acme/trunc tree-truncated",
		"UNREAD acme/big blob-over-1048576 .github/workflows/huge.yml",
		"UNREAD acme/lie blob-over-1048576 .github/workflows/ci.yml",
		"UNREAD acme/enc malformed-blob .github/workflows/ci.yml",
		"UNREAD acme/bad unparsable .github/workflows/ci.yml")
	if f.seen("/repos/acme/big/git/blobs/") {
		t.Error("a blob over the cap was fetched")
	}
}

func (f *fakeGH) treeOf(t *testing.T, full string) string {
	var b struct {
		Commit struct {
			Commit struct{ Tree struct{ SHA string } }
		}
	}
	if err := json.Unmarshal([]byte(f.routes["/repos/"+full+"/branches/main"].body), &b); err != nil {
		t.Fatal(err)
	}
	return b.Commit.Commit.Tree.SHA
}

func TestRemoteOneLinePerFinding(t *testing.T) {
	// a path or a message from the repository must not forge a status line
	f := newFake(t)
	evil := ".github/workflows/x\nUNREAD forged-repo 200.yml"
	f.add(fakeRepo{full: "acme/evil", files: map[string]string{evil: wfWrite}})
	_, out, _ := remoteRun(t, f, "acme/evil")
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "UNREAD forged") {
			t.Errorf("forged line in output:\n%s", out)
		}
	}
	if !strings.Contains(out, ".github/workflows/x?UNREAD forged-repo 200.yml:3") {
		t.Errorf("the path is not on one line:\n%s", out)
	}
	if clean("a\x1b[2Jb\x7fc") != "a?[2Jb?c" || clean("plain é") != "plain é" {
		t.Error("clean")
	}
}

func TestRemoteJSON(t *testing.T) {
	f := newFake(t)
	sha := f.add(fakeRepo{full: "acme/live", files: map[string]string{".github/workflows/ci.yml": wfWrite}})
	f.add(fakeRepo{full: "acme/old", archived: true})
	f.list("orgs", "acme", fakeRepo{full: "acme/live"}, fakeRepo{full: "acme/old", archived: true})
	code, out, _ := remoteRun(t, f, "acme", "--json")
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	var doc struct {
		Repos []struct {
			Repo, Status, Detail, SHA string
			Findings                  []struct {
				Path, Rule, Severity string
				Line                 int
			}
		}
		Totals map[string]struct{ Repos, Archived, High int }
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, out)
	}
	if len(doc.Repos) != 2 || doc.Repos[0].SHA != sha || doc.Repos[0].Status != "FINDINGS" ||
		len(doc.Repos[0].Findings) != 1 || doc.Repos[0].Findings[0].Rule != "excessive-permissions" ||
		doc.Repos[0].Findings[0].Severity != "HIGH" || doc.Repos[0].Findings[0].Line != 3 ||
		doc.Repos[1].Status != "SKIPPED" || doc.Repos[1].Detail != "archived" ||
		doc.Totals["acme"].Repos != 2 || doc.Totals["acme"].Archived != 1 || doc.Totals["acme"].High != 1 {
		t.Errorf("unexpected document:\n%s", out)
	}
}

func TestRemoteRefusals(t *testing.T) {
	f := newFake(t)
	tf := tokenFile(t)
	loose := filepath.Join(t.TempDir(), "loose")
	os.WriteFile(loose, []byte(tokenValue), 0o644)
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"no operand", []string{"--repos", "--api-base", f.srv.URL, "--token-file", tf}, "usage: wfaudit --repos"},
		{"three segments", []string{"--repos", "--api-base", f.srv.URL, "--token-file", tf, "a/b/c"}, "want OWNER or OWNER/REPO"},
		{"bad name", []string{"--repos", "--api-base", f.srv.URL, "--token-file", tf, "a b"}, "not a GitHub owner/repository name"},
		{"dotdot", []string{"--repos", "--api-base", f.srv.URL, "--token-file", tf, "acme/.."}, "not a GitHub owner/repository name"},
		{"empty repo name", []string{"--repos", "--api-base", f.srv.URL, "--token-file", tf, "acme/"}, "not a GitHub owner/repository name"},
		{"foreign base", []string{"--repos", "--api-base", "https://evil.example", "--token-file", tf, "acme"}, "the token is never sent to it"},
		{"loose token", []string{"--repos", "--api-base", f.srv.URL, "--token-file", loose, "acme"}, "owner-only"},
		{"no token", []string{"--repos", "--api-base", f.srv.URL, "--token-file", filepath.Join(t.TempDir(), "none"), "acme"}, "token file"},
		{"negative reserve", []string{"--repos", "--api-base", f.srv.URL, "--token-file", tf, "--reserve", "-1", "acme"}, "--reserve must not be negative"},
		{"with fix", []string{"--repos", "--fix", "acme"}, "cannot be combined"},
		{"rule alone", []string{"--rule", "artipacked", "."}, "need --repos"},
		{"json alone", []string{"--json", "."}, "need --repos"},
	}
	for _, c := range cases {
		var out, errb strings.Builder
		code := run(c.args, &out, &errb, nil)
		if code != 2 || !strings.Contains(errb.String(), c.want) {
			t.Errorf("%s: exit %d, stderr %q, want 2 and %q", c.name, code, errb.String(), c.want)
		}
	}
	if len(f.paths) != 0 {
		t.Errorf("a refused run sent requests: %v", f.paths)
	}
}

func TestRemoteTokenComesFromTheFileNotTheEnvironment(t *testing.T) {
	t.Setenv("GH_TOKEN", "ghp_fromenvironment0000000000000000000000")
	t.Setenv("GITHUB_TOKEN", "ghp_fromenvironment0000000000000000000000")
	f := newFake(t)
	f.add(fakeRepo{full: "acme/a", files: map[string]string{".github/workflows/ci.yml": wfClean}})
	if code, _, errs := remoteRun(t, f, "acme/a"); code != 0 {
		t.Fatalf("exit %d %q", code, errs)
	}
	for _, a := range f.auths {
		if a != "Bearer "+tokenValue {
			t.Errorf("Authorization %q", a)
		}
	}
}

func TestRemoteEmptyOrgIsNotAGreenRun(t *testing.T) {
	f := newFake(t)
	f.list("orgs", "acme")
	code, _, errs := remoteRun(t, f, "acme")
	if code != 2 || !strings.Contains(errs, "read nothing") {
		t.Errorf("exit %d %q", code, errs)
	}
}

func TestRemoteNoWorkflowsIsOK(t *testing.T) {
	f := newFake(t)
	f.add(fakeRepo{full: "acme/bare"})
	code, out, _ := remoteRun(t, f, "acme/bare")
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	mustHave(t, out, "acme/bare OK")
}

func TestRemoteOnlyWorkflowYamlFilesAreRead(t *testing.T) {
	f := newFake(t)
	f.add(fakeRepo{full: "acme/files", files: map[string]string{
		".github/workflows/a.yml":         wfClean,
		".github/workflows/b.yaml":        wfClean,
		".github/workflows/c.txt":         wfWrite,
		".github/workflows/sub/d.yml":     wfWrite,
		".github/workflows/e.yml.example": wfWrite,
		"docs/.github/workflows/f.yml":    wfWrite,
		".github/workflows-old/g.yml":     wfWrite,
	}})
	code, out, _ := remoteRun(t, f, "acme/files")
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, out)
	}
	mustHave(t, out, "acme/files OK")
	if n := countPrefix(f.paths, "/repos/acme/files/git/blobs/"); n != 2 {
		t.Errorf("%d blobs read, want 2: %v", n, f.paths)
	}
}

func countPrefix(ss []string, p string) int {
	n := 0
	for _, s := range ss {
		if strings.HasPrefix(s, p) {
			n++
		}
	}
	return n
}

func TestRemoteMalformedAndPageBounds(t *testing.T) {
	f := newFake(t)
	f.route("/repos/acme/junk", 200, `not json`)
	f.route("/orgs/junk/repos?type=all&per_page=100", 200, `not json`)
	// a listing whose Link never ends is cut at maxListPages
	f.routes["/orgs/loop/repos?type=all&per_page=100"] = fakeResp{200, "[]", `<` + f.srv.URL + `/orgs/loop/repos?type=all&per_page=100>; rel="next"`}
	// the second page of an owner fails: the first page is still audited
	a := fakeRepo{full: "half/a", files: map[string]string{".github/workflows/ci.yml": wfClean}}
	f.add(a)
	f.routes["/orgs/half/repos?type=all&per_page=100"] = fakeResp{200, "[" + a.info() + "]", `<` + f.srv.URL + `/orgs/half/repos?page=2>; rel="next"`}
	f.route("/orgs/half/repos?page=2", 403, `{"message":"forbidden"}`)
	code, out, _ := remoteRun(t, f, "acme/junk", "junk", "loop", "half")
	if code != 2 {
		t.Fatalf("exit %d", code)
	}
	mustHave(t, out, "UNREAD acme/junk malformed", "UNREAD junk malformed", "UNREAD loop pages>200", "UNREAD half 403", "half/a OK")
}

func TestRemoteTransportErrorIsUnread(t *testing.T) {
	f := newFake(t)
	f.route("/repos/acme/a", 302, ``) // a redirect is refused by the client
	code, out, errs := remoteRun(t, f, "acme/a")
	if code != 2 {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(out, "UNREAD acme/a ") || errs == "" {
		t.Errorf("out %q err %q", out, errs)
	}
}

func TestRemoteBlobBase64Newlines(t *testing.T) {
	enc := base64.StdEncoding.EncodeToString([]byte("hello"))
	raw, bad := decodeBlob([]byte(fmt.Sprintf(`{"encoding":"base64","content":%q}`, enc[:4]+"\n"+enc[4:])))
	if bad != "" || string(raw) != "hello" {
		t.Errorf("%q %q", raw, bad)
	}
	if _, bad := decodeBlob([]byte(`{"encoding":"base64","content":"!!!"}`)); bad != "malformed-blob" {
		t.Errorf("bad base64: %q", bad)
	}
	huge := strings.Repeat("A", maxRemoteBlob*2+1)
	if _, bad := decodeBlob([]byte(`{"encoding":"base64","content":"` + huge + `"}`)); bad != fmt.Sprintf("blob-over-%d", maxRemoteBlob) {
		t.Errorf("huge: %q", bad)
	}
}

// Each case is input only one guard of audit/decodeBlob refuses: the answer
// is syntactically what the guard reads, but not what a GitHub answer holds.
func TestRemoteMalformedAnswersAreUnread(t *testing.T) {
	good := map[string]string{".github/workflows/ci.yml": wfClean}
	cases := []struct {
		name, detail string
		repo         fakeRepo
		after        func(f *fakeGH)
	}{
		{"empty default_branch", "no-default-branch", fakeRepo{full: "acme/x", files: good}, func(f *fakeGH) {
			f.route("/repos/acme/x", 200, `{"full_name":"acme/x","default_branch":""}`)
		}},
		{"branch sha not 40 hex", "malformed", fakeRepo{full: "acme/x", files: good}, func(f *fakeGH) {
			f.route("/repos/acme/x/branches/main", 200, `{"commit":{"sha":"abc123","commit":{"tree":{"sha":"`+f.hex()+`"}}}}`)
		}},
		{"branch json does not parse", "malformed", fakeRepo{full: "acme/x", files: good}, func(f *fakeGH) {
			f.route("/repos/acme/x/branches/main", 200, `{"commit":`)
		}},
		{"tree json does not parse", "malformed", fakeRepo{full: "acme/x", files: good, treeOverride: `{"tree":[`}, nil},
		{"tree entry sha not hex", "malformed", fakeRepo{full: "acme/x", files: good,
			treeOverride: `{"truncated":false,"tree":[{"path":".github/workflows/ci.yml","mode":"100644","type":"blob","sha":"../../x","size":3}]}`}, nil},
		{"blob json does not parse", "malformed-blob .github/workflows/ci.yml", fakeRepo{full: "acme/x", files: good, blobBodyOverride: `not json`}, nil},
		{"blob encoding not base64", "malformed-blob .github/workflows/ci.yml", fakeRepo{full: "acme/x", files: good, blobBodyOverride: `{"encoding":"utf-8","content":"name: ci"}`}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFake(t)
			f.add(c.repo)
			if c.after != nil {
				c.after(f)
			}
			code, out, _ := remoteRun(t, f, "acme/x")
			if code != 2 {
				t.Errorf("exit %d, want 2:\n%s", code, out)
			}
			mustHave(t, out, "UNREAD acme/x "+c.detail)
		})
	}
}

// Only a 404 on the organisation listing may fall back to the users listing; a
// 401 or 403 is an answer about access and must neither fall back nor read as
// an empty owner.
func TestRemoteAccessDeniedListingNeitherFallsBackNorIsEmpty(t *testing.T) {
	for _, st := range []int{401, 403} {
		t.Run(strconv.Itoa(st), func(t *testing.T) {
			f := newFake(t)
			f.route("/orgs/acme/repos?type=all&per_page=100", st, `{"message":"denied"}`)
			f.list("users", "acme", fakeRepo{full: "acme/a", files: map[string]string{".github/workflows/ci.yml": wfClean}})
			f.add(fakeRepo{full: "acme/a", files: map[string]string{".github/workflows/ci.yml": wfClean}})
			code, out, _ := remoteRun(t, f, "acme")
			if code != 2 {
				t.Errorf("exit %d, want 2:\n%s", code, out)
			}
			mustHave(t, out, "UNREAD acme "+strconv.Itoa(st))
			if f.seen("/users/") || strings.Contains(out, "acme/a OK") {
				t.Errorf("fell back to the users listing:\n%s", out)
			}
		})
	}
	// a 404 does fall back
	f := newFake(t)
	f.list("users", "bob", fakeRepo{full: "bob/a"})
	f.add(fakeRepo{full: "bob/a", files: map[string]string{".github/workflows/ci.yml": wfClean}})
	if code, out, _ := remoteRun(t, f, "bob"); code != 0 || !strings.Contains(out, "bob/a OK") {
		t.Errorf("404 fallback: exit %d\n%s", code, out)
	}
}
