package main

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-fleettools/fleettools/internal/cli"
)

func TestParseGitmodules(t *testing.T) {
	txt := "[submodule \"a\"]\n\tpath = themes/hextra\n\turl = https://github.com/tannevaled/hextra.git\n" +
		"[submodule \"b\"]\n\tpath = brand\n\turl = https://github.com/claimward/brand.git\n" +
		"[submodule \"c\"]\n\tpath = t2\n\turl = git@github.com:Tannevaled/hextra\n"
	got, err := parseGitmodules(txt, "tannevaled/hextra", "")
	if err != nil || len(got) != 2 || got[0].path != "themes/hextra" || got[1].path != "t2" {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestParseGoMod(t *testing.T) {
	g, err := parseGoMod("module x\nrequire (\n\tgithub.com/tannevaled/hextra v0.25.0 // indirect\n)\n", "tannevaled/hextra")
	if err != nil || len(g) != 1 || g[0].ver != "v0.25.0" || g[0].local || g[0].note != "" {
		t.Fatal(g, err)
	}
	if g, _ := parseGoMod("module x\nrequire github.com/tannevaled/hextra-other v1.0.0\n", "tannevaled/hextra"); len(g) != 0 {
		t.Fatal("a longer module path must not match")
	}
}

func enc(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

func clone(t *testing.T, root, name, origin, gitmodules string) {
	t.Helper()
	d := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Join(d, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := "[remote \"origin\"]\n\turl = " + origin + "\n\tfetch = x\n"
	os.WriteFile(filepath.Join(d, ".git", "config"), []byte(cfg), 0o644)
	os.WriteFile(filepath.Join(d, ".gitmodules"), []byte(gitmodules), 0o644)
}

func drive(args ...string) (string, string, int) {
	var o, e bytes.Buffer
	code := cli.Drive(RootCmd(), args, &o, &e)
	return o.String(), e.String(), code
}

func TestEndToEnd(t *testing.T) {
	sha := strings.Repeat("a", 40)
	old := strings.Repeat("b", 40)
	sub := "[submodule \"x\"]\n\tpath = th\n\turl = https://github.com/tannevaled/hextra.git\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-RateLimit-Remaining", "4000")
		switch p := r.URL.Path; p {
		case "/rate_limit":
			fmt.Fprint(w, `{"resources":{"core":{"remaining":4000},"graphql":{"remaining":4000}}}`)
		case "/repos/tannevaled/hextra/tags":
			fmt.Fprintf(w, `[{"name":"v0.26.0","commit":{"sha":%q}}]`, sha)
		case "/repos/o/old-name": // renamed: GitHub answers 301 to the new name
			w.Header().Set("Location", "http://"+r.Host+"/repos/o/sub")
			w.WriteHeader(301)
		case "/repos/o/sub":
			fmt.Fprint(w, `{"full_name":"o/sub","default_branch":"main"}`)
		case "/repos/o/sub/contents/.gitmodules":
			fmt.Fprintf(w, `{"type":"file","encoding":"base64","content":%q}`, enc(sub))
		case "/repos/o/sub/contents/th":
			fmt.Fprintf(w, `{"type":"submodule","sha":%q}`, sha)
		case "/repos/p/mod":
			fmt.Fprint(w, `{"full_name":"p/mod","default_branch":"trunk"}`)
		case "/repos/p/mod/contents/go.mod":
			fmt.Fprintf(w, `{"type":"file","encoding":"base64","content":%q}`, enc("module m\nrequire github.com/tannevaled/hextra v0.0.0-20261201000000-"+old[:12]+"\n"))
		case "/repos/q/moved":
			fmt.Fprint(w, `{"full_name":"q/moved","default_branch":"main"}`)
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	root := t.TempDir()
	clone(t, root, "a", "git@github.com:o/sub.git", sub)
	clone(t, root, "b", "https://github.com/o/old-name", sub)  // same repo, renamed
	clone(t, root, "c", "https://github.com/q/moved.git", sub) // default branch no longer pins
	clone(t, root, "d", "https://github.com/gone/away.git", sub)
	clone(t, root, "e", "https://github.com/z/unrelated.git", "[submodule \"x\"]\n\tpath = y\n\turl = https://github.com/other/theme\n")
	os.MkdirAll(filepath.Join(root, "f"), 0o755)
	os.WriteFile(filepath.Join(root, "f", "go.mod"), []byte("require github.com/tannevaled/hextra v0.0.0\n"), 0o644)
	os.MkdirAll(filepath.Join(root, "f", ".git"), 0o755)
	os.WriteFile(filepath.Join(root, "f", ".git", "config"), []byte("[remote \"origin\"]\n\turl = https://github.com/p/mod\n"), 0o644)
	tok := filepath.Join(root, "tok")
	os.WriteFile(tok, []byte("secret\n"), 0o600)
	out := filepath.Join(t.TempDir(), "pins.txt")

	so, se, code := drive("--upstream", "tannevaled/hextra", "--token-file", tok, "--base", srv.URL, "--out", out, root)
	if code != 1 {
		t.Fatalf("exit %d, want 1 (two UNREAD)\n%s\n%s", code, so, se)
	}
	b, _ := os.ReadFile(out)
	got := string(b)
	if strings.Count(got, "o/sub submodule "+sha+" v0.26.0 main\n") != 1 {
		t.Errorf("a repository seen twice (rename) must be one line:\n%s", got)
	}
	if !strings.Contains(got, "p/mod gomod v0.0.0-20261201000000-"+old[:12]+" - trunk\n") {
		t.Errorf("go.mod pin missing:\n%s", got)
	}
	for _, want := range []string{"# UNREAD q/moved: default branch main holds no pin", "# UNREAD gone/away: repository HTTP 404"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "z/unrelated") {
		t.Errorf("a repository that pins something else is not a candidate:\n%s", got)
	}
	if !strings.Contains(so, "distinct pinning repositories 2, UNREAD 2") || !strings.Contains(so, "v0.26.0") {
		t.Errorf("summary:\n%s", so)
	}
}

func TestUsageAndWrongRoots(t *testing.T) {
	if _, _, code := drive("--upstream", "bad", t.TempDir()); code != 2 {
		t.Errorf("a malformed upstream: exit %d, want 2", code)
	}
	root := t.TempDir()
	tok := filepath.Join(root, "tok")
	os.WriteFile(tok, []byte("secret\n"), 0o600)
	_, se, code := drive("--upstream", "a/b", "--token-file", tok, root)
	if code != 2 || !strings.Contains(se, "wrong roots") {
		t.Errorf("an empty scan must not pass: exit %d, %s", code, se)
	}
}
