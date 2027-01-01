package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-fleettools/fleettools/internal/cli"
	"github.com/go-fleettools/fleettools/internal/ghclient"
)

const secret = "SECRET-JIT-CONFIG"

type answer struct {
	status int
	body   string
}

// low is a budget below the reserve.
const low = "5"

// fake answers "METHOD /path" from routes; a route given several answers gives
// them in turn and repeats the last.
type fake struct {
	// mu is held while a request is served. run takes it once the command is
	// over: a dropped connection orders nothing between the handler and the test.
	mu     sync.Mutex
	url    string
	reqs   []string
	bodies []string
	routes map[string][]answer
	// remaining is the x-ratelimit-remaining of a route's answers, if set.
	remaining map[string]string
	// registry is what the runner list is served from, filtered by name and cut
	// into pages as GitHub does, unless routes has an answer for it.
	registry []map[string]any
	// on runs when a route is asked, before it is answered.
	on map[string]func()
}

// listed serves the registry as the query asks for it.
func (f *fake) listed(q url.Values) string {
	var match []map[string]any
	for _, r := range f.registry {
		if n := q.Get("name"); n == "" || r["name"] == n {
			match = append(match, r)
		}
	}
	size, _ := strconv.Atoi(q.Get("per_page"))
	page, _ := strconv.Atoi(q.Get("page"))
	from := min(max(page-1, 0)*size, len(match))
	b, _ := json.Marshal(map[string]any{"total_count": len(match), "runners": match[from:min(from+size, len(match))]})
	return string(b)
}

const (
	kRepo = "GET /repos/o/r"
	kPost = "POST /repos/o/r/actions/runners/generate-jitconfig"
	kList = "GET /repos/o/r/actions/runners"
	kOne  = "GET /repos/o/r/actions/runners/7"
	kDel  = "DELETE /repos/o/r/actions/runners/7"
)

func newFake(t *testing.T) *fake {
	t.Helper()
	f := &fake{remaining: map[string]string{}, on: map[string]func(){}, registry: []map[string]any{{
		"id": 7, "name": "n", "os": "openbsd", "status": "offline", "labels": []map[string]string{{"name": "a"}, {"name": "b"}},
	}}, routes: map[string][]answer{
		kRepo: {{200, `{"private":true,"visibility":"private"}`}},
		kPost: {{201, `{"runner":{"id":7,"name":"n"},"encoded_jit_config":"` + secret + `"}`}},
		kOne:  {{200, `{"id":7,"name":"n"}`}},
		kDel:  {{204, ""}},
	}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(401)
			return
		}
		if r.URL.Path == "/rate_limit" {
			_, _ = io.WriteString(w, `{"resources":{"core":{"remaining":4000},"graphql":{"remaining":4000}}}`)
			return
		}
		k := r.Method + " " + r.URL.Path
		b, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.reqs = append(f.reqs, k)
		f.bodies = append(f.bodies, string(b))
		if hook := f.on[k]; hook != nil {
			hook()
		}
		a := f.routes[k]
		if len(a) == 0 && k == kList {
			a = []answer{{200, f.listed(r.URL.Query())}}
		}
		if len(a) == 0 {
			w.WriteHeader(404)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
			return
		}
		if len(a) > 1 {
			f.routes[k] = a[1:]
		}
		if a[0].status == 0 { // drop the connection, answering nothing usable
			panic(http.ErrAbortHandler)
		}
		if v := f.remaining[k]; v != "" {
			w.Header().Set("X-RateLimit-Remaining", v)
		}
		w.WriteHeader(a[0].status)
		_, _ = io.WriteString(w, a[0].body)
	}))
	t.Cleanup(srv.Close)
	f.url = srv.URL

	oldTok, oldClient := readToken, newClient
	t.Cleanup(func() { readToken, newClient = oldTok, oldClient })
	readToken = func(string) (string, error) { return "tok", nil }
	newClient = func(tok string) *ghclient.Client {
		c := oldClient(tok)
		c.Sleep = func(time.Duration) {}
		return c
	}
	return f
}

// run returns everything the command said, error included. A panic is returned
// as a success that said only so: every assertion on a refusal or on an output
// then fails by name.
func run(f *fake, args ...string) (said string, failed error) {
	defer func() {
		if p := recover(); p != nil {
			said, failed = fmt.Sprintf("PANIC: %v", p), nil
		}
	}()
	cmd := RootCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(append(args, "--base", f.url))
	err := cmd.Execute()
	f.mu.Lock()
	defer f.mu.Unlock()
	s := out.String()
	if err != nil {
		s += err.Error()
	}
	return s, err
}

func createArgs(out string, extra ...string) []string {
	return append([]string{"create", "o/r", "--name", "n", "--runner-group-id", "1", "--labels", "openbsd,jit", "--jitconfig-out", out}, extra...)
}

func tmpOut(t *testing.T) string {
	t.Helper()
	d, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(d, "jit")
}

func wantCode(t *testing.T, err error, code int) {
	t.Helper()
	var e *cli.Exit
	if !errors.As(err, &e) || e.Code != code {
		t.Fatalf("want exit %d, got %v", code, err)
	}
}

func gone(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("%s should not exist: %v", path, err)
	}
}

func TestCreate(t *testing.T) {
	f := newFake(t)
	out := tmpOut(t)
	s, err := run(f, createArgs(out)...)
	if err != nil || !strings.Contains(s, `registered runner 7 "n"`) || strings.Contains(s, secret) {
		t.Fatalf("%q %v", s, err)
	}
	b, err := os.ReadFile(out)
	if err != nil || string(b) != secret {
		t.Fatalf("%q %v", b, err)
	}
	if st, _ := os.Stat(out); st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", st.Mode())
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(f.bodies[len(f.bodies)-1]), &body); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(body) != "map[labels:[openbsd jit] name:n runner_group_id:1 work_folder:_work]" {
		t.Fatal(body)
	}
}

func TestCreateDryRun(t *testing.T) {
	f := newFake(t)
	out := tmpOut(t)
	s, err := run(f, createArgs(out, "--dry-run")...)
	if err != nil || !strings.Contains(s, "would register") {
		t.Fatalf("%q %v", s, err)
	}
	gone(t, out)
	if !slices.Equal(f.reqs, []string{kRepo}) {
		t.Fatal(f.reqs)
	}
}

func TestCreatePublic(t *testing.T) {
	for _, body := range []string{`{"private":false}`, `{"private":true,"visibility":"public"}`, `{}`} {
		f := newFake(t)
		f.routes[kRepo] = []answer{{200, body}}
		out := tmpOut(t)
		_, err := run(f, createArgs(out)...)
		wantCode(t, err, 2)
		gone(t, out)
		if slices.Contains(f.reqs, kPost) {
			t.Fatalf("%s: posted", body)
		}
		if _, err := run(f, createArgs(out, "--allow-public")...); err != nil {
			t.Fatalf("%s: %v", body, err)
		}
	}
	f := newFake(t)
	f.routes[kRepo] = nil
	if s, err := run(f, createArgs(tmpOut(t))...); err == nil || !strings.Contains(s, "visibility") {
		t.Fatalf("%q", s)
	}
}

// A bad destination is refused before anything is asked of GitHub.
func TestCreateDestination(t *testing.T) {
	tree := t.TempDir()
	if err := os.MkdirAll(filepath.Join(tree, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(tree, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := tmpOut(t)
	if err := os.Symlink(filepath.Join(tree, "sub"), link); err != nil {
		t.Fatal(err)
	}
	existing := tmpOut(t)
	if err := os.WriteFile(existing, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	dangling := tmpOut(t)
	if err := os.Symlink(filepath.Join(tree, "x"), dangling); err != nil {
		t.Fatal(err)
	}
	// A file where a directory is wanted: ".git" under it is unreadable, not absent.
	for name, c := range map[string]struct{ path, want string }{
		"tree":     {filepath.Join(tree, "sub", "jit"), "inside the git work tree"},
		"link":     {filepath.Join(link, "jit"), "inside the git work tree"},
		"exists":   {existing, "never overwritten"},
		"dangling": {dangling, "never overwritten"},
		"nodir":    {filepath.Join(tmpOut(t), "jit"), "no such file"},
		"notadir":  {filepath.Join(existing, "jit"), "cannot tell whether"},
		"longname": {tmpOut(t) + strings.Repeat("x", 300), "too long"},
	} {
		f := newFake(t)
		s, err := run(f, createArgs(c.path)...)
		if err == nil || !strings.Contains(s, c.want) {
			t.Errorf("%s: %q", name, s)
		}
		if len(f.reqs) != 0 {
			t.Errorf("%s: asked %v", name, f.reqs)
		}
	}
	if b, _ := os.ReadFile(existing); string(b) != "keep" {
		t.Fatal("overwritten")
	}
	ro := filepath.Dir(tmpOut(t))
	if err := os.Chmod(ro, 0o500); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(ro, 0o700) }()
	f := newFake(t)
	if os.Geteuid() != 0 {
		if s, err := run(f, createArgs(filepath.Join(ro, "jit"))...); err == nil || slices.Contains(f.reqs, kPost) {
			t.Fatalf("%q %v", s, f.reqs)
		}
	}
}

// Every failing POST leaves no file, says what happened to the runner and never
// repeats the credential.
func TestCreateFailures(t *testing.T) {
	leaky := `{"runner":{"id":7},"encoded_jit_config":"` + secret + `"`
	for name, c := range map[string]struct {
		post    []answer
		want    string
		deletes bool
	}{
		"404":       {[]answer{{404, `{"message":"Not Found"}`}}, "not registered: HTTP 404", false},
		"409":       {[]answer{{409, `{"message":"Already exists"}`}}, "Already exists", false},
		"422 long":  {[]answer{{422, `{"message":"` + strings.Repeat("m", 400) + `"}`}}, "HTTP 422", false},
		"302":       {[]answer{{302, secret}}, "not registered", false},
		"401":       {[]answer{{401, secret}}, "not registered: UNREAD (HTTP 401", false},
		"401 json":  {[]answer{{401, `{"message":"` + secret + `"}`}}, "not registered: UNREAD (HTTP 401", false},
		"403":       {[]answer{{403, leaky}}, "not registered: UNREAD (HTTP 403", false},
		"403 limit": {[]answer{{403, "secondary rate limit " + secret}}, "rate limit (HTTP 403", false},
		"429":       {[]answer{{429, secret}}, "rate limit (HTTP 429", false},
		"200 proxy": {[]answer{{200, "<html>proxy</html>"}}, "MAY be registered", false},
		"202 empty": {[]answer{{202, `{}`}}, "MAY be registered", false},
		"201 proxy": {[]answer{{201, "<html>proxy</html>"}}, "runner 7 was deleted", true},
		"500":       {[]answer{{500, secret}}, "MAY be registered", false},
		"dropped":   {[]answer{{0, ""}}, "MAY be registered", false},
		"truncated": {[]answer{{201, leaky}}, "runner 7 was deleted", true},
		"not json":  {[]answer{{201, secret}}, "runner 7 was deleted", true},
		"bad type":  {[]answer{{201, `{"runner":{"id":7},"encoded_jit_config":12345}`}}, "runner 7 was deleted", true},
		"no config": {[]answer{{201, `{"runner":{"id":7}}`}}, "runner 7 was deleted", true},
		"no id":     {[]answer{{201, `{"encoded_jit_config":"` + secret + `"}`}}, "runner 7 was deleted", true},
		"200":       {[]answer{{200, leaky + "}"}}, "MAY be registered", false},
		"200 other": {[]answer{{200, `{"runner":{"id":9,"name":"someone-else"}}`}}, "MAY be registered", false},
		"202 other": {[]answer{{202, `{"runner":{"id":9,"name":"someone-else"},"encoded_jit_config":"` + secret + `"}`}}, "MAY be registered", false},
		"201 other": {[]answer{{201, `{"runner":{"id":9,"name":"` + secret + `"}}`}}, "NOTHING was deleted", false},
		"201 named": {[]answer{{201, `{"runner":{"id":7,"name":"n"}}`}}, "runner 7 was deleted", true},
		// An id without a name is not trusted: the runner named n is 7.
		"201 id only": {[]answer{{201, `{"runner":{"id":9}}`}}, "runner 7 was deleted", true},
	} {
		f := newFake(t)
		f.routes[kPost] = c.post
		out := tmpOut(t)
		s, err := run(f, createArgs(out)...)
		wantCode(t, err, 2)
		if !strings.Contains(s, c.want) || strings.Contains(s, secret) || strings.Contains(s, "12345") {
			t.Errorf("%s: %q", name, s)
		}
		anyDel := slices.ContainsFunc(f.reqs, func(r string) bool { return strings.HasPrefix(r, "DELETE ") })
		if anyDel != c.deletes || slices.Contains(f.reqs, kDel) != c.deletes {
			t.Errorf("%s: %v", name, f.reqs)
		}
		gone(t, out)
	}
}

func TestCreateWriteFailsAndDeletion(t *testing.T) {
	old := writeSecret
	defer func() { writeSecret = old }()
	writeSecret = func(*os.File, string) error { return errors.New("disk full") }

	f := newFake(t)
	out := tmpOut(t)
	s, err := run(f, createArgs(out)...)
	wantCode(t, err, 2)
	if !strings.Contains(s, "disk full") || !strings.Contains(s, "runner 7 was deleted") || strings.Contains(s, secret) {
		t.Fatal(s)
	}
	gone(t, out)

	f = newFake(t)
	f.routes[kDel] = []answer{{422, `{"message":"busy"}`}}
	if s, _ = run(f, createArgs(tmpOut(t))...); !strings.Contains(s, "DELETION FAILED, runner 7") || !strings.Contains(s, "busy") {
		t.Fatal(s)
	}

	f = newFake(t)
	f.routes[kDel] = []answer{{0, ""}}
	if s, _ = run(f, createArgs(tmpOut(t))...); !strings.Contains(s, "DELETION FAILED") {
		t.Fatal(s)
	}

	// No id in the answer: the runner is looked up by name.
	for body, want := range map[string]string{
		`{"total_count":1,"runners":[{"id":9,"name":"other"}]}`: "DELETION FAILED, no runner",
		`nope`: "DELETION FAILED, runner \"n\"",
	} {
		f = newFake(t)
		f.routes[kPost] = []answer{{201, `{}`}}
		f.routes[kList] = []answer{{200, body}}
		if s, _ = run(f, createArgs(tmpOut(t))...); !strings.Contains(s, want) {
			t.Fatal(s)
		}
	}
}

// The reserve stops a registration before it happens, and never the clean-up
// of one that did.
func TestCreateReserve(t *testing.T) {
	f := newFake(t)
	f.remaining[kRepo] = low
	out := tmpOut(t)
	s, err := run(f, createArgs(out)...)
	if err == nil || !strings.Contains(s, "not registered") || slices.Contains(f.reqs, kPost) {
		t.Fatalf("%q %v", s, f.reqs)
	}
	gone(t, out)

	old := writeSecret
	defer func() { writeSecret = old }()
	writeSecret = func(*os.File, string) error { return errors.New("disk full") }
	f = newFake(t)
	f.remaining[kPost] = low
	if s, _ := run(f, createArgs(tmpOut(t))...); !strings.Contains(s, "was deleted") {
		t.Fatal(s)
	}
}

func TestCreateCloseFails(t *testing.T) {
	old := writeSecret
	defer func() { writeSecret = old }()
	writeSecret = func(f *os.File, _ string) error { return f.Close() }
	f := newFake(t)
	out := tmpOut(t)
	s, err := run(f, createArgs(out)...)
	if err == nil || !strings.Contains(s, "closing") || !slices.Contains(f.reqs, kDel) {
		t.Fatalf("%q %v", s, f.reqs)
	}
	gone(t, out)

	// The file is gone before the clean-up can remove it: that is said too.
	writeSecret = func(f *os.File, _ string) error {
		_ = os.Remove(f.Name())
		return errors.New("disk full")
	}
	if s, _ := run(newFake(t), createArgs(tmpOut(t))...); !strings.Contains(s, "could not be removed") {
		t.Fatal(s)
	}
}

func TestWriteSecretError(t *testing.T) {
	f, err := os.Create(tmpOut(t))
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if writeSecret(f, "x") == nil {
		t.Fatal("want an error")
	}
}

func TestList(t *testing.T) {
	f := newFake(t)
	s, err := run(f, "list", "o/r", "--name", "n")
	if err != nil || !strings.Contains(s, `7	"n"	os="openbsd"	status="offline"	busy=false	labels="a,b"`) || !strings.Contains(s, "1 runner(s)") {
		t.Fatalf("%q %v", s, err)
	}
	f.routes[kList] = []answer{{200, `{"total_count":2,"runners":[{"id":1}]}`}, {200, `{"total_count":2,"runners":[{"id":2}]}`}}
	if s, err = run(f, "list", "o/r"); err != nil || !strings.Contains(s, "2 runner(s)") {
		t.Fatalf("%q %v", s, err)
	}
}

func TestListIncomplete(t *testing.T) {
	for name, c := range map[string]struct {
		answers []answer
		want    string
		asked   int
	}{
		"cap":    {[]answer{{200, `{"total_count":9,"runners":[{"id":1}]}`}}, "INCOMPLETE: read 2 of 9", 2},
		"empty":  {[]answer{{200, `{"total_count":9,"runners":[]}`}}, "INCOMPLETE: read 0 of 9", 1},
		"second": {[]answer{{200, `{"total_count":9,"runners":[{"id":1}]}`}, {500, `{}`}}, "HTTP 500", 2},
		"total":  {[]answer{{200, `{"runners":[]}`}}, "no total_count", 1},
		"json":   {[]answer{{200, `{`}}, "unreadable", 1},
		"denied": {[]answer{{401, `{}`}}, "UNREAD", 1},
	} {
		f := newFake(t)
		f.routes[kList] = c.answers
		s, err := run(f, "list", "o/r", "--max-pages", "2")
		wantCode(t, err, 2)
		if !strings.Contains(s, c.want) || strings.Contains(s, "runner(s) in") || len(f.reqs) != c.asked {
			t.Errorf("%s: %q %v", name, s, f.reqs)
		}
	}
}

func TestDelete(t *testing.T) {
	f := newFake(t)
	s, err := run(f, "delete", "o/r", "7", "--dry-run")
	if err != nil || !strings.Contains(s, "would delete runner 7") || !slices.Equal(f.reqs, []string{kOne}) {
		t.Fatalf("%q %v", s, f.reqs)
	}
	if s, err = run(f, "delete", "o/r", "7"); err != nil || !strings.Contains(s, "deleted runner 7") {
		t.Fatalf("%q %v", s, err)
	}
	f.routes[kDel] = []answer{{422, `{"message":"busy"}`}}
	s, err = run(f, "delete", "o/r", "7")
	wantCode(t, err, 2)
	if !strings.Contains(s, "busy") {
		t.Fatal(s)
	}
	f.routes[kOne] = nil
	if _, err = run(f, "delete", "o/r", "7", "--dry-run"); err == nil {
		t.Fatal("want 404")
	}
}

func TestRefusedBeforeAnyRequest(t *testing.T) {
	many := strings.Repeat("l,", 100) + "l"
	ok := tmpOut(t)
	for _, args := range [][]string{
		{},
		{"frob", "o/r"},
		{"list"},
		{"list", "o/r", "x"},
		{"list", "nope"},
		{"list", "o/r?x"},
		{"list", "o/r", "--max-pages", "0"},
		{"delete", "o/r"},
		{"delete", "o/r", "x"},
		{"delete", "o/r", "0"},
		createArgs(ok, "--name", " "),
		createArgs(ok, "--jitconfig-out", ""),
		createArgs(ok, "--runner-group-id", "0"),
		createArgs(ok, "--work-folder", ""),
		createArgs(""),
		createArgs(ok, "--labels", " "),
		createArgs(ok, "--labels", many),
		{"create", "o/r", "--name", "n", "--runner-group-id", "1", "--jitconfig-out", ok},
	} {
		f := newFake(t)
		_, err := run(f, args...)
		wantCode(t, err, 2)
		if len(f.reqs) != 0 {
			t.Errorf("%v asked %v", args, f.reqs)
		}
	}
	for want, args := range map[string][]string{
		"--max-pages 0: want 1 or more": {"list", "o/r", "--max-pages", "0"},
		"--jitconfig-out is required":   createArgs(""),
		"usage: ghjit delete":           {"delete", "o/r"},
	} {
		if s, _ := run(newFake(t), args...); !strings.Contains(s, want) {
			t.Errorf("%v: %q", args, s)
		}
	}
	// A refused base is refused before the token is even read.
	f := newFake(t)
	f.url = "http://example.com"
	readToken = func(string) (string, error) {
		t.Error("the token was read for a refused base")
		return "", errors.New("read")
	}
	if s, err := run(f, "list", "o/r"); err == nil || !strings.Contains(s, "https only") {
		t.Fatal(s)
	}
	f = newFake(t)
	readToken = func(string) (string, error) { return "", errors.New("no token") }
	if s, err := run(f, "list", "o/r"); err == nil || !strings.Contains(s, "no token") {
		t.Fatal(s)
	}
}

// The list is asked page by page: a page asked twice shows as a wrong count.
func TestListPages(t *testing.T) {
	f := newFake(t)
	f.registry = nil
	for i := 1; i <= perPage+1; i++ {
		f.registry = append(f.registry, map[string]any{"id": i, "name": fmt.Sprintf("r%d", i)})
	}
	s, err := run(f, "list", "o/r")
	if err != nil || !strings.Contains(s, "101\t\"r101\"") || !strings.Contains(s, "101 runner(s)") {
		t.Fatalf("%q %v", s, err)
	}
}

// --name reaches GitHub, escaped.
func TestListByName(t *testing.T) {
	f := newFake(t)
	f.registry = append(f.registry, map[string]any{"id": 8, "name": "m &x"})
	s, err := run(f, "list", "o/r", "--name", "m &x")
	if err != nil || !strings.Contains(s, "8\t\"m &x\"") || strings.Contains(s, "7\t") || !strings.Contains(s, "1 runner(s)") {
		t.Fatalf("%q %v", s, err)
	}
}

// A file that appears after the destination was checked is not overwritten.
func TestCreateExclusive(t *testing.T) {
	f := newFake(t)
	out := tmpOut(t)
	f.on[kRepo] = func() {
		if err := os.WriteFile(out, []byte("keep"), 0o600); err != nil {
			t.Error(err)
		}
	}
	s, err := run(f, createArgs(out)...)
	if err == nil || !strings.Contains(s, "file exists") || slices.Contains(f.reqs, kPost) {
		t.Errorf("%q %v", s, f.reqs)
	}
	if b, err := os.ReadFile(out); err != nil || string(b) != "keep" {
		t.Errorf("%q %v", b, err)
	}
}

func TestCreateChmodFails(t *testing.T) {
	old := chmod
	defer func() { chmod = old }()
	chmod = func(*os.File, os.FileMode) error { return errors.New("chmod refused") }
	f := newFake(t)
	out := tmpOut(t)
	s, err := run(f, createArgs(out)...)
	if err == nil || !strings.Contains(s, "chmod refused") || slices.Contains(f.reqs, kPost) {
		t.Errorf("%q %v", s, f.reqs)
	}
	gone(t, out)
}

// A write that fails is reported even when the sync after it would succeed, as
// it does on a file open for reading.
func TestWriteSecretReadOnly(t *testing.T) {
	path := tmpOut(t)
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if writeSecret(f, "x") == nil {
		t.Error("want an error")
	}
}

func TestDestinationNoWorkingDirectory(t *testing.T) {
	d := t.TempDir()
	t.Chdir(d)
	if err := os.Remove(d); err != nil {
		t.Skip(err)
	}
	_, werr := os.Getwd()
	if werr == nil {
		t.Skip("this system still names a removed working directory")
	}
	if got, err := destination("jit"); err == nil || err.Error() != werr.Error() {
		t.Errorf("%q %v", got, err)
	}
}
