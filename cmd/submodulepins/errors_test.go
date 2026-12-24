package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/go-fleettools/fleettools/internal/ghclient"
)

type route struct {
	status int
	body   string
}

// fake serves the routes (path without query); anything else is a 404.
func fake(t *testing.T, routes map[string]route) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-RateLimit-Remaining", "4000")
		if r.URL.Path == "/rate_limit" {
			fmt.Fprint(w, `{"resources":{"core":{"remaining":4000},"graphql":{"remaining":4000}}}`)
			return
		}
		key := r.URL.Path
		// A contents request without the default branch as ref would read the
		// wrong tree: the fake refuses it, as the real API would answer another file.
		if strings.Contains(key, "/contents/") && r.URL.Query().Get("ref") != "main" {
			w.WriteHeader(400)
			return
		}
		if p := r.URL.Query().Get("page"); p != "" {
			key += "?page=" + p
		}
		rt, ok := routes[key]
		if !ok {
			w.WriteHeader(404)
			return
		}
		w.WriteHeader(rt.status)
		fmt.Fprint(w, rt.body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func readerFor(t *testing.T, routes map[string]route) *reader {
	t.Helper()
	c := ghclient.New("secret", 0)
	c.Base = fake(t, routes).URL
	return &reader{c: c, tags: map[string]string{}}
}

func fileBody(content string) string {
	return fmt.Sprintf(`{"type":"file","encoding":"base64","content":%q}`, enc(content))
}

const metaJSON = `{"full_name":"o/r","default_branch":"main"}`

var subText = "[submodule \"x\"]\n\tpath = th\n\turl = https://github.com/tannevaled/hextra\n"

func TestInspectOutcomes(t *testing.T) {
	sha := strings.Repeat("c", 40)
	gm := route{200, fileBody(subText)}
	link := route{200, `{"type":"submodule","sha":"` + sha + `"}`}
	gomod := route{200, fileBody("module m\nrequire github.com/tannevaled/hextra v1.2.3\n")}
	cases := []struct {
		name    string
		routes  map[string]route
		wantErr bool
		why     string
		pins    int
	}{
		{"repo access denied", map[string]route{"/repos/o/r": {401, ""}}, true, "", 0},
		{".gitmodules access denied", map[string]route{"/repos/o/r": {200, metaJSON}, "/repos/o/r/contents/.gitmodules": {401, ""}}, true, "", 0},
		{".gitmodules not JSON", map[string]route{"/repos/o/r": {200, metaJSON}, "/repos/o/r/contents/.gitmodules": {200, "{"}}, true, "", 0},
		{".gitmodules bad base64", map[string]route{"/repos/o/r": {200, metaJSON}, "/repos/o/r/contents/.gitmodules": {200, `{"type":"file","encoding":"base64","content":"!!!"}`}}, true, "", 0},
		{".gitmodules server error", map[string]route{"/repos/o/r": {200, metaJSON}, "/repos/o/r/contents/.gitmodules": {500, ""}}, false, ".gitmodules HTTP 500", 0},
		{"gitlink access denied", map[string]route{"/repos/o/r": {200, metaJSON}, "/repos/o/r/contents/.gitmodules": gm, "/repos/o/r/contents/th": {401, ""}}, true, "", 0},
		{"gitlink missing", map[string]route{"/repos/o/r": {200, metaJSON}, "/repos/o/r/contents/.gitmodules": gm}, false, "gitlink is unreadable (HTTP 404", 0},
		{"gitlink is a plain file", map[string]route{"/repos/o/r": {200, metaJSON}, "/repos/o/r/contents/.gitmodules": gm, "/repos/o/r/contents/th": {200, `{"type":"file","sha":"x"}`}}, false, `type "file"`, 0},
		{"go.mod access denied", map[string]route{"/repos/o/r": {200, metaJSON}, "/repos/o/r/contents/go.mod": {401, ""}}, true, "", 0},
		{"go.mod server error", map[string]route{"/repos/o/r": {200, metaJSON}, "/repos/o/r/contents/go.mod": {500, ""}}, false, "go.mod HTTP 500", 0},
		{"no pin anywhere", map[string]route{"/repos/o/r": {200, metaJSON}}, false, "holds no pin", 0},
		{"submodule", map[string]route{"/repos/o/r": {200, metaJSON}, "/repos/o/r/contents/.gitmodules": gm, "/repos/o/r/contents/th": link}, false, "", 1},
		{"submodule and go.mod", map[string]route{"/repos/o/r": {200, metaJSON}, "/repos/o/r/contents/.gitmodules": gm, "/repos/o/r/contents/th": link, "/repos/o/r/contents/go.mod": gomod}, false, "", 2},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ps, why, err := readerFor(t, c.routes).inspect("o/r", "tannevaled/hextra")
			if (err != nil) != c.wantErr {
				t.Fatalf("err = %v, want error %v", err, c.wantErr)
			}
			if !strings.Contains(why, c.why) || (c.why == "" && why != "") {
				t.Errorf("why = %q, want it to contain %q", why, c.why)
			}
			if len(ps) != c.pins {
				t.Errorf("%d pins, want %d: %+v", len(ps), c.pins, ps)
			}
		})
	}
}

func TestGoModTag(t *testing.T) {
	sha := strings.Repeat("d", 40)
	r := &reader{tags: map[string]string{sha: "v0.9.0"}}
	for _, c := range []struct{ ver, want string }{
		{"v0.9.0", "v0.9.0"},
		{"v0.9.1", ""},
		{"v0.0.0-20261201000000-" + sha[:12], "v0.9.0"},
		{"v0.0.0-20261201000000-" + strings.Repeat("e", 12), ""},
		{"v0.0.0-20261201000000-" + sha[:11], ""},
	} {
		if got := r.goModTag(c.ver); got != c.want {
			t.Errorf("goModTag(%q) = %q, want %q", c.ver, got, c.want)
		}
	}
}

func tagPage(n int, from int) string {
	var parts []string
	for i := 0; i < n; i++ {
		parts = append(parts, fmt.Sprintf(`{"name":"v0.0.%d","commit":{"sha":"%040d"}}`, from+i, from+i))
	}
	return "[" + strings.Join(parts, ",") + "]"
}

func TestTagMap(t *testing.T) {
	p := "/repos/tannevaled/hextra/tags"
	// Two pages: 100 then 1. A third request would be a 404, hence an error.
	r := readerFor(t, map[string]route{p + "?page=1": {200, tagPage(100, 0)}, p + "?page=2": {200, tagPage(1, 100)}})
	if err := r.tagMap("tannevaled/hextra"); err != nil || len(r.tags) != 101 {
		t.Fatalf("err %v, %d tags, want 101", err, len(r.tags))
	}
	// A short first page is the last page: page 2 would be an error.
	r = readerFor(t, map[string]route{p + "?page=1": {200, tagPage(3, 0)}})
	if err := r.tagMap("tannevaled/hextra"); err != nil || len(r.tags) != 3 {
		t.Fatalf("err %v, %d tags, want 3", err, len(r.tags))
	}
	// A non-200 whose body is a valid empty page must still be refused.
	r = readerFor(t, map[string]route{p + "?page=1": {500, "[]"}})
	if err := r.tagMap("tannevaled/hextra"); err == nil || !strings.Contains(err.Error(), "HTTP 500") {
		t.Errorf("500 with a valid body: want the HTTP 500 error, got %v", err)
	}
	for name, rt := range map[string]route{"access denied": {401, ""}, "server error": {500, ""}, "not JSON": {200, "{"}} {
		r = readerFor(t, map[string]route{p + "?page=1": rt})
		if err := r.tagMap("tannevaled/hextra"); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

func TestOriginSlug(t *testing.T) {
	root := t.TempDir()
	mk := func(name, cfg string) string {
		d := filepath.Join(root, name)
		os.MkdirAll(filepath.Join(d, ".git"), 0o755)
		if cfg != "" {
			os.WriteFile(filepath.Join(d, ".git", "config"), []byte(cfg), 0o644)
		}
		return d
	}
	if s, err := originSlug(mk("ok", "[remote \"origin\"]\n\turl = git@github.com:O/N.git\n")); err != nil || s != "O/N" {
		t.Errorf("clone: %q %v", s, err)
	}
	for name, c := range map[string]struct{ cfg, want string }{
		"noconfig": {"", "config"},
		"noorigin": {"[core]\n\tbare = false\n", "no origin remote"},
		"notgh":    {"[remote \"origin\"]\n\turl = https://example.com/o/n.git\n", "is not GitHub"},
	} {
		s, err := originSlug(mk(name, c.cfg))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: want an error mentioning %q, got %q, %v", name, c.want, s, err)
		}
		if name == "noconfig" && err != nil && strings.Contains(err.Error(), "no origin remote") {
			t.Errorf("noconfig: the read error was swallowed: %v", err)
		}
	}
	if _, err := originSlug(filepath.Join(root, "missing")); err == nil {
		t.Error("no .git at all: want an error")
	}
	// A worktree: .git is a file naming a gitdir whose commondir holds the config.
	common := mk("common", "[remote \"origin\"]\n\turl = https://github.com/w/t\n")
	gd := filepath.Join(common, ".git", "worktrees", "wt")
	os.MkdirAll(gd, 0o755)
	os.WriteFile(filepath.Join(gd, "commondir"), []byte("../..\n"), 0o644)
	wt := filepath.Join(root, "wt")
	os.MkdirAll(wt, 0o755)
	os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: "+gd+"\n"), 0o644)
	if s, err := originSlug(wt); err != nil || s != "w/t" {
		t.Errorf("worktree: %q %v", s, err)
	}
	os.Remove(filepath.Join(gd, "commondir"))
	if _, err := originSlug(wt); err == nil || !strings.Contains(err.Error(), "commondir") {
		t.Errorf("worktree without commondir: want the commondir error, got %v", err)
	}
	// A .git file that cannot be read (stat answers, the read does not).
	if runtime.GOOS != "windows" && os.Getuid() != 0 {
		un := filepath.Join(root, "unreadable")
		os.MkdirAll(un, 0o755)
		os.WriteFile(filepath.Join(un, ".git"), []byte("gitdir: x\n"), 0o000)
		if s, err := originSlug(un); err == nil {
			t.Errorf("unreadable .git file: want an error, got %q", s)
		}
	}
	if _, _, err := candidates([]string{filepath.Join(root, "absent")}, "a/b"); err == nil {
		t.Error("a missing root must be an error")
	}
}

// runCase drives the command against routes with one clone naming the upstream.
func runCase(t *testing.T, routes map[string]route, extra ...string) (string, string, int) {
	t.Helper()
	srv := fake(t, routes)
	root := t.TempDir()
	clone(t, root, "a", "https://github.com/o/r.git", subText)
	tok := filepath.Join(root, "tok")
	os.WriteFile(tok, []byte("secret\n"), 0o600)
	args := append([]string{"--upstream", "tannevaled/hextra", "--token-file", tok, "--base", srv.URL}, extra...)
	return drive(append(args, root)...)
}

func TestRunExitCodes(t *testing.T) {
	sha := strings.Repeat("c", 40)
	tags := route{200, "[]"}
	good := map[string]route{
		"/repos/tannevaled/hextra/tags?page=1": tags,
		"/repos/o/r":                           {200, metaJSON},
		"/repos/o/r/contents/.gitmodules":      {200, fileBody(subText)},
		"/repos/o/r/contents/th":               {200, `{"type":"submodule","sha":"` + sha + `"}`},
	}
	if so, se, code := runCase(t, good); code != 0 {
		t.Errorf("everything read: exit %d\n%s\n%s", code, so, se)
	}
	// Nothing pins: every candidate UNREAD is exit 2, not a clean zero.
	noPins := map[string]route{"/repos/tannevaled/hextra/tags?page=1": tags}
	if so, _, code := runCase(t, noPins); code != 2 || !strings.Contains(so, "UNREAD 1") {
		t.Errorf("no pin read: exit %d\n%s", code, so)
	}
	// A candidate failing with an error is listed with that error.
	denied := map[string]route{"/repos/tannevaled/hextra/tags?page=1": tags, "/repos/o/r": {401, ""}}
	if _, _, code := runCase(t, denied); code != 2 {
		t.Errorf("access denied on the only candidate: exit %d, want 2", code)
	}
	// Tags unreadable: nothing can be mapped, so stop.
	if so, se, code := runCase(t, map[string]route{"/repos/tannevaled/hextra/tags?page=1": {401, ""}}); code != 2 || se == "" || so != "" {
		t.Errorf("tags unreadable: exit %d, stderr %q, stdout %q (no summary may be printed)", code, se, so)
	}
	// An unwritable --out is an error, not a silent drop.
	if _, se, code := runCase(t, good, "--out", filepath.Join(t.TempDir(), "no", "such", "dir", "f")); code != 2 || se == "" {
		t.Errorf("unwritable --out: exit %d, %q", code, se)
	}
}

func TestRunBudgetReserve(t *testing.T) {
	// The tags answer reports 10 calls left; with a reserve of 10 the run
	// stops before the first candidate and lists it UNREAD(budget).
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/rate_limit" {
			fmt.Fprint(w, `{"resources":{"core":{"remaining":4000},"graphql":{"remaining":4000}}}`)
			return
		}
		w.Header().Set("X-RateLimit-Remaining", "10")
		fmt.Fprint(w, "[]")
	}))
	defer srv.Close()
	root := t.TempDir()
	clone(t, root, "a", "https://github.com/o/r.git", subText)
	tok := filepath.Join(root, "tok")
	os.WriteFile(tok, []byte("secret\n"), 0o600)
	out := filepath.Join(t.TempDir(), "pins.txt")
	_, se, code := drive("--upstream", "tannevaled/hextra", "--token-file", tok, "--base", srv.URL, "--reserve", "10", "--out", out, root)
	b, _ := os.ReadFile(out)
	if code != 2 || !strings.Contains(string(b), "# UNREAD(budget) o/r") || !strings.Contains(se, "0 of 1 candidates read") {
		t.Errorf("exit %d, stderr %q, file:\n%s", code, se, b)
	}
}

func TestUsageErrors(t *testing.T) {
	root := t.TempDir()
	tok := filepath.Join(root, "tok")
	os.WriteFile(tok, []byte("secret\n"), 0o600)
	for name, args := range map[string][]string{
		"no root":        {"--upstream", "a/b", "--token-file", tok},
		"bad upstream":   {"--upstream", "nope", "--token-file", tok, root},
		"no token file":  {"--upstream", "a/b", "--token-file", filepath.Join(root, "absent"), root},
		"root not there": {"--upstream", "a/b", "--token-file", tok, filepath.Join(root, "absent")},
	} {
		_, se, code := drive(args...)
		if code != 2 {
			t.Errorf("%s: exit %d, want 2", name, code)
		}
		if name == "no token file" && (strings.Contains(se, "wrong roots") || !strings.Contains(se, "absent")) {
			t.Errorf("%s: the token error was not reported on its own: %q", name, se)
		}
		if name == "root not there" && strings.Contains(se, "wrong roots") {
			t.Errorf("%s: the scan error was swallowed into the empty-scan message: %q", name, se)
		}
		if strings.HasPrefix(name, "no root") || strings.HasPrefix(name, "bad upstream") {
			if !strings.Contains(se, "want --upstream OWNER/NAME") {
				t.Errorf("%s: the usage line is missing: %q", name, se)
			}
		}
	}
}
