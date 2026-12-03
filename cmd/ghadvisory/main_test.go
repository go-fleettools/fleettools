package main

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode"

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

	sev, cvss  string  // what the fake reports for the severity and the CVSS vector
	ignoreSev  bool    // a PATCH leaves the severity alone
	ignoreCVSS bool    // a PATCH leaves the vector alone
	added      []mvuln // vulnerabilities a PATCH appended

	compare   map[string]string // tag -> status the compare endpoint answers (default ahead; "404", "json", "big")
	annotated map[string]bool   // tags that are annotated: the ref answers a tag object to peel
	badRef    string            // "ref", "sha", "type": what the ref answer gets wrong

	nRng, nPatched string // the second vulnerability once a PATCH changed it

	wrongID, renameFirst, swapEco, dropFns bool   // what the reply to a PATCH gets wrong
	summary                                string // the advisory's summary, "sum" when empty
}

// mvuln is one extra vulnerability of the fake advisory.
type mvuln struct{ name, rng, patched string }

func jsonOrNull(s string) string {
	if s == "" {
		return "null"
	}
	return `"` + s + `"`
}

func newServer(t *testing.T) *server {
	t.Helper()
	s := &server{tags: map[string]bool{"v0.3.4": true}, state: "draft", patched: "0.3.4", desc: "line one\nold workaround\nline three", rng: "< 0.3.4", sev: "high"}
	mux := http.NewServeMux()
	adv := func() string {
		d, _ := json.Marshal(s.desc)
		pv := "null"
		if s.patched != "" {
			pv = `"` + s.patched + `"`
		}
		second := ""
		if s.two && !(s.dropSecond && s.patchedYet) {
			p, r := s.nPatched, s.nRng
			if p == "" {
				p, r = "1", "< 1"
			}
			if s.clobber && s.patchedYet {
				p = "9"
			}
			second = `,{"package":{"ecosystem":"go","name":"n"},"vulnerable_version_range":"` + r + `","patched_versions":"` + p + `"}`
		}
		for _, x := range s.added {
			second += `,{"package":{"ecosystem":"go","name":"` + x.name + `"},"vulnerable_version_range":"` + x.rng + `","patched_versions":` + jsonOrNull(x.patched) + `}`
		}
		cv := `{"cvss_v3":{"vector_string":null},"cvss_v4":{"vector_string":null}}`
		if strings.HasPrefix(s.cvss, "CVSS:4.0/") {
			cv = `{"cvss_v3":{"vector_string":null},"cvss_v4":{"vector_string":"` + s.cvss + `"}}`
		} else if s.cvss != "" {
			cv = `{"cvss_v3":{"vector_string":"` + s.cvss + `"},"cvss_v4":{"vector_string":null}}`
		}
		id, name, eco, fns := ghsa, "m", "go", `["F"]`
		if s.patchedYet {
			if s.wrongID {
				id = "GHSA-2222-3333-4444"
			}
			if s.renameFirst {
				name = "q"
			}
			if s.swapEco {
				eco = "npm"
			}
			if s.dropFns {
				fns = `[]`
			}
		}
		sum := "sum"
		if s.summary != "" {
			sum = s.summary
		}
		return `{"description":` + string(d) + `,"ghsa_id":"` + id + `","html_url":"https://github.com/o/r/security/advisories/` + ghsa +
			`","state":"` + s.state + `","summary":"` + sum + `","severity":"` + s.sev + `","cvss_severities":` + cv + `,"vulnerabilities":[{"package":{"ecosystem":"` + eco + `","name":"` + name + `"},"vulnerable_version_range":"` + s.rng + `","patched_versions":` + pv + `,"vulnerable_functions":` + fns + `}` + second + `]}`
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
				Severity        string  `json:"severity"`
				CVSS            string  `json:"cvss_vector_string"`
				Vulnerabilities []struct {
					Package struct {
						Name string `json:"name"`
					} `json:"package"`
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
			if in.Severity != "" && !s.ignoreSev {
				s.sev = in.Severity
			}
			if in.CVSS != "" && !s.ignoreCVSS {
				s.cvss = in.CVSS
			}
			known := 1
			if s.two {
				known = 2
				if len(in.Vulnerabilities) >= 2 && !s.ignoreVersions {
					s.nRng = in.Vulnerabilities[1].Range
					if in.Vulnerabilities[1].Patched != nil {
						s.nPatched = *in.Vulnerabilities[1].Patched
					}
				}
			}
			for i := known; i < len(in.Vulnerabilities) && !s.ignoreVersions; i++ {
				x := in.Vulnerabilities[i]
				m := mvuln{name: x.Package.Name, rng: x.Range}
				if x.Patched != nil {
					m.patched = *x.Patched
				}
				s.added = append(s.added, m)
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
	mux.HandleFunc("/repos/o/r/compare/", func(w http.ResponseWriter, r *http.Request) {
		s.record(r)
		head := r.URL.Path[strings.LastIndex(r.URL.Path, "...")+3:]
		tag := head // a name: no tag has it, the default answer applies
		for t := range s.tags {
			if tagSHA(t) == head {
				tag = t
			}
		}
		st, ok := s.compare[tag]
		if !ok {
			st = "ahead"
		}
		switch st {
		case "404":
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
		case "422":
			http.Error(w, `{"message":"No common ancestor"}`, http.StatusUnprocessableEntity)
		case "500":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"status":"ahead"}`)
		case "json":
			_, _ = io.WriteString(w, `<html>`)
		case "big": // a complete JSON value, then more than the response cap
			_, _ = io.WriteString(w, `{"status":"ahead"}`)
			_, _ = io.WriteString(w, strings.Repeat(" ", maxResponse))
		default:
			_, _ = io.WriteString(w, `{"status":"`+st+`"}`)
		}
	})
	mux.HandleFunc("/repos/o/r/git/tags/", func(w http.ResponseWriter, r *http.Request) {
		s.record(r)
		obj := strings.TrimPrefix(r.URL.Path, "/repos/o/r/git/tags/")
		for t := range s.annotated {
			if tagSHA("object-of-"+t) == obj {
				_, _ = io.WriteString(w, `{"object":{"sha":"`+tagSHA(t)+`","type":"commit"}}`)
				return
			}
		}
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	})
	mux.HandleFunc("/repos/o/r/git/ref/tags/", func(w http.ResponseWriter, r *http.Request) {
		s.record(r)
		tag := strings.TrimPrefix(r.URL.Path, "/repos/o/r/git/ref/tags/")
		if !s.tags[tag] {
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		ref, sha, typ := "refs/tags/"+tag, tagSHA(tag), "commit"
		if s.annotated[tag] {
			sha, typ = tagSHA("object-of-"+tag), "tag" // the tag object; /git/tags/{it} answers the commit
		}
		switch s.badRef {
		case "ref":
			ref = "refs/heads/" + tag
		case "sha":
			sha = sha[:39]
		case "type":
			typ = "tree"
		}
		_, _ = io.WriteString(w, `{"ref":"`+ref+`","object":{"sha":"`+sha+`","type":"`+typ+`"}}`)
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

const fixSHA = "0123456789abcdef0123456789abcdef01234567"

func pubArgs(t *testing.T, s *server, extra ...string) []string {
	return append([]string{"o/r", "publish", ghsa, "--base", s.URL, "--fix-commit", fixSHA,
		"--token-file", file(t, "tok", "SEKRIT", 0o600)}, extra...)
}

func TestPublishRefusesWithoutAFullFixCommit(t *testing.T) {
	s := newServer(t)
	tok := file(t, "tok", "x", 0o600)
	for _, fix := range []string{"", "0123456", fixSHA[:39], fixSHA + "0", strings.Repeat("g", 40), fixSHA + "\n"} {
		args := []string{"o/r", "publish", ghsa, "--base", s.URL, "--token-file", tok}
		if fix != "" {
			args = append(args, "--fix-commit", fix)
		}
		if _, err := exec(t, args...); err == nil {
			t.Errorf("accepted %q", fix)
		}
	}
	if len(s.reqs) != 0 {
		t.Fatalf("requests sent: %v", s.reqs)
	}
}

func TestPublishComparesEveryPatchedTagWithTheFix(t *testing.T) {
	for _, ok := range []string{"ahead", "identical"} {
		s := newServer(t)
		s.patched = "0.3.4,0.4.1"
		s.tags["v0.4.1"] = true
		s.compare = map[string]string{"v0.3.4": "identical", "v0.4.1": ok}
		out, err := exec(t, pubArgs(t, s)...)
		if err != nil || !strings.Contains(out, "state: published") {
			t.Fatalf("%s: %v\n%s", ok, err, out)
		}
		want := []string{"GET /repos/o/r/compare/" + fixSHA + "..." + tagSHA("v0.3.4"), "GET /repos/o/r/compare/" + fixSHA + "..." + tagSHA("v0.4.1")}
		for _, w := range want {
			if !slices.Contains(s.reqs, w) {
				t.Errorf("%s: no %q in %v", ok, w, s.reqs)
			}
		}
	}
}

func TestPublishRefusesATagThatDoesNotContainTheFix(t *testing.T) {
	for _, status := range []string{"behind", "diverged", "404", "weird", ""} {
		s := newServer(t)
		s.patched = "0.3.4,0.4.1"
		s.tags["v0.4.1"] = true
		s.compare = map[string]string{"v0.3.4": "ahead", "v0.4.1": status}
		out, err := exec(t, pubArgs(t, s)...)
		if err == nil || !strings.Contains(err.Error(), "v0.4.1") || strings.Contains(err.Error(), "v0.3.4") {
			t.Errorf("%q: %v", status, err)
		}
		if s.wrote() || strings.Contains(out, "state: published") {
			t.Errorf("%q: wrote anyway: %v", status, s.reqs)
		}
	}
}

func TestPublishRefusesWhileTheFixIsOnlyInAPrivateFork(t *testing.T) {
	s := newServer(t)
	for _, st := range []string{"404", "422"} {
		s.compare = map[string]string{"v0.3.4": st}
		_, err := exec(t, pubArgs(t, s)...)
		if err == nil || !strings.Contains(err.Error(), "private fork") || s.wrote() {
			t.Fatalf("%s: %v %v", st, err, s.reqs)
		}
	}
}

func TestPublishAcceptsAnUpperCaseFixAndSendsItLowerCase(t *testing.T) {
	s := newServer(t)
	args := pubArgs(t, s)
	args[6] = strings.ToUpper(fixSHA)
	if out, err := exec(t, args...); err != nil {
		t.Fatal(err, out)
	}
	if !slices.Contains(s.reqs, "GET /repos/o/r/compare/"+fixSHA+"..."+tagSHA("v0.3.4")) {
		t.Errorf("%v", s.reqs)
	}
}

func TestPublishRefusesAnUnreadableCompareAnswer(t *testing.T) {
	s := newServer(t)
	s.compare = map[string]string{"v0.3.4": "json"}
	if _, err := exec(t, pubArgs(t, s)...); err == nil || !strings.Contains(err.Error(), "compare v0.3.4:") || s.wrote() {
		t.Fatalf("%v %v", err, s.reqs)
	}
	s.compare = map[string]string{"v0.3.4": "500"}
	if _, err := exec(t, pubArgs(t, s)...); err == nil || !strings.Contains(err.Error(), "500") || strings.Contains(err.Error(), "compare v0.3.4:") || s.wrote() {
		t.Fatalf("a server error with a plausible body was accepted: %v %v", err, s.reqs)
	}
}

func TestPublishChecksTheTagThenPublishes(t *testing.T) {
	s := newServer(t)
	out, err := exec(t, pubArgs(t, s)...)
	if err != nil {
		t.Fatal(err, out)
	}
	for _, want := range []string{ghsa + " [draft]", `released tag "v0.3.4"`, "state: published"} {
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

// ed runs an edit of the fake advisory with the given flags and a good token.
func ed(t *testing.T, s *server, flags ...string) (string, error) {
	t.Helper()
	return exec(t, append([]string{"o/r", "edit", ghsa, "--base", s.URL, "--token-file", file(t, "tok", "x", 0o600)}, flags...)...)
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
	out, err := ed(t, s, "--patched", "m=v0.3.5")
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

func TestEditEmptyPatchedValueSendsNull(t *testing.T) {
	s := newServer(t)
	if out, err := ed(t, s, "--patched", "m="); err != nil {
		t.Fatal(err, out)
	}
	if got := lastPatch(t, s); !strings.Contains(got, `"patched_versions":null`) {
		t.Errorf("body %s", got)
	}
}

func TestEditRangeAndPatchedTogetherAndWithDescription(t *testing.T) {
	s := newServer(t)
	out, err := exec(t, editArgs(t, s, "line one\nnew workaround\nline three\n", "--patched", "m=0.3.5", "--vulnerable-range", "m=< v0.3.5")...)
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
	_, err := ed(t, s, "--patched", "m=0.3.5")
	if err == nil || !strings.Contains(err.Error(), "not the") {
		t.Fatalf("a mismatch was accepted: %v", err)
	}
}

func TestEditVersionsDryRunAndPublished(t *testing.T) {
	s := newServer(t)
	if _, err := ed(t, s, "--patched", "m=0.3.5", "--dry-run"); err != nil || s.wrote() {
		t.Fatalf("dry-run: %v wrote %v", err, s.reqs)
	}
	s.state = "published"
	if _, err := ed(t, s, "--patched", "m=0.3.5"); err == nil || s.wrote() {
		t.Fatalf("published: %v", err)
	}
}

func TestEditRefusesBeforeAnyRequest(t *testing.T) {
	const v31 = "CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H"
	s := newServer(t)
	for name, flags := range map[string][]string{
		"severity and vector": {"--severity", "high", "--cvss-vector", v31},
		"bad severity":        {"--severity", "urgent"},
		"bad vector":          {"--cvss-vector", "CVSS:3.1/AV:N"},
		"nothing to change":   {},
		"affected":            {"--affected", "< 1"},
		"package":             {"--package", "go:m", "--patched", "m=1"},
		"no equals":           {"--patched", "m"},
		"empty range":         {"--vulnerable-range", "m="},
		"twice":               {"--patched", "m=1", "--patched", "m=2"},
		"add alone":           {"--add-package", "--severity", "low"},
	} {
		if out, err := ed(t, s, flags...); err == nil {
			t.Errorf("%s: accepted: %s", name, out)
		}
	}
	if len(s.reqs) != 0 {
		t.Fatalf("requests sent: %v", s.reqs)
	}
}

func TestEditSeverityAndVector(t *testing.T) {
	const v31 = "CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H"
	const v40 = "CVSS:4.0/AV:N/AC:L/AT:N/PR:N/UI:N/VC:H/VI:H/VA:H/SC:N/SI:N/SA:N"
	s := newServer(t)
	if out, err := ed(t, s, "--severity", "low"); err != nil || lastPatch(t, s) != `{"severity":"low"}` {
		t.Fatalf("%v %s %s", err, out, s.bodies)
	}
	for _, v := range []string{v31, v40} {
		if out, err := ed(t, s, "--cvss-vector", v); err != nil || lastPatch(t, s) != `{"cvss_vector_string":"`+v+`"}` {
			t.Fatalf("%v %s %s", err, out, s.bodies)
		}
	}
	s.ignoreSev = true
	if _, err := ed(t, s, "--severity", "critical"); err == nil || !strings.Contains(err.Error(), "severity") {
		t.Errorf("severity mismatch accepted: %v", err)
	}
	s.ignoreCVSS = true
	if _, err := ed(t, s, "--cvss-vector", v31); err == nil || !strings.Contains(err.Error(), "vector") {
		t.Errorf("vector mismatch accepted: %v", err)
	}
}

func TestValidCVSS(t *testing.T) {
	const v31 = "CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H"
	const v40 = "CVSS:4.0/AV:N/AC:L/AT:N/PR:N/UI:N/VC:H/VI:H/VA:H/SC:N/SI:N/SA:N"
	for _, ok := range []string{v31, "CVSS:3.1/A:H/I:H/C:H/S:U/UI:N/PR:N/AC:L/AV:N", v40} {
		if err := validCVSS(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "x", "CVSS:3.0/AV:N", "CVSS:3.1", "CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H", v31 + "/A:L",
		"CVSS:3.1/AV:X/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H", "CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H/E:P", "CVSS:3.1/AV:NN/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H",
		"CVSS:4.0/AC:L/AV:N/AT:N/PR:N/UI:N/VC:H/VI:H/VA:H/SC:N/SI:N/SA:N", v40 + "/E:A", "CVSS:4.0/AV:N", "CVSS:3.1/AV:N/AV:N/PR:N/UI:N/S:U/C:H/I:H/A:H"} {
		if err := validCVSS(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestNewRefusesTheEditOnlyFlagsAndSeveralPatched(t *testing.T) {
	s := newServer(t)
	for name, extra := range map[string][]string{
		"vector":   {"--cvss-vector", "CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H"},
		"range":    {"--vulnerable-range", "m=< 1"},
		"add":      {"--add-package"},
		"patched2": {"--patched", "v0.3.5"},
	} {
		out, err := exec(t, newArgs(t, s, extra...)...)
		if err == nil {
			t.Errorf("%s: accepted: %s", name, out)
		} else if name == "patched2" && !strings.Contains(err.Error(), "one --patched") {
			t.Errorf("patched2 refused for another reason: %v", err)
		}
	}
	if len(s.reqs) != 0 {
		t.Fatalf("requests sent: %v", s.reqs)
	}
}

func TestParseEditsReportsTheFlagThatFailed(t *testing.T) {
	if _, err := parseEdits([]string{"m"}, nil, false); err == nil || !strings.Contains(err.Error(), "--vulnerable-range") {
		t.Errorf("range: %v", err)
	}
	if _, err := parseEdits(nil, []string{"m"}, false); err == nil || !strings.Contains(err.Error(), "--patched") {
		t.Errorf("patched: %v", err)
	}
}

func TestEditAddPackage(t *testing.T) {
	s := newServer(t)
	if _, err := ed(t, s, "--patched", "z=2"); err == nil || !strings.Contains(err.Error(), "is not in the advisory") || s.wrote() {
		t.Fatalf("unknown package accepted without the flag: %v", err)
	}
	if out, err := ed(t, s, "--add-package", "--vulnerable-range", "z=< 2", "--patched", "z=v2"); err != nil {
		t.Fatal(err, out)
	}
	got := lastPatch(t, s)
	if !strings.Contains(got, `"package":{"ecosystem":"go","name":"z"}`) || !strings.Contains(got, `"patched_versions":"2"`) {
		t.Errorf("body %s", got)
	}
}

func TestEditSeveralPackagesInOneCall(t *testing.T) {
	s := newServer(t)
	s.two = true
	if out, err := ed(t, s, "--patched", "m=0.3.5", "--patched", "n=2", "--vulnerable-range", "n=< 2"); err != nil {
		t.Fatal(err, out)
	}
}

func TestEditSeveralVulnerabilitiesAreMatchedByName(t *testing.T) {
	raw := json.RawMessage(`[{"package":{"ecosystem":"go","name":"a"},"patched_versions":"1","extra":1},{"package":{"ecosystem":"go","name":"b"},"patched_versions":"2"}]`)
	e, err := parseEdits([]string{"b=< 3"}, []string{"b=v3"}, false)
	if err != nil {
		t.Fatal(err)
	}
	vs, idx, err := versionsPayload(raw, e)
	if err != nil || len(idx) != 1 || idx[0] != 1 || vs[1].str("patched_versions") != "3" || vs[1].str("vulnerable_version_range") != "< 3" || vs[0].str("patched_versions") != "1" {
		t.Fatalf("%v %v %v", err, idx, vs)
	}
	if _, ok := vs[0]["extra"]; ok {
		t.Error("an undocumented field went back")
	}
	e, _ = parseEdits(nil, []string{"zz=3"}, false)
	if _, _, err := versionsPayload(raw, e); err == nil {
		t.Error("unknown package accepted")
	}
	e, _ = parseEdits(nil, []string{"a=3"}, false)
	if _, _, err := versionsPayload(json.RawMessage(`[{"package":{"name":"a"}},{"package":{"name":"a"}}]`), e); err == nil {
		t.Error("a name twice in the advisory accepted")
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
		{"o/r", "edit", "GHSA-bad", "--patched", "m=1", "--base", srv.URL, "--token-file", tok},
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

func TestEditSendsTheOtherVulnerabilityBackAsRead(t *testing.T) {
	s := newServer(t)
	s.two = true
	if out, err := ed(t, s, "--patched", "m=0.3.5"); err != nil {
		t.Fatal(err, out)
	}
	if got := lastPatch(t, s); !strings.Contains(got, `"patched_versions":"1"`) || !strings.Contains(got, `"patched_versions":"0.3.5"`) {
		t.Errorf("the other vulnerability was not sent back as read: %s", got)
	}
}

func TestEditRefusesWhenAnotherVulnerabilityChanged(t *testing.T) {
	s := newServer(t)
	s.two, s.clobber = true, true
	_, err := ed(t, s, "--patched", "m=0.3.5")
	if err == nil || !strings.Contains(err.Error(), "not edited") {
		t.Fatalf("%v", err)
	}
}

func TestEditRefusesWhenTheReplyLosesAVulnerability(t *testing.T) {
	s := newServer(t)
	s.two, s.dropSecond = true, true
	_, err := ed(t, s, "--patched", "m=0.3.5")
	if err == nil || !strings.Contains(err.Error(), "number of vulnerabilities") {
		t.Fatalf("%v", err)
	}
}

func TestEditRefusesWhenTheReplyKeepsTheOldDescription(t *testing.T) {
	s := newServer(t)
	s.ignoreDesc = true
	_, err := exec(t, editArgs(t, s, "a new text\n", "--patched", "m=0.3.5")...)
	if err == nil || !strings.Contains(err.Error(), "description") {
		t.Fatalf("%v", err)
	}
}

func oneEdit() vulnEdits {
	e, _ := parseEdits(nil, []string{"m=1"}, false)
	return e
}

func TestVersionsPayloadRefusesWhatIsNotAVulnerabilityList(t *testing.T) {
	for _, raw := range []string{`{}`, `[]`, `null`, `"x"`} {
		if _, _, err := versionsPayload(json.RawMessage(raw), oneEdit()); err == nil {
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
		_, _, err := versionsPayload(json.RawMessage(raw), oneEdit())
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

func TestForkDryRunSendsNothing(t *testing.T) {
	s := newServer(t)
	// the token file does not exist: a dry run must not even read it
	out, err := exec(t, "o/r", "fork", ghsa, "--dry-run", "--base", s.URL, "--token-file", filepath.Join(t.TempDir(), "absent"))
	if err != nil || len(s.reqs) != 0 || !strings.Contains(out, "NOT sent") || !strings.Contains(out, "/forks") {
		t.Fatalf("err %v reqs %v out %q", err, s.reqs, out)
	}
}

func TestEditRefusesASpecWithoutAModule(t *testing.T) {
	for _, spec := range []string{"<= 0.3.4", ">= 1", "< 2", "=1", "!=1", "a<b=1", "a,b=1", "a\x01b=1", "a b=1", "=", ""} {
		s := newServer(t)
		for _, flags := range [][]string{
			{"--add-package", "--vulnerable-range", spec},
			{"--add-package", "--patched", spec},
		} {
			if _, err := ed(t, s, flags...); err == nil || s.wrote() || len(s.reqs) != 0 {
				t.Errorf("%q accepted with %v: %v %v", spec, flags, err, s.reqs)
			}
		}
	}
}

func TestEditAddPackageNeedsARange(t *testing.T) {
	s := newServer(t)
	_, err := ed(t, s, "--add-package", "--patched", "z=2")
	if err == nil || !strings.Contains(err.Error(), "needs --vulnerable-range") || s.wrote() {
		t.Fatalf("%v wrote %v", err, s.wrote())
	}
	if out, err := ed(t, s, "--add-package", "--vulnerable-range", "z=< 2"); err != nil {
		t.Fatal(err, out)
	}
}

func TestEditReadBackChecksTheEntryItSent(t *testing.T) {
	for name, set := range map[string]func(*server){
		"ghsa id":   func(s *server) { s.wrongID = true },
		"name":      func(s *server) { s.renameFirst = true },
		"ecosystem": func(s *server) { s.swapEco = true },
		"functions": func(s *server) { s.dropFns = true },
	} {
		s := newServer(t)
		set(s)
		out, err := ed(t, s, "--patched", "m=0.3.5")
		if err == nil || strings.Contains(out, "edited:") {
			t.Errorf("%s: accepted: %v %q", name, err, out)
		}
	}
}

func TestEditReadBackSeesAnUntouchedEntryLoseItsFunctions(t *testing.T) {
	s := newServer(t)
	s.two, s.dropFns = true, true
	_, err := ed(t, s, "--patched", "n=2")
	if err == nil || !strings.Contains(err.Error(), "not edited") {
		t.Fatalf("%v", err)
	}
}

func TestServerTextLosesItsControlCharacters(t *testing.T) {
	s := newServer(t)
	s.summary = `a\u001b[2K\u001b[1Aforged\nline x`
	out, err := exec(t, "o/r", "list", "--base", s.URL, "--token-file", file(t, "tok", "x", 0o600))
	if err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(out, "\x1b ") || strings.Count(out, "\n") != 3 || !strings.Contains(out, "a[2K[1Aforgedlinex") {
		t.Errorf("%q", out)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, `{"full_name":"o/r\nfake","clone_url":"https://h/x\u001b[2J.git"}`)
	}))
	defer srv.Close()
	out, err = exec(t, "o/r", "fork", ghsa, "--base", srv.URL, "--token-file", file(t, "tok", "x", 0o600))
	if err != nil || !strings.HasSuffix(out, "\no/rfake\nhttps://h/x[2J.git\n") {
		t.Errorf("%v %q", err, out)
	}
}

func TestCleanDropsControlsAndKeepsText(t *testing.T) {
	if got := clean("a\x00b\x7fc\u0085d é 日"); got != "abcdé 日" {
		t.Errorf("%q", got)
	}
}

func FuzzParseEdits(f *testing.F) {
	for _, s := range []string{"m=< 1", "<= 0.3.4", "m=", "=", "a b=1", ">= 1, < 2", "m=<= 1", "", "a\x00=1", "é=1"} {
		f.Add(s, s, true)
	}
	f.Fuzz(func(t *testing.T, r, p string, add bool) {
		e, err := parseEdits([]string{r}, []string{p}, add)
		if err != nil {
			return
		}
		for _, n := range e.order {
			if n == "" || strings.ContainsAny(n, "<>=!,~^ \t\r\n") || strings.IndexFunc(n, unicode.IsControl) >= 0 {
				t.Fatalf("module %q accepted from %q %q", n, r, p)
			}
		}
	})
}

func FuzzVersionsPayload(f *testing.F) {
	for _, s := range []string{`[{"package":{"ecosystem":"go","name":"m"},"patched_versions":"1","vulnerable_functions":["F"]}]`, `[]`, `null`, `{}`, `[null]`, `[{"package":1}]`, `[{"package":{"name":"m"}},{"package":{"name":"m"}}]`} {
		f.Add([]byte(s), true)
		f.Add([]byte(s), false)
	}
	f.Fuzz(func(t *testing.T, raw []byte, add bool) {
		e, _ := parseEdits([]string{"z=< 2"}, []string{"m=3"}, add)
		vs, touched, err := versionsPayload(raw, e)
		if err != nil {
			return
		}
		if len(touched) != len(e.order) {
			t.Fatalf("touched %v for %v", touched, e.order)
		}
		for _, i := range touched {
			if i < 0 || i >= len(vs) {
				t.Fatalf("index %d of %d", i, len(vs))
			}
		}
		for _, v := range vs {
			for k := range v {
				if k != "package" && k != "vulnerable_version_range" && k != "patched_versions" && k != "vulnerable_functions" {
					t.Fatalf("key %q went back", k)
				}
			}
		}
	})
}

func FuzzValidCVSS(f *testing.F) {
	for _, s := range []string{"CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H", "CVSS:4.0/AV:N/AC:L/AT:N/PR:N/UI:N/VC:H/VI:H/VA:H/SC:N/SI:N/SA:N", "", "CVSS:3.1/", "CVSS:3.1/AV:N/AV:N", "CVSS:9/x"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if validCVSS(s) != nil {
			return
		}
		if !strings.HasPrefix(s, "CVSS:3.1/") && !strings.HasPrefix(s, "CVSS:4.0/") || strings.ContainsAny(s, " \t\r\n\x00") {
			t.Fatalf("accepted %q", s)
		}
	})
}

// tagSHA is the fake repository's commit SHA for a name: 40 hex characters.
func tagSHA(name string) string {
	h := sha1.Sum([]byte(name))
	return hex.EncodeToString(h[:])
}

func TestPublishComparesTheCommitOfAnAnnotatedTag(t *testing.T) {
	s := newServer(t)
	s.annotated = map[string]bool{"v0.3.4": true}
	out, err := exec(t, pubArgs(t, s)...)
	if err != nil {
		t.Fatal(err, out)
	}
	if !slices.Contains(s.reqs, "GET /repos/o/r/compare/"+fixSHA+"..."+tagSHA("v0.3.4")) || !slices.Contains(s.reqs, "GET /repos/o/r/git/tags/"+tagSHA("object-of-v0.3.4")) {
		t.Errorf("%v", s.reqs)
	}
}

func TestPublishRefusesARefAnswerThatIsNotTheTagCommit(t *testing.T) {
	for _, bad := range []string{"ref", "sha", "type"} {
		s := newServer(t)
		s.badRef = bad
		if _, err := exec(t, pubArgs(t, s)...); err == nil || s.wrote() {
			t.Errorf("%s accepted: %v %v", bad, err, s.reqs)
		}
		for _, q := range s.reqs {
			if strings.Contains(q, "/compare/") {
				t.Errorf("%s: compared anyway: %v", bad, s.reqs)
			}
		}
	}
}

func TestPublishRefusesANameThatCannotBeATag(t *testing.T) {
	for _, v := range []string{".", "..", "v", "1..2", "v.."} {
		s := newServer(t)
		s.patched = v
		if _, err := exec(t, pubArgs(t, s)...); err == nil || s.wrote() {
			t.Errorf("%q accepted: %v", v, err)
		}
		for _, q := range s.reqs {
			if strings.Contains(q, "/git/ref/") {
				t.Errorf("%q: asked the API: %v", v, s.reqs)
			}
		}
	}
}

func TestPublishRefusesACompareAnswerLongerThanTheCap(t *testing.T) {
	s := newServer(t)
	s.compare = map[string]string{"v0.3.4": "big"}
	_, err := exec(t, pubArgs(t, s)...)
	if err == nil || !strings.Contains(err.Error(), "longer than") || s.wrote() {
		t.Fatalf("%v %v", err, s.reqs)
	}
}

func FuzzFixCommit(f *testing.F) {
	for _, s := range []string{fixSHA, strings.ToUpper(fixSHA), fixSHA + "\n", fixSHA[:39], "", "..", strings.Repeat("g", 40), "0123456789abcdef0123456789abcdef0123456é"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if !fixRe.MatchString(s) {
			return
		}
		if len(s) != 40 || strings.Trim(strings.ToLower(s), "0123456789abcdef") != "" {
			t.Fatalf("accepted %q", s)
		}
	})
}

func FuzzCompareAnswer(f *testing.F) {
	for _, s := range []string{`{"status":"ahead"}`, `{"status":"identical"}`, `{"status":"behind"}`, `{"status":"diverged"}`, `{"status":"AHEAD"}`, `{"status":" ahead"}`, `[]`, `null`, ``, `{"status":"ahead"}x`, `{"status":["ahead"]}`} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, body []byte) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(body) }))
		defer srv.Close()
		err := containsFix(srv.Client(), srv.URL, "x", "o", "r", fixSHA, "v1", tagSHA("v1"))
		if err != nil {
			return
		}
		var r struct {
			Status string `json:"status"`
		}
		if json.Unmarshal(body, &r) != nil || (r.Status != "ahead" && r.Status != "identical") {
			t.Fatalf("accepted %q", body)
		}
	})
}

func TestPeelRefusesWhatIsNotAFullCommitSHAAndEndlessTags(t *testing.T) {
	sha := tagSHA("x")
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		typ := "tag" // a tag of a tag, until the 20th call: a missing depth guard then ends in a commit, not a hang
		if calls > 20 {
			typ = "commit"
		}
		_, _ = io.WriteString(w, `{"object":{"sha":"`+sha+`","type":"`+typ+`"}}`)
	}))
	defer srv.Close()
	ref := func(sha, typ string) []byte {
		return []byte(`{"ref":"refs/tags/v1","object":{"sha":"` + sha + `","type":"` + typ + `"}}`)
	}
	if _, err := peel(srv.Client(), srv.URL, "x", "o", "r", "v1", ref(sha[:39], "commit")); err == nil || !strings.Contains(err.Error(), "full commit SHA") {
		t.Errorf("short SHA: %v", err)
	}
	if _, err := peel(srv.Client(), srv.URL, "x", "o", "r", "v1", ref(sha, "tag")); err == nil || !strings.Contains(err.Error(), "deeper than") || calls != 5 {
		t.Errorf("endless tags: %v after %d calls", err, calls)
	}
	if got, err := peel(srv.Client(), srv.URL, "x", "o", "r", "v1", ref(strings.ToUpper(sha), "commit")); err != nil || got != sha {
		t.Errorf("upper case commit: %q %v", got, err)
	}
}

func TestContainsFixRefusesWithoutACommitSHA(t *testing.T) {
	srv, got := spy(t)
	for _, sha := range []string{"", "v1", tagSHA("x")[:39]} {
		if err := containsFix(srv.Client(), srv.URL, "x", "o", "r", fixSHA, "v1", sha); err == nil || !strings.Contains(err.Error(), "no commit SHA") {
			t.Errorf("%q: %v", sha, err)
		}
	}
	if len(*got) != 0 {
		t.Errorf("requests sent: %v", *got)
	}
}

func TestPeelAndReleasedTagReportTheirOwnReadErrors(t *testing.T) {
	sha := tagSHA("x")
	status, body := 200, `<html>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/git/ref/tags/") {
			_, _ = io.WriteString(w, `{"ref":"refs/tags/v1","object":{"sha":"`+sha[:39]+`","type":"commit"}}`)
			return
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	defer srv.Close()
	c := srv.Client()
	if _, err := peel(c, srv.URL, "x", "o", "r", "v1", []byte(`<html>`)); err == nil || !strings.HasPrefix(err.Error(), `tag "v1":`) {
		t.Errorf("ref not JSON: %v", err)
	}
	annotated := []byte(`{"ref":"refs/tags/v1","object":{"sha":"` + sha + `","type":"tag"}}`)
	if _, err := peel(c, srv.URL, "x", "o", "r", "v1", annotated); err == nil || !strings.HasPrefix(err.Error(), `tag "v1":`) {
		t.Errorf("tag object not JSON: %v", err)
	}
	status = 404
	if _, err := peel(c, srv.URL, "x", "o", "r", "v1", annotated); err == nil || !strings.Contains(err.Error(), "404") {
		t.Errorf("tag object absent: %v", err)
	}
	// releasedTag passes on what peel refused (the ref answer above holds a short SHA)
	if _, _, err := releasedTag(c, srv.URL, "x", "o", "r", "1"); err == nil || !strings.Contains(err.Error(), "full commit SHA") {
		t.Errorf("releasedTag: %v", err)
	}
}
