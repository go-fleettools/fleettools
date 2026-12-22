package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A --base the token may not go to must be refused BEFORE any request, by every
// mode of the command: the servers fail the test if they are reached, and the
// refusal says why.
func TestRefusedBaseSendsNothing(t *testing.T) {
	hit := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("a request reached %s with auth %q", r.Host, r.Header.Get("Authorization"))
	})
	tls := httptest.NewTLSServer(hit)
	t.Cleanup(tls.Close)
	plain := httptest.NewServer(hit)
	t.Cleanup(plain.Close)
	tokf := filepath.Join(t.TempDir(), "tok")
	if err := os.WriteFile(tokf, []byte("tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	body := bodyFile(t, "hi")
	modes := map[string][]string{
		"close":   {"o/r", "1", "--close"},
		"comment": {"o/r", "1", "--body-file", body, "--instead-of-pr", "decision: test fixture"},
		"edit":    {"o/r", "1", "--edit", "--body-file", body},
		"editcmt": {"o/r", "--comment", "5", "--edit", "--body-file", body},
		"delete":  {"o/r", "1", "--delete", "--confirm", "o/r#1"},
	}
	for mode, args := range modes {
		for _, base := range []string{tls.URL, "http://127.0.0.1:1@" + strings.TrimPrefix(plain.URL, "http://"), "https://evil.example"} {
			var out bytes.Buffer
			cmd := RootCmd()
			cmd.SetOut(&out)
			cmd.SetErr(&out)
			cmd.SetArgs(append([]string{"--base", base, "--token-file", tokf}, args...))
			err := cmd.Execute()
			if err == nil || !(strings.Contains(err.Error(), "https only") || strings.Contains(err.Error(), "--allow-host")) {
				t.Errorf("%s, base %q: want a base refusal, got %v", mode, base, err)
			}
		}
	}
}
