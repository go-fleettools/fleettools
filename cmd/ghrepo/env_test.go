package main

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/crypto/nacl/box"
)

type envServer struct {
	*httptest.Server
	pub, priv *[32]byte
	envExists bool
	custom    bool
	policies  map[int64]policy
	nextID    int64
	secrets   map[string]map[string]string // scope ("" repo, or env) -> name -> encrypted_value
	keyIDs    map[string]string
	calls     []string
	ignoreDel bool // delete answers 204 but keeps the secret

	all   []string       // every request but the repository lookup
	hits  map[string]int // "METHOD path" -> times seen
	fault func(r *http.Request, nth int) (code int, body string)
}

// faultAt answers code/body to the nth request of "METHOD path", and passes the others through.
func faultAt(key string, nth, code int, body string) func(*http.Request, int) (int, string) {
	return func(r *http.Request, n int) (int, string) {
		if r.Method+" "+r.URL.Path == key && n == nth {
			return code, body
		}
		return 0, ""
	}
}

func newEnvServer(t *testing.T) *envServer {
	t.Helper()
	s := &envServer{policies: map[int64]policy{}, nextID: 1, secrets: map[string]map[string]string{"": {}, "e1": {}}, keyIDs: map[string]string{}, hits: map[string]int{}}
	s.pub, _, _ = box.GenerateKey(rand.Reader)
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/o/r", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"full_name":"o/r","html_url":"https://github.com/o/r","default_branch":"main"}`)
	})
	mux.HandleFunc("/repos/o/r/environments/e1", func(w http.ResponseWriter, r *http.Request) {
		s.calls = append(s.calls, r.Method+" "+r.URL.Path)
		switch r.Method {
		case http.MethodPut:
			var in struct {
				P struct {
					Protected bool `json:"protected_branches"`
					Custom    bool `json:"custom_branch_policies"`
				} `json:"deployment_branch_policy"`
			}
			b, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(b, &in)
			if in.P.Protected == in.P.Custom {
				w.WriteHeader(http.StatusUnprocessableEntity)
				return
			}
			s.envExists, s.custom = true, in.P.Custom
		case http.MethodGet:
			if !s.envExists {
				w.WriteHeader(http.StatusNotFound)
				return
			}
		}
		_, _ = io.WriteString(w, fmt.Sprintf(`{"name":"e1","deployment_branch_policy":{"protected_branches":%t,"custom_branch_policies":%t}}`, !s.custom, s.custom))
	})
	mux.HandleFunc("/repos/o/r/environments/e1/deployment-branch-policies", func(w http.ResponseWriter, r *http.Request) {
		s.calls = append(s.calls, r.Method+" "+r.URL.Path)
		if r.Method == http.MethodPost {
			var in policy
			b, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(b, &in)
			in.ID = s.nextID
			s.nextID++
			s.policies[in.ID] = in
			_ = json.NewEncoder(w).Encode(in)
			return
		}
		var list []policy
		for i := int64(1); i < s.nextID; i++ {
			if p, ok := s.policies[i]; ok {
				list = append(list, p)
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(list), "branch_policies": list})
	})
	mux.HandleFunc("/repos/o/r/environments/e1/deployment-branch-policies/", func(w http.ResponseWriter, r *http.Request) {
		s.calls = append(s.calls, r.Method+" "+r.URL.Path)
		var id int64
		_, _ = fmt.Sscanf(r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:], "%d", &id)
		delete(s.policies, id)
		w.WriteHeader(http.StatusNoContent)
	})
	secrets := func(scope, prefix string) {
		mux.HandleFunc(prefix+"/public-key", func(w http.ResponseWriter, r *http.Request) {
			s.calls = append(s.calls, r.Method+" "+r.URL.Path)
			_, _ = io.WriteString(w, `{"key_id":"K-`+scope+`","key":"`+base64.StdEncoding.EncodeToString(s.pub[:])+`"}`)
		})
		mux.HandleFunc(prefix+"/ZPKG_KEY", func(w http.ResponseWriter, r *http.Request) {
			s.calls = append(s.calls, r.Method+" "+r.URL.Path)
			if r.Method == http.MethodPut {
				var in map[string]string
				b, _ := io.ReadAll(r.Body)
				_ = json.Unmarshal(b, &in)
				s.secrets[scope]["ZPKG_KEY"] = in["encrypted_value"]
				s.keyIDs[scope] = in["key_id"]
				w.WriteHeader(http.StatusCreated)
				return
			}
			if !s.ignoreDel {
				delete(s.secrets[scope], "ZPKG_KEY")
			}
			w.WriteHeader(http.StatusNoContent)
		})
		mux.HandleFunc(prefix, func(w http.ResponseWriter, r *http.Request) {
			s.calls = append(s.calls, r.Method+" "+r.URL.Path)
			var all []string
			for n := range s.secrets[scope] {
				all = append(all, n)
			}
			sort.Strings(all)
			page, _ := strconv.Atoi(r.URL.Query().Get("page"))
			if page > 70 { // a client that never stops paging gets an error, not an endless loop
				http.Error(w, "BOOM-runaway paging", http.StatusInternalServerError)
				return
			}
			lo := (max(page, 1) - 1) * 100
			var list []map[string]string
			for i := lo; i < len(all) && i < lo+100; i++ {
				list = append(list, map[string]string{"name": all[i]})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(all), "secrets": list})
		})
	}
	secrets("", "/repos/o/r/actions/secrets")
	secrets("e1", "/repos/o/r/environments/e1/secrets")
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Method + " " + r.URL.Path
		if key != "GET /repos/o/r" {
			s.all = append(s.all, key)
		}
		s.hits[key]++
		if s.fault != nil {
			if code, body := s.fault(r, s.hits[key]); code != 0 {
				w.WriteHeader(code)
				_, _ = io.WriteString(w, body)
				return
			}
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *envServer) run(t *testing.T, args ...string) (string, error) {
	t.Helper()
	return exec(t, "", append([]string{"--base", s.URL, "--token-file", tokenFile(t, "SEKRIT")}, args...)...)
}

func TestEnvironmentCreatesAndReadsBack(t *testing.T) {
	s := newEnvServer(t)
	s.policies[99] = policy{ID: 99, Name: "stale", Type: "branch"}
	s.nextID = 100
	out, err := s.run(t, "o/r", "environment", "e1", "--branch", "main")
	if err != nil {
		t.Fatal(err, out)
	}
	if !s.custom || len(s.policies) != 1 {
		t.Fatalf("custom=%t policies=%v", s.custom, s.policies)
	}
	for _, p := range s.policies {
		if p.Name != "main" || p.Type != "branch" {
			t.Fatalf("policy %v", p)
		}
	}
	if !strings.Contains(out, "removed policy stale") || !strings.Contains(out, "branches [main]") {
		t.Fatalf("out %q", out)
	}
	// Idempotent: a second run creates nothing new.
	n := s.nextID
	if out, err := s.run(t, "o/r", "environment", "e1", "--branch", "main"); err != nil || s.nextID != n {
		t.Fatal(err, out)
	}
}

func TestEnvironmentSeveralBranchesAndDryRun(t *testing.T) {
	s := newEnvServer(t)
	out, err := s.run(t, "o/r", "environment", "e1", "--branch", "main", "--branch", "release/*", "--dry-run")
	if err != nil || s.envExists || !strings.Contains(out, "would set environment e1 (exists: false)") {
		t.Fatal(err, out)
	}
	if _, err := s.run(t, "o/r", "environment", "e1", "--branch", "main", "--branch", "release/*"); err != nil || len(s.policies) != 2 {
		t.Fatal(err, s.policies)
	}
}

func TestEnvironmentRefusals(t *testing.T) {
	s := newEnvServer(t)
	for _, c := range []struct {
		want string
		args []string
	}{
		{"at least one --branch", []string{"o/r", "environment", "e1"}},
		{"environment name", []string{"o/r", "environment", "bad name", "--branch", "main"}},
		{"non-empty, no whitespace", []string{"o/r", "environment", "e1", "--branch", "a b"}},
		{"given twice", []string{"o/r", "environment", "e1", "--branch", "main", "--branch", "main"}},
		{"repeatable for environment only", []string{"o/r", "sync", "--branch", "a", "--branch", "b"}},
		{"--branch applies to sync and environment, not edit", []string{"o/r", "edit", "--description", "x", "--branch", "a"}},
		{"--env applies to", []string{"o/r", "edit", "--description", "x", "--env", "e1"}},
		{"--confirm", []string{"o/r", "secret-delete", "ZPKG_KEY"}},
		{"--confirm", []string{"o/r", "secret-delete", "ZPKG_KEY", "--confirm", "o/other"}},
		{"secret name", []string{"o/r", "secret-delete", "1BAD", "--confirm", "o/r"}},
		{"--env \"a/b\"", []string{"o/r", "secret-set", "ZPKG_KEY", "--value-stdin", "--env", "a/b"}},
		{"--env \"a/b\"", []string{"o/r", "secret-delete", "ZPKG_KEY", "--confirm", "o/r", "--env", "a/b"}},
		{"--env \"..\"", []string{"o/r", "secret-delete", "ZPKG_KEY", "--confirm", "o/r", "--env", ".."}},
		{"environment name \"..\"", []string{"o/r", "environment", "..", "--branch", "main"}},
	} {
		if _, err := s.run(t, c.args...); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v: err %v, want %q", c.args, err, c.want)
		}
	}
	if len(s.all) != 0 {
		t.Fatalf("a refusal reached the API: %v", s.all)
	}
}

const (
	envKey    = "/repos/o/r/environments/e1"
	polKey    = envKey + "/deployment-branch-policies"
	oneOther  = `{"total_count":1,"branch_policies":[{"id":7,"name":"other","type":"branch"}]}`
	emptyList = `{"total_count":0,"branch_policies":[]}`
)

func TestEnvironmentFaultsAreReported(t *testing.T) {
	for _, c := range []struct {
		name, key string
		nth, code int
		body      string
		stale     bool
		want      string
	}{
		{"put", "PUT " + envKey, 1, 500, "BOOM-put", false, "BOOM-put"},
		{"first list fails", "GET " + polKey, 1, 500, "BOOM-l1", false, "BOOM-l1"},
		{"first list no total", "GET " + polKey, 1, 200, `{}`, false, "no total_count"},
		{"first list bad json", "GET " + polKey, 1, 200, `xx`, false, "no total_count"},
		{"first list total mismatch", "GET " + polKey, 1, 200, `{"total_count":5,"branch_policies":[]}`, false, "total_count 5 but 0 listed"},
		{"delete stale", "DELETE " + polKey + "/99", 1, 500, "BOOM-del", true, "BOOM-del"},
		{"post", "POST " + polKey, 1, 500, "BOOM-post", false, "BOOM-post"},
		{"read back env", "GET " + envKey, 1, 500, "BOOM-env", false, "BOOM-env"},
		{"read back env bad json", "GET " + envKey, 1, 200, `xx`, false, "environment read-back"},
		{"second list fails", "GET " + polKey, 2, 500, "BOOM-l2", false, "BOOM-l2"},
		{"unexpected policy", "GET " + polKey, 2, 200, oneOther, false, "unexpected policy other"},
		{"missing policy", "GET " + polKey, 2, 200, emptyList, false, "read back policies"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newEnvServer(t)
			if c.stale {
				s.policies[99] = policy{ID: 99, Name: "stale", Type: "branch"}
				s.nextID = 100
			}
			s.fault = faultAt(c.key, c.nth, c.code, c.body)
			out, err := s.run(t, "o/r", "environment", "e1", "--branch", "main")
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err %v, want %q (out %q)", err, c.want, out)
			}
		})
	}
	t.Run("dry-run get fails", func(t *testing.T) {
		s := newEnvServer(t)
		s.fault = faultAt("GET "+envKey, 1, 500, "BOOM-dry")
		if _, err := s.run(t, "o/r", "environment", "e1", "--branch", "main", "--dry-run"); err == nil || !strings.Contains(err.Error(), "BOOM-dry") {
			t.Fatalf("err %v", err)
		}
	})
}

func TestSecretDeleteFaultsAreReported(t *testing.T) {
	const list = "GET /repos/o/r/actions/secrets"
	for _, c := range []struct {
		name, key, body string
		code            int
		want            string
	}{
		{"delete", "DELETE /repos/o/r/actions/secrets/ZPKG_KEY", "BOOM-d", 500, "BOOM-d"},
		{"list fails", list, "BOOM-l", 500, "could not read the list back: GET"},
		{"list no total", list, `{}`, 200, "no total_count"},
		{"list bad json", list, `xx`, 200, "no total_count"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newEnvServer(t)
			s.secrets[""]["ZPKG_KEY"] = "x"
			s.fault = faultAt(c.key, 1, c.code, c.body)
			_, err := s.run(t, "o/r", "secret-delete", "ZPKG_KEY", "--confirm", "o/r")
			if err == nil || !strings.Contains(err.Error(), c.want) || (c.name == "list fails" && !strings.Contains(err.Error(), "BOOM-l")) {
				t.Fatalf("err %v, want %q", err, c.want)
			}
		})
	}
}

// The secrets list is paged: the listing of the survivor on page 2 is found, the
// loop ends at the last page, and a server that never ends is cut at 50 pages.
func TestSecretDeleteListPaging(t *testing.T) {
	t.Run("survivor on page 2", func(t *testing.T) {
		s := newEnvServer(t)
		for i := 0; i < 150; i++ {
			s.secrets[""][fmt.Sprintf("S%03d", i)] = "x"
		}
		s.secrets[""]["ZPKG_KEY"] = "x" // sorts after S...: page 2
		s.ignoreDel = true
		if _, err := s.run(t, "o/r", "secret-delete", "ZPKG_KEY", "--confirm", "o/r"); err == nil || !strings.Contains(err.Error(), "still lists") {
			t.Fatalf("err %v", err)
		}
	})
	t.Run("exactly one full page ends there", func(t *testing.T) {
		s := newEnvServer(t)
		for i := 0; i < 100; i++ {
			s.secrets[""][fmt.Sprintf("S%03d", i)] = "x"
		}
		s.fault = func(r *http.Request, nth int) (int, string) {
			if r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/actions/secrets" && nth > 1 {
				return 500, "BOOM-page2"
			}
			return 0, ""
		}
		if out, err := s.run(t, "o/r", "secret-delete", "ZPKG_KEY", "--confirm", "o/r"); err != nil {
			t.Fatal(err, out)
		}
	})
	t.Run("endless server is cut at 50 pages", func(t *testing.T) {
		s := newEnvServer(t)
		var full strings.Builder
		for i := 0; i < 100; i++ {
			if i > 0 {
				full.WriteString(",")
			}
			fmt.Fprintf(&full, `{"name":"S%03d"}`, i)
		}
		s.fault = func(r *http.Request, nth int) (int, string) {
			if r.Method != http.MethodGet || r.URL.Path != "/repos/o/r/actions/secrets" {
				return 0, ""
			}
			if nth > 60 {
				return 500, "BOOM-runaway"
			}
			return 200, `{"total_count":1000000,"secrets":[` + full.String() + `]}`
		}
		if out, err := s.run(t, "o/r", "secret-delete", "ZPKG_KEY", "--confirm", "o/r"); err != nil {
			t.Fatal(err, out)
		}
		if n := s.hits["GET /repos/o/r/actions/secrets"]; n != 50 {
			t.Fatalf("%d list requests, want 50", n)
		}
	})
}

func TestEnvironmentReadBackMismatchFails(t *testing.T) {
	s := newEnvServer(t)
	// An API that ignores the policy request: the read-back says protected.
	s.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/repos/o/r":
			_, _ = io.WriteString(w, `{"full_name":"o/r"}`)
		case strings.HasSuffix(r.URL.Path, "deployment-branch-policies"):
			_, _ = io.WriteString(w, `{"total_count":0,"branch_policies":[]}`)
		default:
			_, _ = io.WriteString(w, `{"name":"e1","deployment_branch_policy":null}`)
		}
	})
	if _, err := s.run(t, "o/r", "environment", "e1", "--branch", "main"); err == nil || !strings.Contains(err.Error(), "custom-only") {
		t.Fatalf("err %v", err)
	}
}

func TestSecretSetInEnvironmentUsesEnvKey(t *testing.T) {
	s := newEnvServer(t)
	f := writeMode(t, "TOPSECRET\n", 0o600)
	out, err := s.run(t, "o/r", "secret-set", "ZPKG_KEY", "--value-file", f, "--env", "e1")
	if err != nil {
		t.Fatal(err, out)
	}
	if s.keyIDs["e1"] != "K-e1" || s.secrets["e1"]["ZPKG_KEY"] == "" || len(s.secrets[""]) != 0 {
		t.Fatalf("keys %v secrets %v", s.keyIDs, s.secrets)
	}
	if strings.Contains(out, "TOPSECRET") || strings.Contains(s.secrets["e1"]["ZPKG_KEY"], "TOPSECRET") || !strings.Contains(out, "environment e1") {
		t.Fatalf("out %q", out)
	}
}

func TestSecretDeleteRepoAndEnv(t *testing.T) {
	s := newEnvServer(t)
	s.secrets[""]["ZPKG_KEY"] = "x"
	s.secrets["e1"]["ZPKG_KEY"] = "y"
	out, err := s.run(t, "o/r", "secret-delete", "ZPKG_KEY", "--confirm", "o/r")
	if err != nil || len(s.secrets[""]) != 0 || len(s.secrets["e1"]) != 1 || !strings.Contains(out, "deleted on o/r (204") {
		t.Fatal(err, out, s.secrets)
	}
	if _, err := s.run(t, "o/r", "secret-delete", "ZPKG_KEY", "--confirm", "o/r", "--env", "e1"); err != nil || len(s.secrets["e1"]) != 0 {
		t.Fatal(err, s.secrets)
	}
}

func TestSecretDeleteDetectsSurvivor(t *testing.T) {
	s := newEnvServer(t)
	s.secrets[""]["ZPKG_KEY"] = "x"
	s.ignoreDel = true
	if _, err := s.run(t, "o/r", "secret-delete", "ZPKG_KEY", "--confirm", "o/r"); err == nil || !strings.Contains(err.Error(), "still lists") {
		t.Fatalf("err %v", err)
	}
}

// A lower-case request for a secret GitHub keeps upper-cased must still be seen as a survivor.
func TestSecretDeleteSurvivorIsFoundCaseInsensitively(t *testing.T) {
	s := newEnvServer(t)
	s.secrets[""]["ZPKG_KEY"] = "x"
	s.fault = faultAt("DELETE /repos/o/r/actions/secrets/zpkg_key", 1, 204, "")
	if _, err := s.run(t, "o/r", "secret-delete", "zpkg_key", "--confirm", "o/r"); err == nil || !strings.Contains(err.Error(), "still lists") {
		t.Fatalf("err %v", err)
	}
}

func TestSecretDeleteDryRunSendsNoWrite(t *testing.T) {
	s := newEnvServer(t)
	s.secrets[""]["ZPKG_KEY"] = "x"
	out, err := s.run(t, "o/r", "secret-delete", "ZPKG_KEY", "--confirm", "o/r", "--dry-run")
	if err != nil || len(s.secrets[""]) != 1 || !strings.Contains(out, "would DELETE") {
		t.Fatal(err, out)
	}
}
