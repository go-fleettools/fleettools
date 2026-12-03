package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-fleettools/fleettools/internal/cli"
)

const ghsa = "GHSA-c2f3-h4j5-m6pq"

type server struct {
	*httptest.Server
	tags    map[string]bool
	state   string
	patched string
	desc    string
	reqs    []string
	bodies  []string
	auth    []string

	rng            string
	forkStatus     int
	ignoreVersions bool

	// misbehaviours of the fake API, each switched on by one test
	two        bool // the advisory names a second vulnerability
	clobber    bool // a PATCH also changes the second one
	dropSecond bool // after a PATCH the reply names only the first
	ignoreDesc bool // a PATCH leaves the description alone
	patchedYet bool
}

func newServer(t *testing.T) *server {
	t.Helper()
	s := &server{tags: map[string]bool{"v0.3.4": true}, state: "draft", patched: "0.3.4", desc: "line one\nold workaround\nline three", rng: "< 0.3.4"}
	mux := http.NewServeMux()
	adv := func() string {
		d, _ := json.Marshal(s.desc)
		pv := "null"
		if s.patched != "" {
			pv = `"` + s.patched + `"`
		}
		second := ""
		if s.two && !(s.dropSecond && s.patchedYet) {
			p := "1"
			if s.clobber && s.patchedYet {
				p = "9"
			}
			second = `,{"package":{"ecosystem":"go","name":"n"},"vulnerable_version_range":"< 1","patched_versions":"` + p + `"}`
		}
		return `{"description":` + string(d) + `,"ghsa_id":"` + ghsa + `","html_url":"https://github.com/o/r/security/advisories/` + ghsa +
			`","state":"` + s.state + `","summary":"sum","severity":"high","vulnerabilities":[{"package":{"ecosystem":"go","name":"m"},"vulnerable_version_range":"` + s.rng + `","patched_versions":` + pv + `,"vulnerable_functions":["F"]}` + second + `]}`
	}
	mux.HandleFunc("/repos/o/r/security-advisories", func(w http.ResponseWriter, r *http.Request) {
		s.record(r)
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusCreated)
		}
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, "["+adv()+"]")
			return
		}
		_, _ = io.WriteString(w, adv())
	})
	mux.HandleFunc("/repos/o/r/security-advisories/"+ghsa, func(w http.ResponseWriter, r *http.Request) {
		s.record(r)
		if r.Method == http.MethodPatch {
			var in struct {
				Description     *string `json:"description"`
				State           string  `json:"state"`
				Vulnerabilities []struct {
					Range   string  `json:"vulnerable_version_range"`
					Patched *string `json:"patched_versions"`
				} `json:"vulnerabilities"`
			}
			_ = json.Unmarshal([]byte(s.bodies[len(s.bodies)-1]), &in)
			s.patchedYet = true
			if in.Description != nil && !s.ignoreDesc {
				s.desc = *in.Description
			}
			if in.State == "published" {
				s.state = "published"
			}
			if len(in.Vulnerabilities) >= 1 && !s.ignoreVersions {
				s.rng = in.Vulnerabilities[0].Range
				s.patched = ""
				if in.Vulnerabilities[0].Patched != nil {
					s.patched = *in.Vulnerabilities[0].Patched
				}
			}
		}
		_, _ = io.WriteString(w, adv())
	})
	mux.HandleFunc("/repos/o/r/security-advisories/"+ghsa+"/forks", func(w http.ResponseWriter, r *http.Request) {
		s.record(r)
		if s.forkStatus != 0 {
			http.Error(w, `{"message":"nope"}`, s.forkStatus)
			return
		}
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, `{"full_name":"o/r-ghsa-c2f3-h4j5-m6pq","clone_url":"https://github.com/o/r-ghsa-c2f3-h4j5-m6pq.git"}`)
	})
	mux.HandleFunc("/repos/o/r/git/ref/tags/", func(w http.ResponseWriter, r *http.Request) {
		s.record(r)
		tag := strings.TrimPrefix(r.URL.Path, "/repos/o/r/git/ref/tags/")
		if !s.tags[tag] {
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(w, `{"ref":"refs/tags/`+tag+`"}`)
	})
	s.Server = httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return s
}

func (s *server) record(r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	s.reqs = append(s.reqs, r.Method+" "+r.URL.Path)
	s.bodies = append(s.bodies, string(b))
	s.auth = append(s.auth, r.Header.Get("Authorization"))
}

func (s *server) wrote() bool {
	for _, q := range s.reqs {
		if !strings.HasPrefix(q, "GET ") {
			return true
		}
	}
	return false
}

func file(t *testing.T, name, content string, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	return p
}

func exec(t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd := RootCmd()
	var out strings.Builder
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return out.String(), err
}

func newArgs(t *testing.T, s *server, extra ...string) []string {
	return append([]string{"o/r", "--new", "--base", s.URL,
		"--token-file", file(t, "tok", "SEKRIT", 0o600),
		"--summary", "acceptor trusts the realm", "--body-file", file(t, "b.md", "The acceptor took the realm from the authenticator.", 0o644),
		"--severity", "high", "--cwe", "CWE-290", "--package", "go:github.com/go-authn/krb5",
		"--affected", "< v0.3.4", "--patched", "v0.3.4", "--credit", "alice"}, extra...)
}

func TestNewCreatesADraftWithTheDocumentedFields(t *testing.T) {
	s := newServer(t)
	out, err := exec(t, newArgs(t, s)...)
	if err != nil {
		t.Fatal(err, out)
	}
	if !strings.Contains(out, "created: "+ghsa+" [draft]") {
		t.Errorf("output: %s", out)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(s.bodies[0]), &got); err != nil {
		t.Fatal(err)
	}
	if got["severity"] != "high" || got["summary"] != "acceptor trusts the realm" || got["description"] == "" {
		t.Errorf("payload: %s", s.bodies[0])
	}
	v := got["vulnerabilities"].([]any)[0].(map[string]any)
	if v["vulnerable_version_range"] != "< 0.3.4" || v["patched_versions"] != "0.3.4" {
		t.Errorf("versions: %v", v)
	}
	if p := v["package"].(map[string]any); p["ecosystem"] != "go" || p["name"] != "github.com/go-authn/krb5" {
		t.Errorf("package: %v", p)
	}
	if got["cwe_ids"].([]any)[0] != "CWE-290" || got["credits"].([]any)[0].(map[string]any)["type"] != "reporter" {
		t.Errorf("cwe/credits: %s", s.bodies[0])
	}
	if strings.Contains(s.bodies[0], "state") {
		t.Errorf("a draft is the default; nothing may ask for publication: %s", s.bodies[0])
	}
}

func TestTokenOnlyInTheHeader(t *testing.T) {
	s := newServer(t)
	if _, err := exec(t, newArgs(t, s)...); err != nil {
		t.Fatal(err)
	}
	for i := range s.reqs {
		if s.auth[i] != "Bearer SEKRIT" || strings.Contains(s.reqs[i]+s.bodies[i], "SEKRIT") {
			t.Errorf("request %d: auth %q, line %q", i, s.auth[i], s.reqs[i])
		}
	}
}

func TestNewRefusesLocallyBeforeAnyRequest(t *testing.T) {
	cases := map[string][]string{
		"severity": {"--severity", "urgent"},
		"cwe":      {"--cwe", "290"},
		"package":  {"--package", "krb5"},
		"cve":      {"--cve-id", "CVE-1"},
		"credit":   {"--credit", "bob:boss"},
		"summary":  {"--summary", "two\nlines"},
	}
	for name, extra := range cases {
		s := newServer(t)
		if _, err := exec(t, newArgs(t, s, extra...)...); err == nil {
			t.Errorf("%s: accepted", name)
		}
		if len(s.reqs) != 0 {
			t.Errorf("%s: a request left before the refusal: %v", name, s.reqs)
		}
	}
}

func TestBodyGoesThroughThePrivatePathGate(t *testing.T) {
	s := newServer(t)
	// A fixed path, as ghissue's own test uses: the machine's home directory is
	// not the same on CI, which is how this test first went red there.
	private := "## Measurement\n\n`/Users/alicia/Documents/fairshare-b300/fairshare-b300.tex`, 36 pages.\n"
	if _, err := exec(t, newArgs(t, s, "--body-file", file(t, "b.md", private, 0o644))...); err == nil {
		t.Error("a body naming a home directory was accepted")
	}
	if len(s.reqs) != 0 {
		t.Errorf("requests: %v", s.reqs)
	}
	ok := "`/Users/runner/.pkgx` is the runner's home directory.\n"
	if _, err := exec(t, newArgs(t, s, "--body-file", file(t, "b.md", ok, 0o644))...); err != nil {
		t.Errorf("a legitimate path was refused: %v", err)
	}
}

func TestDryRunSendsNothing(t *testing.T) {
	s := newServer(t)
	out, err := exec(t, newArgs(t, s, "--dry-run")...)
	if err != nil || !strings.Contains(out, "NOT sent") || len(s.reqs) != 0 {
		t.Fatalf("%v %s %v", err, out, s.reqs)
	}
}

func pubArgs(t *testing.T, s *server, extra ...string) []string {
	return append([]string{"o/r", "publish", ghsa, "--base", s.URL,
		"--token-file", file(t, "tok", "SEKRIT", 0o600)}, extra...)
}

func TestPublishChecksTheTagThenPublishes(t *testing.T) {
	s := newServer(t)
	out, err := exec(t, pubArgs(t, s)...)
	if err != nil {
		t.Fatal(err, out)
	}
	for _, want := range []string{ghsa + " [draft]", "released tag v0.3.4", "state: published"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	last := len(s.reqs) - 1
	if !strings.HasPrefix(s.reqs[last], "PATCH ") || s.bodies[last] != `{"state":"published"}` {
		t.Errorf("last request %s %s", s.reqs[last], s.bodies[last])
	}
}

func TestPublishRefusesAPatchedVersionThatIsNotATag(t *testing.T) {
	s := newServer(t)
	s.tags = map[string]bool{}
	out, err := exec(t, pubArgs(t, s)...)
	if err == nil || !strings.Contains(err.Error(), "not a released tag") {
		t.Fatalf("err %v\n%s", err, out)
	}
	if s.wrote() {
		t.Errorf("wrote anyway: %v", s.reqs)
	}
	if !strings.Contains(out, ghsa) {
		t.Errorf("the advisory was not printed first:\n%s", out)
	}
}

func TestPublishRefusesWhatIsNotADraft(t *testing.T) {
	s := newServer(t)
	s.state = "published"
	if _, err := exec(t, pubArgs(t, s)...); err == nil || s.wrote() {
		t.Fatalf("err %v reqs %v", err, s.reqs)
	}
}

func TestPublishRefusesNoPatchedVersion(t *testing.T) {
	s := newServer(t)
	s.patched = ""
	if _, err := exec(t, pubArgs(t, s)...); err == nil || s.wrote() {
		t.Fatalf("err %v reqs %v", err, s.reqs)
	}
}

func TestPublishDryRunWritesNothing(t *testing.T) {
	s := newServer(t)
	if _, err := exec(t, pubArgs(t, s, "--dry-run")...); err != nil || s.wrote() {
		t.Fatalf("err %v reqs %v", err, s.reqs)
	}
}

func TestPublishRefusesAMalformedId(t *testing.T) {
	s := newServer(t)
	if _, err := exec(t, "o/r", "publish", "GHSA-1", "--base", s.URL, "--token-file", file(t, "tok", "x", 0o600)); err == nil {
		t.Fatal("accepted")
	}
}

func editArgs(t *testing.T, s *server, body string, extra ...string) []string {
	return append([]string{"o/r", "edit", ghsa, "--base", s.URL,
		"--token-file", file(t, "tok", "SEKRIT", 0o600),
		"--body-file", file(t, "b.md", body, 0o644)}, extra...)
}

func TestEditShowsTheDiffThenReplacesTheDescription(t *testing.T) {
	s := newServer(t)
	out, err := exec(t, editArgs(t, s, "line one\nnew workaround\nline three\n")...)
	if err != nil {
		t.Fatal(err, out)
	}
	for _, want := range []string{"- old workaround", "+ new workaround", "  line one", "edited: " + ghsa} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	last := len(s.reqs) - 1
	if !strings.HasPrefix(s.reqs[last], "PATCH ") || s.bodies[last] != `{"description":"line one\nnew workaround\nline three\n"}` {
		t.Errorf("last request %s %s", s.reqs[last], s.bodies[last])
	}
	if strings.Contains(s.bodies[last], "state") {
		t.Errorf("an edit must not touch the state: %s", s.bodies[last])
	}
}

func TestEditRefusesAPublishedAdvisory(t *testing.T) {
	s := newServer(t)
	s.state = "published"
	_, err := exec(t, editArgs(t, s, "new text\n")...)
	if err == nil || !strings.Contains(err.Error(), "only a draft") || s.wrote() {
		t.Fatalf("err %v reqs %v", err, s.reqs)
	}
}

func TestEditDryRunWritesNothing(t *testing.T) {
	s := newServer(t)
	out, err := exec(t, editArgs(t, s, "new text\n", "--dry-run")...)
	if err != nil || s.wrote() || !strings.Contains(out, "NOT sent") {
		t.Fatalf("err %v reqs %v\n%s", err, s.reqs, out)
	}
}

func TestEditGatesTheBodyBeforeAnyRequest(t *testing.T) {
	s := newServer(t)
	private := "`/Users/alicia/Documents/fairshare-b300/fairshare-b300.tex`, 36 pages.\n"
	if _, err := exec(t, editArgs(t, s, private)...); err == nil || len(s.reqs) != 0 {
		t.Fatalf("err %v reqs %v", err, s.reqs)
	}
	if _, err := exec(t, "o/r", "edit", ghsa, "--base", s.URL, "--token-file", file(t, "tok", "x", 0o600)); err == nil || len(s.reqs) != 0 {
		t.Fatalf("a missing --body-file was accepted: %v", err)
	}
}

func TestLineDiff(t *testing.T) {
	if got, want := lineDiff("a\nb\nc", "a\nx\nc\nd"), "  a\n- b\n+ x\n  c\n+ d\n"; got != want {
		t.Errorf("got %q want %q", got, want)
	}
}

func TestList(t *testing.T) {
	s := newServer(t)
	out, err := exec(t, "o/r", "list", "--base", s.URL, "--token-file", file(t, "tok", "x", 0o600))
	if err != nil || !strings.Contains(out, ghsa+" [draft]") {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestRefusesAWorldReadableTokenAndHTTP(t *testing.T) {
	s := newServer(t)
	if _, err := exec(t, "o/r", "list", "--base", s.URL, "--token-file", file(t, "tok", "x", 0o644)); err == nil {
		t.Error("a world-readable token file was accepted")
	}
	if _, err := exec(t, "o/r", "list", "--base", "http://example.com"); err == nil {
		t.Error("plain http was accepted")
	}
}

func TestNoV(t *testing.T) {
	for in, want := range map[string]string{"< v0.3.4": "< 0.3.4", "v0.3.4": "0.3.4", ">= 1.0, < v2.0.0": ">= 1.0, < 2.0.0", "0.3.4": "0.3.4"} {
		if got := noV(in); got != want {
			t.Errorf("noV(%q) = %q, want %q", in, got, want)
		}
	}
}

func forkArgs(t *testing.T, s *server, id string) []string {
	return []string{"o/r", "fork", id, "--base", s.URL, "--token-file", file(t, "tok", "SEKRIT", 0o600)}
}

func exitCode(err error) int {
	var e *cli.Exit
	if errors.As(err, &e) {
		return e.Code
	}
	return -1
}

func TestForkPrintsNameAndCloneURLOnly(t *testing.T) {
	s := newServer(t)
	cmd := RootCmd()
	var out, errw strings.Builder
	cmd.SetOut(&out)
	cmd.SetErr(&errw)
	cmd.SetArgs(forkArgs(t, s, ghsa))
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	want := "o/r-ghsa-c2f3-h4j5-m6pq\nhttps://github.com/o/r-ghsa-c2f3-h4j5-m6pq.git\n"
	if out.String() != want {
		t.Errorf("stdout %q, want %q", out.String(), want)
	}
	if !strings.Contains(errw.String(), "5 minutes") {
		t.Errorf("no async note on stderr: %q", errw.String())
	}
	if len(s.reqs) != 1 || s.reqs[0] != "POST /repos/o/r/security-advisories/"+ghsa+"/forks" || s.auth[0] != "Bearer SEKRIT" {
		t.Errorf("requests %v auth %v", s.reqs, s.auth)
	}
}

func TestForkRefusesAMalformedIdBeforeAnyRequest(t *testing.T) {
	s := newServer(t)
	for _, id := range []string{"GHSA-xxxx-xxxx-xxxx", "ghsa-c2f3-h4j5-m6pq", ghsa + "\n", ghsa + "-x", "../" + ghsa, ""} {
		if _, err := exec(t, forkArgs(t, s, id)...); err == nil {
			t.Errorf("%q accepted", id)
		}
	}
	if len(s.reqs) != 0 {
		t.Fatalf("requests sent: %v", s.reqs)
	}
	if _, err := exec(t, "o/r", "fork", "--base", s.URL); err == nil {
		t.Error("fork without an id accepted")
	}
}

func TestForkStatusesMapToExitCodes(t *testing.T) {
	for _, c := range []struct {
		status, code int
		want         string
	}{
		{404, 3, "absent"},
		{401, 4, "repository_advisories:write"},
		{403, 4, "repository_advisories:write"},
		{422, 2, "422"},
		{400, 2, "400"},
	} {
		s := newServer(t)
		s.forkStatus = c.status
		cmd := RootCmd()
		var outw strings.Builder
		cmd.SetOut(&outw)
		cmd.SetErr(io.Discard)
		cmd.SetArgs(forkArgs(t, s, ghsa))
		err := cmd.Execute()
		out := outw.String()
		if err == nil || exitCode(err) != c.code && !(c.code == 2 && exitCode(err) == -1) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("status %d: err %v code %d", c.status, err, exitCode(err))
		}
		if out != "" {
			t.Errorf("status %d wrote %q to the answer stream", c.status, out)
		}
	}
}

func TestForkRefusesAnAnswerWithoutACloneURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, `{"full_name":"o/x"}`)
	}))
	defer srv.Close()
	_, err := exec(t, "o/r", "fork", ghsa, "--base", srv.URL, "--token-file", file(t, "tok", "x", 0o600))
	if err == nil {
		t.Fatal("accepted")
	}
}

func TestForkAcceptsAnExistingForkAnswering200(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"full_name":"o/f","clone_url":"https://github.com/o/f.git"}`)
	}))
	defer srv.Close()
	out, err := exec(t, "o/r", "fork", ghsa, "--base", srv.URL, "--token-file", file(t, "tok", "x", 0o600))
	if err != nil || out != "o/f\nhttps://github.com/o/f.git\n" {
		t.Fatalf("%q %v", out, err)
	}
}

func lastPatch(t *testing.T, s *server) string {
	t.Helper()
	last := len(s.reqs) - 1
	if !strings.HasPrefix(s.reqs[last], "PATCH ") {
		t.Fatalf("last request %s", s.reqs[last])
	}
	// encoding/json writes "<" as a six-character escape; both are the same JSON.
	return strings.ReplaceAll(s.bodies[last], "\\u003c", "<")
}

func TestEditPatchedChangesOnlyPatchedVersions(t *testing.T) {
	s := newServer(t)
	s.patched = "0.42.0"
	out, err := exec(t, "o/r", "edit", ghsa, "--patched", "v0.3.5", "--base", s.URL, "--token-file", file(t, "tok", "SEKRIT", 0o600))
	if err != nil {
		t.Fatal(err, out)
	}
	want := `{"vulnerabilities":[{"package":{"ecosystem":"go","name":"m"},"patched_versions":"0.3.5","vulnerable_functions":["F"],"vulnerable_version_range":"< 0.3.4"}]}`
	if got := lastPatch(t, s); got != want {
		t.Errorf("PATCH body\n got %s\nwant %s", got, want)
	}
	if !strings.Contains(out, `patched "0.42.0" -> "0.3.5"`) || !strings.Contains(out, "edited: "+ghsa) {
		t.Errorf("output:\n%s", out)
	}
}

func TestEditClearPatchedSendsNull(t *testing.T) {
	s := newServer(t)
	if out, err := exec(t, "o/r", "edit", ghsa, "--clear-patched", "--base", s.URL, "--token-file", file(t, "tok", "x", 0o600)); err != nil {
		t.Fatal(err, out)
	}
	if got := lastPatch(t, s); !strings.Contains(got, `"patched_versions":null`) {
		t.Errorf("body %s", got)
	}
}

func TestEditAffectedAndPatchedTogetherAndWithDescription(t *testing.T) {
	s := newServer(t)
	out, err := exec(t, editArgs(t, s, "line one\nnew workaround\nline three\n", "--patched", "0.3.5", "--affected", "< v0.3.5")...)
	if err != nil {
		t.Fatal(err, out)
	}
	got := lastPatch(t, s)
	for _, w := range []string{`"description":`, `"patched_versions":"0.3.5"`, `"vulnerable_version_range":"< 0.3.5"`} {
		if !strings.Contains(got, w) {
			t.Errorf("missing %s in %s", w, got)
		}
	}
}

func TestEditRefusesWhenTheAPIReportsAnotherVersion(t *testing.T) {
	s := newServer(t)
	s.ignoreVersions = true
	_, err := exec(t, "o/r", "edit", ghsa, "--patched", "0.3.5", "--base", s.URL, "--token-file", file(t, "tok", "x", 0o600))
	if err == nil || !strings.Contains(err.Error(), "not the") {
		t.Fatalf("a mismatch was accepted: %v", err)
	}
}

func TestEditVersionsDryRunAndPublishedAndExclusiveFlags(t *testing.T) {
	s := newServer(t)
	tok := file(t, "tok", "x", 0o600)
	if _, err := exec(t, "o/r", "edit", ghsa, "--patched", "0.3.5", "--dry-run", "--base", s.URL, "--token-file", tok); err != nil || s.wrote() {
		t.Fatalf("dry-run: %v wrote %v", err, s.reqs)
	}
	s.state = "published"
	if _, err := exec(t, "o/r", "edit", ghsa, "--patched", "0.3.5", "--base", s.URL, "--token-file", tok); err == nil || s.wrote() {
		t.Fatalf("published: %v", err)
	}
	n := len(s.reqs)
	if _, err := exec(t, "o/r", "edit", ghsa, "--patched", "1", "--clear-patched", "--base", s.URL, "--token-file", tok); err == nil || len(s.reqs) != n {
		t.Fatalf("exclusive flags: %v", err)
	}
}

func TestEditSeveralVulnerabilitiesNeedsPackage(t *testing.T) {
	raw := json.RawMessage(`[{"package":{"ecosystem":"go","name":"a"},"patched_versions":"1","extra":1},{"package":{"ecosystem":"go","name":"b"},"patched_versions":"2"}]`)
	if _, _, err := versionsPayload(raw, opts{patched: "v3"}); err == nil {
		t.Error("ambiguous selection accepted")
	}
	vs, i, err := versionsPayload(raw, opts{patched: "v3", pkg: "go:b"})
	if err != nil || i != 1 || vs[1].str("patched_versions") != "3" || vs[0].str("patched_versions") != "1" {
		t.Fatalf("%v %d %v", err, i, vs)
	}
	if _, ok := vs[0]["extra"]; ok {
		t.Error("an undocumented field went back")
	}
	if _, _, err := versionsPayload(raw, opts{patched: "3", pkg: "go:zz"}); err == nil {
		t.Error("unknown package accepted")
	}
}

func FuzzGHSAID(f *testing.F) {
	for _, s := range []string{ghsa, "GHSA-xxxx-xxxx-xxxx", "", "GHSA-c2f3-h4j5-m6pq\n", "ghsa-c2f3-h4j5-m6pq", "GHSA-c2f3-h4j5-m6pq-", "GHSA-ÀÀÀÀ-h4j5-m6pq", "GHSA-c2f3-h4j5-m6p\x00"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if !validGHSA(s) {
			return
		}
		if len(s) != 19 || !strings.HasPrefix(s, "GHSA-") {
			t.Fatalf("accepted %q", s)
		}
		for i, r := range s {
			if i == 4 || i == 9 || i == 14 {
				if r != '-' {
					t.Fatalf("accepted %q", s)
				}
			} else if i > 4 && !strings.ContainsRune("23456789cfghjmpqrvwx", r) {
				t.Fatalf("accepted %q", s)
			}
		}
	})
}

// spy answers every path 404 and records it, so a test can prove that nothing
// was sent at all (the fake above only records the paths it knows).
func spy(t *testing.T) (*httptest.Server, *[]string) {
	t.Helper()
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Method+" "+r.URL.Path)
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	return srv, &got
}

func TestMalformedIdsAndMissingTokenSendNothing(t *testing.T) {
	srv, got := spy(t)
	tok := file(t, "tok", "x", 0o600)
	for _, args := range [][]string{
		{"o/r", "fork", "GHSA-bad", "--base", srv.URL, "--token-file", tok},
		{"o/r", "edit", "GHSA-bad", "--patched", "1", "--base", srv.URL, "--token-file", tok},
		{"o/r", "fork", ghsa, "--base", srv.URL, "--token-file", filepath.Join(t.TempDir(), "absent")},
	} {
		if _, err := exec(t, args...); err == nil {
			t.Errorf("%v accepted", args)
		}
	}
	if len(*got) != 0 {
		t.Fatalf("requests sent: %v", *got)
	}
}

func TestForkRefusesAnAnswerThatIsNotJSON(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, `<html>`)
	}))
	defer srv.Close()
	if out, err := exec(t, "o/r", "fork", ghsa, "--base", srv.URL, "--token-file", file(t, "tok", "x", 0o600)); err == nil {
		t.Fatalf("accepted: %q", out)
	}
}

func TestEditRefusesAnAmbiguousAdvisoryBeforeWriting(t *testing.T) {
	s := newServer(t)
	s.two = true
	tok := file(t, "tok", "x", 0o600)
	if _, err := exec(t, "o/r", "edit", ghsa, "--patched", "0.3.5", "--base", s.URL, "--token-file", tok); err == nil || s.wrote() {
		t.Fatalf("err %v reqs %v", err, s.reqs)
	}
	if out, err := exec(t, "o/r", "edit", ghsa, "--patched", "0.3.5", "--package", "go:m", "--base", s.URL, "--token-file", tok); err != nil {
		t.Fatal(err, out)
	}
	if got := lastPatch(t, s); !strings.Contains(got, `"patched_versions":"1"`) || !strings.Contains(got, `"patched_versions":"0.3.5"`) {
		t.Errorf("the other vulnerability was not sent back as read: %s", got)
	}
}

func TestEditRefusesWhenAnotherVulnerabilityChanged(t *testing.T) {
	s := newServer(t)
	s.two, s.clobber = true, true
	_, err := exec(t, "o/r", "edit", ghsa, "--patched", "0.3.5", "--package", "go:m", "--base", s.URL, "--token-file", file(t, "tok", "x", 0o600))
	if err == nil || !strings.Contains(err.Error(), "not edited") {
		t.Fatalf("%v", err)
	}
}

func TestEditRefusesWhenTheReplyLosesAVulnerability(t *testing.T) {
	s := newServer(t)
	s.two, s.dropSecond = true, true
	_, err := exec(t, "o/r", "edit", ghsa, "--patched", "0.3.5", "--package", "go:m", "--base", s.URL, "--token-file", file(t, "tok", "x", 0o600))
	if err == nil || !strings.Contains(err.Error(), "number of vulnerabilities") {
		t.Fatalf("%v", err)
	}
}

func TestEditRefusesWhenTheReplyKeepsTheOldDescription(t *testing.T) {
	s := newServer(t)
	s.ignoreDesc = true
	_, err := exec(t, editArgs(t, s, "a new text\n", "--patched", "0.3.5")...)
	if err == nil || !strings.Contains(err.Error(), "description") {
		t.Fatalf("%v", err)
	}
}

func TestVersionsPayloadRefusesWhatIsNotAVulnerabilityList(t *testing.T) {
	for _, raw := range []string{`{}`, `[]`, `null`, `"x"`} {
		if _, _, err := versionsPayload(json.RawMessage(raw), opts{patched: "1"}); err == nil {
			t.Errorf("%s accepted", raw)
		}
	}
}

func TestForkWithAnExtraArgumentSendsNothing(t *testing.T) {
	s := newServer(t)
	if _, err := exec(t, append(forkArgs(t, s, ghsa), "extra")...); err == nil || len(s.reqs) != 0 {
		t.Fatalf("err %v reqs %v", err, s.reqs)
	}
}

func TestPatchVulnStrReadsNullAndAbsentAsEmpty(t *testing.T) {
	v := patchVuln{"a": json.RawMessage("null"), "b": json.RawMessage(`"x"`)}
	if v.str("a") != "" || v.str("b") != "x" || v.str("zz") != "" {
		t.Errorf("%q %q %q", v.str("a"), v.str("b"), v.str("zz"))
	}
}

func TestRefusalsSayWhichGuardFired(t *testing.T) {
	for raw, want := range map[string]string{`{}`: "vulnerabilities:", `[]`: "names no vulnerability", `null`: "names no vulnerability"} {
		_, _, err := versionsPayload(json.RawMessage(raw), opts{patched: "1"})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", raw, err, want)
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, `<html>`)
	}))
	defer srv.Close()
	_, err := exec(t, "o/r", "fork", ghsa, "--base", srv.URL, "--token-file", file(t, "tok", "x", 0o600))
	if err == nil || !strings.Contains(err.Error(), "fork:") || strings.Contains(err.Error(), "no full_name") {
		t.Errorf("%v", err)
	}
}
