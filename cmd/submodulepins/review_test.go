package main

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-fleettools/fleettools/internal/ghclient"
)

func TestRepoOf(t *testing.T) {
	for _, c := range []struct {
		name, url, origin, want string
		ok, err                 bool
	}{
		{"https", "https://github.com/tannevaled/hextra", "", "tannevaled/hextra", true, false},
		{"dot git", "https://github.com/tannevaled/hextra.git", "", "tannevaled/hextra", true, false},
		{"trailing slash", "https://github.com/tannevaled/hextra/", "", "tannevaled/hextra", true, false},
		{"trailing slash after .git", "https://github.com/tannevaled/hextra.git/", "", "tannevaled/hextra", true, false},
		{"ssh url", "ssh://git@github.com/tannevaled/hextra.git", "", "tannevaled/hextra", true, false},
		{"scp", "git@github.com:tannevaled/hextra.git", "", "tannevaled/hextra", true, false},
		{"lookalike host suffix", "https://notgithub.com/tannevaled/hextra", "", "", false, false},
		{"lookalike host in path", "https://gitlab.com/x-github.com/tannevaled/hextra", "", "", false, false},
		{"lookalike scp host", "git@notgithub.com:tannevaled/hextra.git", "", "", false, false},
		{"lookalike userinfo", "https://github.com@evil.example/tannevaled/hextra", "", "", false, false},
		{"another host", "https://gitlab.com/tannevaled/hextra", "", "", false, false},
		{"local path", "/srv/git/hextra", "", "", false, false},
		{"too deep", "https://github.com/a/b/c", "", "", false, false},
		{"relative sibling", "../hextra.git", "tannevaled/site", "tannevaled/hextra", true, false},
		{"relative other owner", "../../claimward/brand", "tannevaled/site", "claimward/brand", true, false},
		{"relative dot", "./hextra", "tannevaled/site", "", false, false},
		{"relative without origin", "../hextra", "", "", false, true},
		{"relative escaping the origin", "../../../hextra", "tannevaled/site", "", false, true},
		{"malformed", "https://github.com/%zz/x", "", "", false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, ok, err := repoOf(c.url, c.origin)
			if got != c.want || ok != c.ok || (err != nil) != c.err {
				t.Errorf("repoOf(%q, %q) = %q, %v, %v; want %q, %v, error %v", c.url, c.origin, got, ok, err, c.want, c.ok, c.err)
			}
		})
	}
}

func TestParseGitmodulesForms(t *testing.T) {
	const up = "tannevaled/hextra"
	mod := func(url string) string { return "[submodule \"x\"]\n\tpath = th\n\turl = " + url + "\n" }
	for name, c := range map[string]struct {
		text, origin string
		want         int
		err          bool
	}{
		"relative url":          {mod("../hextra.git"), "tannevaled/site", 1, false},
		"relative, wrong owner": {mod("../hextra.git"), "other/site", 0, false},
		"trailing slash":        {mod("https://github.com/tannevaled/hextra/"), "", 1, false},
		"lookalike host":        {mod("https://notgithub.com/tannevaled/hextra"), "", 0, false},
		"lookalike path":        {mod("https://gitlab.com/x-github.com/tannevaled/hextra"), "", 0, false},
		"capitalised keys":      {"[submodule \"x\"]\n\tPath = th\n\tURL = https://github.com/tannevaled/hextra\n", "", 1, false},
		"quoted values":         {"[submodule \"x\"]\n\tpath = \"th\"\n\turl = \"https://github.com/tannevaled/hextra\"\n", "", 1, false},
		"relative, no origin":   {mod("../hextra"), "", 0, true},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := parseGitmodules(c.text, up, c.origin)
			if len(got) != c.want || (err != nil) != c.err {
				t.Errorf("%d entries, err %v; want %d, error %v", len(got), err, c.want, c.err)
			}
			if len(got) == 1 && got[0].path != "th" {
				t.Errorf("path %q, want th (unquoted)", got[0].path)
			}
		})
	}
}

func TestParseGoModEffective(t *testing.T) {
	const up = "tannevaled/hextra"
	for _, c := range []struct {
		name, gomod string
		want        []gomodPin
		err         bool
	}{
		{"plain require", "module m\nrequire github.com/tannevaled/hextra v0.9.0\n",
			[]gomodPin{{ver: "v0.9.0"}}, false},
		{"replace before require, single line",
			"module m\nreplace github.com/tannevaled/hextra => github.com/tannevaled/hextra v0.9.8\nrequire github.com/tannevaled/hextra v0.9.0\n",
			[]gomodPin{{ver: "v0.9.8", note: "tannevaled/hextra v0.9.0 => tannevaled/hextra v0.9.8"}}, false},
		{"replace block before require block",
			"module m\nreplace (\n\tgithub.com/tannevaled/hextra v0.9.0 => github.com/tannevaled/hextra v0.9.8\n)\nrequire (\n\tgithub.com/tannevaled/hextra v0.9.0\n)\n",
			[]gomodPin{{ver: "v0.9.8", note: "tannevaled/hextra v0.9.0 => tannevaled/hextra v0.9.8"}}, false},
		{"fork replace of another module",
			"module m\nrequire github.com/imfing/hextra v0.13.0\nreplace github.com/imfing/hextra => github.com/tannevaled/hextra v0.26.0\n",
			[]gomodPin{{ver: "v0.26.0", note: "imfing/hextra v0.13.0 => tannevaled/hextra v0.26.0"}}, false},
		{"local replace",
			"module m\nrequire github.com/tannevaled/hextra v0.9.0\nreplace github.com/tannevaled/hextra => ../hextra\n",
			[]gomodPin{{ver: "local:../hextra", local: true, note: "replace tannevaled/hextra => ../hextra"}}, false},
		{"replaced by another module",
			"module m\nrequire github.com/tannevaled/hextra v0.9.0\nreplace github.com/tannevaled/hextra => github.com/other/hextra v1.0.0\n",
			[]gomodPin{{ver: "replaced:github.com/other/hextra@v1.0.0", local: true, note: "tannevaled/hextra v0.9.0 => github.com/other/hextra v1.0.0"}}, false},
		{"version-specific replace wins over a path-wide one",
			"module m\nrequire github.com/tannevaled/hextra v0.9.0\nreplace github.com/tannevaled/hextra => ../hextra\nreplace github.com/tannevaled/hextra v0.9.0 => github.com/tannevaled/hextra v0.9.1\n",
			[]gomodPin{{ver: "v0.9.1", note: "tannevaled/hextra v0.9.0 => tannevaled/hextra v0.9.1"}}, false},
		{"replace for another version does not apply",
			"module m\nrequire github.com/tannevaled/hextra v0.9.0\nreplace github.com/tannevaled/hextra v0.1.0 => ../hextra\n",
			[]gomodPin{{ver: "v0.9.0"}}, false},
		{"incompatible", "module m\nrequire github.com/tannevaled/hextra v2.0.0+incompatible\n",
			[]gomodPin{{ver: "v2.0.0+incompatible"}}, false},
		{"major version suffix", "module m\nrequire github.com/tannevaled/hextra/v2 v2.1.0\n",
			[]gomodPin{{ver: "v2.1.0"}}, false},
		{"not a major version suffix", "module m\nrequire github.com/tannevaled/hextra/vx v1.1.0\nrequire github.com/tannevaled/hextra/v v1.0.0\n",
			nil, false},
		{"replace without a require has no effect",
			"module m\nreplace github.com/imfing/hextra => github.com/tannevaled/hextra v0.26.0\n", nil, false},
		{"unrelated replace", "module m\nrequire github.com/a/b v1.0.0\nreplace github.com/a/b => ../b\n", nil, false},
		{"unparsable", "module m\nrequire (\n", nil, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := parseGoMod(c.gomod, up)
			if (err != nil) != c.err {
				t.Fatalf("err = %v, want error %v", err, c.err)
			}
			if fmt.Sprint(got) != fmt.Sprint(c.want) {
				t.Errorf("got %+v\nwant %+v", got, c.want)
			}
		})
	}
}

func TestInspectEffectivePin(t *testing.T) {
	sha := strings.Repeat("f", 40)
	gomod := "module m\nrequire github.com/imfing/hextra v0.13.0\nreplace github.com/imfing/hextra => github.com/tannevaled/hextra v0.26.0\n"
	rd := readerFor(t, map[string]route{"/repos/o/r": {200, metaJSON}, "/repos/o/r/contents/go.mod": {200, fileBody(gomod)}})
	rd.tags = map[string]string{sha: "v0.26.0"}
	ps, why, err := rd.inspect("o/r", "tannevaled/hextra")
	if err != nil || why != "" || len(ps) != 1 {
		t.Fatalf("%+v %q %v", ps, why, err)
	}
	want := "o/r gomod v0.26.0 v0.26.0 main # imfing/hextra v0.13.0 => tannevaled/hextra v0.26.0"
	if got := ps[0].line(); got != want {
		t.Errorf("line = %q\nwant   %q", got, want)
	}

	bad := readerFor(t, map[string]route{"/repos/o/r": {200, metaJSON}, "/repos/o/r/contents/go.mod": {200, fileBody("module m\nrequire (\n")}})
	if ps, why, err := bad.inspect("o/r", "tannevaled/hextra"); err != nil || len(ps) != 0 || !strings.Contains(why, "go.mod unparsable") {
		t.Errorf("an unparsable go.mod is UNREAD: %+v %q %v", ps, why, err)
	}

	rel := readerFor(t, map[string]route{"/repos/tannevaled/site": {200, `{"full_name":"tannevaled/site","default_branch":"main"}`},
		"/repos/tannevaled/site/contents/.gitmodules": {200, fileBody("[submodule \"x\"]\n\tpath = th\n\turl = ../hextra.git\n")},
		"/repos/tannevaled/site/contents/th":          {200, `{"type":"submodule","sha":"` + sha + `"}`}})
	if ps, why, err := rel.inspect("tannevaled/site", "tannevaled/hextra"); err != nil || why != "" || len(ps) != 1 {
		t.Errorf("a relative url resolves against the repository: %+v %q %v", ps, why, err)
	}
	unres := readerFor(t, map[string]route{"/repos/o/r": {200, metaJSON},
		"/repos/o/r/contents/.gitmodules": {200, fileBody("[submodule \"x\"]\n\tpath = th\n\turl = ../../../x\n")}})
	if ps, why, err := unres.inspect("o/r", "tannevaled/hextra"); err != nil || len(ps) != 0 || !strings.Contains(why, "escapes") {
		t.Errorf("an unresolvable url is UNREAD: %+v %q %v", ps, why, err)
	}
}

func TestSummaryScopeAndReplaced(t *testing.T) {
	var b bytes.Buffer
	summarize(&b, []pin{
		{"o/a", "gomod", "v1.0.0", "v1.0.0", "main", ""},
		{"o/b", "gomod-replaced", "local:../h", "", "main", "x"},
	}, 3, nil)
	out := b.String()
	if !strings.Contains(out, "scope: the clones found on this disk") {
		t.Errorf("the summary must say its total is the clones on this disk:\n%s", out)
	}
	if strings.Contains(out, "local:../h") {
		t.Errorf("a local replace must not be counted as a version:\n%s", out)
	}
	if !strings.Contains(out, "distinct pinning repositories 2") {
		t.Errorf("both repositories are pinners:\n%s", out)
	}
}

func TestContentsURLHostile(t *testing.T) {
	got, err := contentsURL("o/r", "a b/c?d#e%f", "feat#1&x=y")
	if err != nil {
		t.Fatal(err)
	}
	want := "repos/o/r/contents/a%20b/c%3Fd%23e%25f?ref=feat%231%26x%3Dy"
	if got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	for _, p := range []string{"../x", "a/../b", "a/./b", "a//b", "", "/abs", ".."} {
		if u, err := contentsURL("o/r", p, "main"); err == nil {
			t.Errorf("path %q must be refused, got %q", p, u)
		}
	}
}

// TestRequestsAreEscaped drives inspect with a hostile .gitmodules path and a
// hostile branch name against a recording server: the request must reach the
// contents endpoint of the repository, escaped, with the branch as ref.
func TestRequestsAreEscaped(t *testing.T) {
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-RateLimit-Remaining", "4000")
		seen = append(seen, r.URL.EscapedPath()+"?"+r.URL.RawQuery)
		switch r.URL.Path {
		case "/rate_limit":
			fmt.Fprint(w, `{"resources":{"core":{"remaining":4000},"graphql":{"remaining":4000}}}`)
		case "/repos/o/r":
			fmt.Fprint(w, `{"full_name":"o/r","default_branch":"feat#1"}`)
		case "/repos/o/r/contents/.gitmodules":
			fmt.Fprintf(w, `{"type":"file","encoding":"base64","content":%q}`,
				enc("[submodule \"x\"]\n\tpath = \"a?b#c\"\n\turl = https://github.com/tannevaled/hextra\n"))
		case "/repos/o/r/contents/a?b#c":
			fmt.Fprint(w, `{"type":"submodule","sha":"abc"}`)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	c := ghclient.New("secret", 0)
	c.Base = srv.URL
	rd := &reader{c: c, tags: map[string]string{}}
	ps, why, err := rd.inspect("o/r", "tannevaled/hextra")
	if err != nil || why != "" || len(ps) != 1 {
		t.Fatalf("%+v %q %v\nrequests: %v", ps, why, err, seen)
	}
	found := false
	for _, s := range seen {
		if s == "/repos/o/r/contents/a%3Fb%23c?ref=feat%231" {
			found = true
		}
	}
	if !found {
		t.Errorf("the gitlink request was not escaped as expected: %v", seen)
	}

	// A dot-dot path never leaves the client.
	n := len(seen)
	srv2 := readerFor(t, map[string]route{"/repos/o/r": {200, metaJSON},
		"/repos/o/r/contents/.gitmodules": {200, fileBody("[submodule \"x\"]\n\tpath = ../../other/repo/contents/x\n\turl = https://github.com/tannevaled/hextra\n")}})
	if _, _, err := srv2.inspect("o/r", "tannevaled/hextra"); err == nil || !strings.Contains(err.Error(), "refusing path") {
		t.Errorf("a .. path must be refused: %v", err)
	}
	if len(seen) != n {
		t.Errorf("unexpected requests: %v", seen[n:])
	}
}

func TestMentionsRelativeAndLookalike(t *testing.T) {
	root := t.TempDir()
	mk := func(name, origin, gm string) string {
		clone(t, root, name, origin, gm)
		return filepath.Join(root, name)
	}
	sub := func(url string) string { return "[submodule \"x\"]\n\tpath = th\n\turl = " + url + "\n" }
	if ok, err := mentions(mk("rel", "https://github.com/tannevaled/site.git", sub("../hextra.git")), "tannevaled/hextra"); !ok || err != nil {
		t.Errorf("a relative url naming the upstream is a candidate: %v %v", ok, err)
	}
	if ok, err := mentions(mk("other", "https://github.com/o/site.git", sub("../hextra.git")), "tannevaled/hextra"); ok || err != nil {
		t.Errorf("a relative url under another owner is not: %v %v", ok, err)
	}
	if ok, err := mentions(mk("look", "https://github.com/o/site.git", sub("https://notgithub.com/tannevaled/hextra")), "tannevaled/hextra"); ok || err != nil {
		t.Errorf("a lookalike host is not a candidate: %v %v", ok, err)
	}
	if ok, err := mentions(mk("slash", "https://github.com/o/site.git", sub("https://github.com/tannevaled/hextra/")), "tannevaled/hextra"); !ok || err != nil {
		t.Errorf("a trailing slash is a candidate: %v %v", ok, err)
	}
	un := mk("unres", "https://example.com/o/site.git", sub("../hextra"))
	if ok, err := mentions(un, "tannevaled/hextra"); ok || err == nil {
		t.Errorf("a relative url with no GitHub origin is unknown, not absent: %v %v", ok, err)
	}
	slugs, unresolved, err := candidates([]string{root}, "tannevaled/hextra")
	if err != nil || fmt.Sprint(slugs) != "[o/site tannevaled/site]" {
		t.Errorf("candidates: %v %v %v", slugs, unresolved, err)
	}
	if len(unresolved) != 1 || !strings.HasPrefix(unresolved[0], "unres: ") {
		t.Errorf("the unresolvable directory must be listed as unresolved: %v", unresolved)
	}
}

func TestRelativeGitdir(t *testing.T) {
	root := t.TempDir()
	common := filepath.Join(root, "common")
	os.MkdirAll(filepath.Join(common, ".git", "worktrees", "wt"), 0o755)
	os.WriteFile(filepath.Join(common, ".git", "config"), []byte("[remote \"origin\"]\n\turl = https://github.com/w/t\n"), 0o644)
	os.WriteFile(filepath.Join(common, ".git", "worktrees", "wt", "commondir"), []byte("../..\n"), 0o644)
	wt := filepath.Join(root, "wt")
	os.MkdirAll(wt, 0o755)
	os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: ../common/.git/worktrees/wt\n"), 0o644)
	t.Chdir(t.TempDir()) // the relative path is read against the .git file's directory, not the process's
	if s, err := originSlug(wt); err != nil || s != "w/t" {
		t.Errorf("relative gitdir: %q %v", s, err)
	}
}

func TestGoModTagIncompatible(t *testing.T) {
	r := &reader{tags: map[string]string{strings.Repeat("a", 40): "v2.0.0"}}
	if got := r.goModTag("v2.0.0+incompatible"); got != "v2.0.0" {
		t.Errorf("goModTag(+incompatible) = %q, want v2.0.0", got)
	}
}
