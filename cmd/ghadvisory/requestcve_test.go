package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

// cveServer is a fake of the three endpoints request-cve touches.
type cveServer struct {
	*httptest.Server
	reqs []string

	private    bool   // GET repo says private
	visibility string // GET repo "visibility", when set
	state      string // advisory state, "draft" when empty
	cve        string // cve_id before the request
	cveAfter   string // cve_id the advisory shows after the POST
	noVulns    bool
	postStatus int  // 202 when 0
	getStatus  int  // status of the advisory GET before the POST; 200 when 0
	repoStatus int  // status of the repo GET; 200 when 0
	readBack   int  // status of the advisory GET after the POST; 200 when 0
	wrongID    bool // the advisory reply names another GHSA
	posted     bool
}

func newCVEServer(t *testing.T) *cveServer {
	s := &cveServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.reqs = append(s.reqs, r.Method+" "+r.URL.Path)
		adv := "/repos/o/r/security-advisories/" + ghsa
		switch {
		case r.Method == "GET" && r.URL.Path == "/repos/o/r":
			if s.repoStatus != 0 {
				w.WriteHeader(s.repoStatus)
				return
			}
			vis := ""
			if s.visibility != "" {
				vis = fmt.Sprintf(`,"visibility":%q`, s.visibility)
			}
			fmt.Fprintf(w, `{"private":%v%s}`, s.private, vis)
		case r.Method == "GET" && r.URL.Path == adv:
			st := s.getStatus
			if s.posted {
				st = s.readBack
			}
			if st != 0 {
				w.WriteHeader(st)
				return
			}
			state := s.state
			if state == "" {
				state = "draft"
			}
			cve := s.cve
			if s.posted {
				cve = s.cveAfter
			}
			id := ghsa
			if s.wrongID {
				id = "GHSA-aaaa-aaaa-aaaa"
			}
			vulns := `[{"package":{"ecosystem":"go","name":"m"},"vulnerable_version_range":"< 1","patched_versions":"1"}]`
			if s.noVulns {
				vulns = `[]`
			}
			cv := "null"
			if cve != "" {
				cv = fmt.Sprintf("%q", cve)
			}
			fmt.Fprintf(w, `{"ghsa_id":%q,"state":%q,"summary":"sum","severity":"high","cve_id":%s,"html_url":"https://x/y","vulnerabilities":%s}`, id, state, cv, vulns)
		case r.Method == "POST" && r.URL.Path == adv+"/cve":
			s.posted = true
			if s.postStatus != 0 {
				w.WriteHeader(s.postStatus)
				fmt.Fprint(w, `{"message":"nope"}`)
				return
			}
			w.WriteHeader(202)
			fmt.Fprint(w, `{}`)
		default:
			w.WriteHeader(500)
		}
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *cveServer) wrote() bool {
	for _, r := range s.reqs {
		if strings.HasPrefix(r, "POST ") {
			return true
		}
	}
	return false
}

func cveArgs(t *testing.T, s *cveServer, extra ...string) []string {
	return append([]string{"o/r", "request-cve", ghsa, "--base", s.URL, "--token-file", file(t, "tok", "SEKRIT", 0o600)}, extra...)
}

func TestRequestCVEReportsAcceptedWithoutClaimingAnID(t *testing.T) {
	s := newCVEServer(t)
	out, err := exec(t, cveArgs(t, s)...)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "request accepted (202)") || !strings.Contains(out, "no CVE id yet") || strings.Contains(out, "now shows") {
		t.Errorf("out %q", out)
	}
	want := []string{"GET /repos/o/r", "GET /repos/o/r/security-advisories/" + ghsa, "POST /repos/o/r/security-advisories/" + ghsa + "/cve", "GET /repos/o/r/security-advisories/" + ghsa}
	if strings.Join(s.reqs, "|") != strings.Join(want, "|") {
		t.Errorf("requests %v", s.reqs)
	}
}

func TestRequestCVEReportsAnIDOnlyWhenTheAdvisoryShowsOne(t *testing.T) {
	s := newCVEServer(t)
	s.cveAfter = "CVE-2026-12345"
	out, err := exec(t, cveArgs(t, s)...)
	if err != nil || !strings.Contains(out, "now shows the CVE id CVE-2026-12345") {
		t.Fatalf("%q %v", out, err)
	}
}

func TestRequestCVEFailsLoudlyWhenTheReadBackFails(t *testing.T) {
	s := newCVEServer(t)
	s.readBack = 500
	_, err := exec(t, cveArgs(t, s)...)
	if err == nil || !strings.Contains(err.Error(), "request was accepted (202) but") {
		t.Fatalf("%v", err)
	}
}

func TestRequestCVERefusals(t *testing.T) {
	for name, c := range map[string]struct {
		set  func(*cveServer)
		want string
	}{
		"already has a CVE":   {func(s *cveServer) { s.cve = "CVE-2026-1111" }, "already has the CVE id CVE-2026-1111"},
		"private":             {func(s *cveServer) { s.private = true }, "not public"},
		"internal":            {func(s *cveServer) { s.visibility = "internal" }, "not public"},
		"published":           {func(s *cveServer) { s.state = "published" }, "is published"},
		"closed":              {func(s *cveServer) { s.state = "closed" }, "is closed"},
		"triage":              {func(s *cveServer) { s.state = "triage" }, "is triage"},
		"no affected version": {func(s *cveServer) { s.noVulns = true }, "no affected version"},
		"wrong advisory":      {func(s *cveServer) { s.wrongID = true }, "asked for"},
	} {
		s := newCVEServer(t)
		c.set(s)
		_, err := exec(t, cveArgs(t, s)...)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
		if exitCode(err) != -1 && exitCode(err) != 2 {
			t.Errorf("%s: exit %d", name, exitCode(err))
		}
		if s.wrote() {
			t.Errorf("%s: a POST was sent: %v", name, s.reqs)
		}
	}
}

func TestRequestCVEStatusesMapToExitCodes(t *testing.T) {
	for _, c := range []struct {
		name string
		set  func(*cveServer)
		code int
		want string
	}{
		{"POST 403", func(s *cveServer) { s.postStatus = 403 }, 4, "repository_advisories:write"},
		{"POST 401", func(s *cveServer) { s.postStatus = 401 }, 4, "repository_advisories:write"},
		{"POST 404", func(s *cveServer) { s.postStatus = 404 }, 3, "absent"},
		{"POST 422", func(s *cveServer) { s.postStatus = 422 }, 2, "422"},
		{"POST 400", func(s *cveServer) { s.postStatus = 400 }, 2, "400"},
		{"advisory GET 404", func(s *cveServer) { s.getStatus = 404 }, 3, "absent"},
		{"advisory GET 403", func(s *cveServer) { s.getStatus = 403 }, 4, "not allowed"},
		{"repo GET 404", func(s *cveServer) { s.repoStatus = 404 }, 3, "absent"},
		{"repo GET 403", func(s *cveServer) { s.repoStatus = 403 }, 4, "not allowed"},
	} {
		s := newCVEServer(t)
		c.set(s)
		_, err := exec(t, cveArgs(t, s)...)
		if err == nil || !strings.Contains(err.Error(), c.want) || (exitCode(err) != c.code && !(c.code == 2 && exitCode(err) == -1)) {
			t.Errorf("%s: err %v code %d", c.name, err, exitCode(err))
		}
		if strings.HasPrefix(c.name, "advisory") || strings.HasPrefix(c.name, "repo") {
			if s.wrote() {
				t.Errorf("%s: a POST was sent", c.name)
			}
		}
	}
}

func TestRequestCVERefusesAnUnexpected2xx(t *testing.T) {
	for _, st := range []int{200, 201, 204} {
		s := newCVEServer(t)
		s.postStatus = st
		out, err := exec(t, cveArgs(t, s)...)
		if err == nil || !strings.Contains(err.Error(), "not the documented 202") {
			t.Errorf("%d: %v", st, err)
		}
		if strings.Contains(out, "request accepted") {
			t.Errorf("%d: claimed acceptance: %q", st, out)
		}
	}
}

func TestRequestCVEDryRunSendsNoPost(t *testing.T) {
	s := newCVEServer(t)
	out, err := exec(t, cveArgs(t, s, "--dry-run")...)
	if err != nil || s.wrote() || !strings.Contains(out, "NOT sent") || !strings.Contains(out, "/cve") {
		t.Fatalf("err %v reqs %v out %q", err, s.reqs, out)
	}
	if !strings.Contains(out, ghsa+" [draft]") {
		t.Errorf("advisory not printed first: %q", out)
	}
}

func TestRequestCVEDryRunStillRefuses(t *testing.T) {
	s := newCVEServer(t)
	s.cve = "CVE-2026-1"
	if _, err := exec(t, cveArgs(t, s, "--dry-run")...); err == nil || s.wrote() {
		t.Fatalf("%v %v", err, s.reqs)
	}
}

func TestRequestCVERefusesBadArgumentsBeforeAnyRequest(t *testing.T) {
	s := newCVEServer(t)
	tok := file(t, "tok", "x", 0o600)
	for _, a := range [][]string{
		{"o/r", "request-cve", "--base", s.URL, "--token-file", tok},
		{"o/r", "request-cve", "GHSA-xxxx-xxxx", "--base", s.URL, "--token-file", tok},
		{"o/r", "request-cve", ghsa + "\n", "--base", s.URL, "--token-file", tok},
		{"o/r", "request-cve", "../" + ghsa, "--base", s.URL, "--token-file", tok},
		{"o/r", "request-cve", ghsa, "extra", "--base", s.URL, "--token-file", tok},
		{"o/r", "request-cve", ghsa, "--base", s.URL, "--token-file", filepath.Join(t.TempDir(), "absent")},
	} {
		if _, err := exec(t, a...); err == nil {
			t.Errorf("%q accepted", a)
		}
	}
	if len(s.reqs) != 0 {
		t.Fatalf("requests sent: %v", s.reqs)
	}
}

func TestRequestCVEHelpDocumentsTheVerbAndItsExitCodes(t *testing.T) {
	for _, w := range []string{"request-cve", "Exit 3", "not public", "72 hours", "DRAFT"} {
		if !strings.Contains(longHelp, w) {
			t.Errorf("help lacks %q", w)
		}
	}
}

func TestRequestCVERefusesAnExtraArgumentAndSendsNothing(t *testing.T) {
	s := newCVEServer(t)
	if _, err := exec(t, cveArgs(t, s, "extra")...); err == nil || len(s.reqs) != 0 {
		t.Fatalf("err %v reqs %v", err, s.reqs)
	}
}

func TestRequestCVERefusesAnAnswerThatIsNotJSON(t *testing.T) {
	for _, bad := range []string{"repo", "advisory"} {
		var reqs []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			reqs = append(reqs, r.Method+" "+r.URL.Path)
			if bad == "advisory" && r.URL.Path == "/repos/o/r" {
				fmt.Fprint(w, `{"private":false}`)
				return
			}
			fmt.Fprint(w, `<html>`)
		}))
		_, err := exec(t, "o/r", "request-cve", ghsa, "--base", srv.URL, "--token-file", file(t, "tok", "x", 0o600))
		srv.Close()
		want := "repository:"
		if bad == "advisory" {
			want = "advisory:"
		}
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "asked for") {
			t.Errorf("%s: %v", bad, err)
		}
		for _, r := range reqs {
			if strings.HasPrefix(r, "POST ") {
				t.Errorf("%s: POST sent", bad)
			}
		}
	}
}
