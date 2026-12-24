package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-fleettools/fleettools/internal/ghclient"
)

// serve runs h behind a /rate_limit answer and returns a reader on it.
func serve(t *testing.T, h http.HandlerFunc) *reader {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-RateLimit-Remaining", "4000")
		if r.URL.Path == "/rate_limit" {
			fmt.Fprint(w, `{"resources":{"core":{"remaining":4000},"graphql":{"remaining":4000}}}`)
			return
		}
		h(w, r)
	}))
	t.Cleanup(srv.Close)
	c := ghclient.New("secret", 0)
	c.Base = srv.URL
	return &reader{c: c, tags: map[string]string{}}
}

// TestLineInjectionRoutes: three routes by which a hostile candidate could put
// a newline into a printed field and forge a pin line under another name.
func TestLineInjectionRoutes(t *testing.T) {
	forged := "o/victim submodule " + strings.Repeat("a", 40) + " v9.9.9 main"

	// 1. a quoted .gitmodules path decoding to a newline
	gm := "[submodule \"x\"]\n\tpath = \"a\\n" + forged + "\"\n\turl = https://github.com/tannevaled/hextra\n"
	if subs, err := parseGitmodules(gm, "tannevaled/hextra", ""); err == nil || len(subs) != 0 || strings.Contains(err.Error(), "\n") {
		t.Errorf("a path with a newline must be unread, with a one-line reason: %+v %v", subs, err)
	}
	rd := readerFor(t, map[string]route{"/repos/o/r": {200, metaJSON}, "/repos/o/r/contents/.gitmodules": {200, fileBody(gm)}})
	if ps, why, err := rd.inspect("o/r", "tannevaled/hextra"); err != nil || len(ps) != 0 || why == "" || strings.Contains(why, "\n") {
		t.Errorf("inspect: %+v %q %v", ps, why, err)
	}

	// 2. a replace directory holding a newline, 3. a replace module path holding one
	for name, mod := range map[string]string{
		"directory": "module m\nrequire github.com/tannevaled/hextra v0.1.0\nreplace github.com/tannevaled/hextra => \"./a\\n" + forged + "\"\n",
		"module":    "module m\nrequire github.com/tannevaled/hextra v0.1.0\nreplace github.com/tannevaled/hextra => \"example.com/x\\n" + forged + "\" v1.0.0\n",
	} {
		g, err := parseGoMod(mod, "tannevaled/hextra")
		if err == nil || len(g) != 0 {
			t.Errorf("%s: a newline in a replace target must be unread: %+v %v", name, g, err)
		}
		rd := readerFor(t, map[string]route{"/repos/o/r": {200, metaJSON}, "/repos/o/r/contents/go.mod": {200, fileBody(mod)}})
		ps, why, err := rd.inspect("o/r", "tannevaled/hextra")
		if err != nil || len(ps) != 0 || why == "" || strings.Contains(why, "\n") {
			t.Errorf("%s: inspect: %+v %q %v", name, ps, why, err)
		}
	}

	// a space would shift the fields of the line as a newline would add one
	if !unsafeField("a b") || !unsafeField("a\nb") || unsafeField("local:../x") {
		t.Error("unsafeField")
	}
	// whatever else reaches an UNREAD line is quoted when it holds a newline
	if got := safeLine("UNREAD d\n" + forged); strings.Contains(got, "\n") || !strings.HasPrefix(got, `"`) {
		t.Errorf("safeLine = %q", got)
	}
	if safeLine("UNREAD o/r: plain") != "UNREAD o/r: plain" {
		t.Error("a plain line is left alone")
	}
}

// TestHostileDirectoryNameStaysOneLine drives the whole command with a clone
// directory named to forge a line.
func TestHostileDirectoryNameStaysOneLine(t *testing.T) {
	root := t.TempDir()
	// A file name cannot hold "/", so the forged line names a victim without one.
	name := "x\nvictim submodule " + strings.Repeat("a", 40) + " v9.9.9 main"
	clone(t, root, name, "https://example.com/not/github", subText)
	tok := filepath.Join(root, "tok")
	os.WriteFile(tok, []byte("secret\n"), 0o600)
	srv := fake(t, map[string]route{"/repos/tannevaled/hextra/tags?page=1": {200, `[]`}})
	out := filepath.Join(t.TempDir(), "pins.txt")
	so, se, code := drive("--upstream", "tannevaled/hextra", "--token-file", tok, "--base", srv.URL, "--out", out, root)
	b, _ := os.ReadFile(out)
	if code != 2 || !strings.Contains(so, "UNREAD 1") {
		t.Errorf("exit %d, want 2 (no pin) with one UNREAD\nstdout: %s\nstderr: %s", code, so, se)
	}
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(l, "victim") {
			t.Fatalf("a forged line starts a line of its own:\n%s", b)
		}
	}
	if !strings.Contains(string(b), "UNREAD(local)") {
		t.Errorf("the clone should be listed UNREAD(local):\n%s", b)
	}
}

// TestNotABase64File: encoding "none" (over 1 MB), a symlink, or a gitmodules
// that is a submodule must be UNREAD with a reason, never an empty file.
func TestNotABase64File(t *testing.T) {
	for name, body := range map[string]string{
		"too large": `{"type":"file","encoding":"none","content":""}`,
		"symlink":   `{"type":"symlink","target":"x"}`,
		"dir-ish":   `{"type":"dir"}`,
	} {
		for _, f := range []string{".gitmodules", "go.mod"} {
			rd := readerFor(t, map[string]route{"/repos/o/r": {200, metaJSON}, "/repos/o/r/contents/" + f: {200, body}})
			ps, why, err := rd.inspect("o/r", "tannevaled/hextra")
			if len(ps) != 0 {
				t.Errorf("%s %s: pins %+v", name, f, ps)
			}
			if err == nil && why == "" {
				t.Errorf("%s %s: silently dropped (no error, no reason)", name, f)
			}
		}
	}
	rd := readerFor(t, map[string]route{"/repos/o/r": {200, metaJSON}, "/repos/o/r/contents/go.mod": {200, `{"type":"submodule","sha":"abc"}`}})
	if _, why, err := rd.inspect("o/r", "tannevaled/hextra"); err == nil && !strings.Contains(why, "not a file") {
		t.Errorf("go.mod that is a gitlink: %q %v", why, err)
	}
}

func TestSlugValidation(t *testing.T) {
	for s, want := range map[string]bool{
		"o/r": true, "go-x/a.b_c": true, "o/..": false, "o/.": false, "-o/r": false,
		"o-/r": false, "o/r;x": false, "o/r?x=1": false, "o/r\n": false, "o": false, "a/b/c": false,
		strings.Repeat("a", 40) + "/r": false,
	} {
		if got := validSlug(s); got != want {
			t.Errorf("validSlug(%q) = %v", s, got)
		}
	}
	if _, _, err := repoOf("https://github.com/o/r;x", ""); err == nil {
		t.Error("an invalid slug in a url must be an error (UNREAD)")
	}
	root := t.TempDir()
	clone(t, root, "c", "https://github.com/o/r%00", subText)
	if _, err := originSlug(filepath.Join(root, "c")); err == nil {
		t.Error("an origin that is not a valid slug must be refused")
	}
	rd := readerFor(t, nil)
	if ps, why, err := rd.inspect("../x", "tannevaled/hextra"); err != nil || len(ps) != 0 || !strings.Contains(why, "not a valid") {
		t.Errorf("inspect of an invalid slug: %+v %q %v", ps, why, err)
	}
}

func TestSSHOverHTTPSHost(t *testing.T) {
	for _, u := range []string{"ssh://git@ssh.github.com:443/tannevaled/hextra.git", "git@ssh.github.com:tannevaled/hextra"} {
		if s, ok, err := repoOf(u, ""); err != nil || !ok || s != "tannevaled/hextra" {
			t.Errorf("repoOf(%q) = %q %v %v", u, s, ok, err)
		}
	}
	if _, ok, _ := repoOf("ssh://git@ssh.github.com.evil.example:443/tannevaled/hextra.git", ""); ok {
		t.Error("lookalike host accepted")
	}
}

func TestCfgValueComments(t *testing.T) {
	for in, want := range map[string]string{
		`https://github.com/tannevaled/hextra # the theme`: "https://github.com/tannevaled/hextra",
		`https://github.com/tannevaled/hextra ; the theme`: "https://github.com/tannevaled/hextra",
		`"a # b" # c`: "a # b",
		`"a ; b"`:     "a ; b",
		`plain`:       "plain",
		`"a\"b"`:      `a"b`,
		`  `:          "",
	} {
		if got := cfgValue(strings.TrimSpace(in)); got != want {
			t.Errorf("cfgValue(%q) = %q, want %q", in, got, want)
		}
	}
	gm := "[submodule \"x\"]\n\tpath = th ; where\n\turl = https://github.com/tannevaled/hextra.git # upstream\n"
	if got, err := parseGitmodules(gm, "tannevaled/hextra", ""); err != nil || len(got) != 1 || got[0].path != "th" {
		t.Errorf("a trailing comment must not drop the clone: %+v %v", got, err)
	}
}

func TestRenamedRepositoryRedirect(t *testing.T) {
	sha := strings.Repeat("a", 40)
	var hits int
	rd := serve(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/o/old":
			w.Header().Set("Location", "http://"+r.Host+"/repositories/42")
			w.WriteHeader(301)
		case "/repositories/42":
			fmt.Fprint(w, `{"full_name":"o/new","default_branch":"main"}`)
		case "/repos/o/new/contents/.gitmodules":
			fmt.Fprint(w, fileBody(subText))
		case "/repos/o/new/contents/th":
			fmt.Fprintf(w, `{"type":"submodule","sha":%q}`, sha)
		case "/repos/o/off":
			w.Header().Set("Location", "https://evil.example/repos/o/new")
			w.WriteHeader(301)
		case "/repos/o/loop":
			hits++
			w.Header().Set("Location", "http://"+r.Host+"/repos/o/loop")
			w.WriteHeader(301)
		default:
			w.WriteHeader(404)
		}
	})
	ps, why, err := rd.inspect("o/old", "tannevaled/hextra")
	if err != nil || why != "" || len(ps) != 1 || ps[0].slug != "o/new" {
		t.Errorf("a 301 on the same host is followed and reported under the new name: %+v %q %v", ps, why, err)
	}
	if ps, why, _ := rd.inspect("o/off", "tannevaled/hextra"); len(ps) != 0 || !strings.Contains(why, "not on the API host") {
		t.Errorf("a redirect off the API host is not followed: %+v %q", ps, why)
	}
	if ps, why, _ := rd.inspect("o/loop", "tannevaled/hextra"); len(ps) != 0 || !strings.Contains(why, "redirects more than") || hits > maxHops+1 {
		t.Errorf("a redirect loop is bounded: %+v %q (%d hits)", ps, why, hits)
	}
}

func TestTagPaginationCapped(t *testing.T) {
	var pages int
	rd := serve(t, func(w http.ResponseWriter, r *http.Request) {
		pages++
		var b strings.Builder
		b.WriteString("[")
		for i := 0; i < 100; i++ {
			if i > 0 {
				b.WriteString(",")
			}
			fmt.Fprintf(&b, `{"name":"t%d-%d","commit":{"sha":"%040d"}}`, pages, i, pages*1000+i)
		}
		b.WriteString("]")
		fmt.Fprint(w, b.String())
	})
	if err := rd.tagMap("u/s"); err == nil || pages > maxTagPages {
		t.Errorf("an endless tag list must be refused after %d pages: err=%v pages=%d", maxTagPages, err, pages)
	}
}

func TestTagsOnOneCommitAreDeterministic(t *testing.T) {
	sha := strings.Repeat("e", 40)
	for _, order := range [][]string{{"v1.0.0", "v1.1.0-rc1", "v1.1.0", "latest"}, {"latest", "v1.1.0", "v1.1.0-rc1", "v1.0.0"}} {
		var parts []string
		for _, n := range order {
			parts = append(parts, fmt.Sprintf(`{"name":%q,"commit":{"sha":%q}}`, n, sha))
		}
		rd := serve(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "["+strings.Join(parts, ",")+"]") })
		if err := rd.tagMap("u/s"); err != nil || rd.tags[sha] != "v1.1.0" {
			t.Errorf("order %v: tag %q, err %v; want v1.1.0", order, rd.tags[sha], err)
		}
	}
	for _, c := range []struct {
		a, b string
		want bool
	}{{"v1.2.0", "v1.1.0", true}, {"v1.1.0", "v1.2.0", false}, {"v1.0.0", "v1.0.0-rc1", true}, {"v1.0.0-rc1", "v1.0.0", false},
		{"v1.0.0", "nightly", true}, {"nightly", "v1.0.0", false}, {"a", "b", true}, {"b", "a", false}} {
		if got := betterTag(c.a, c.b); got != c.want {
			t.Errorf("betterTag(%q, %q) = %v", c.a, c.b, got)
		}
	}
}

func TestLocalReadsAreBounded(t *testing.T) {
	root := t.TempDir()
	clone(t, root, "big", "https://github.com/o/r", subText)
	os.WriteFile(filepath.Join(root, "big", "go.mod"), make([]byte, maxLocal+1), 0o644)
	if _, err := mentions(filepath.Join(root, "big"), "tannevaled/hextra"); err == nil || !strings.Contains(err.Error(), "over") {
		t.Errorf("an oversized go.mod must be unread, not slurped: %v", err)
	}
	if _, err := readCapped(filepath.Join(root, "big", "nothing")); err == nil {
		t.Error("a missing file is an error")
	}
}
