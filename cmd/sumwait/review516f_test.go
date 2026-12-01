package main

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The GOENV file is read ONCE, at the start: a `go env -w` by another session
// (the file is shared by every session of a machine) between two rounds must
// change nothing, or the later rounds would skip the database and give a false
// "verified".
func TestReview516fGOENVChangedBetweenRounds(t *testing.T) {
	for _, line := range []string{"GOSUMDB=off", "GONOSUMDB=sumwait.example", "GOPRIVATE=sumwait.example"} {
		t.Run(line, func(t *testing.T) {
			m := newRealModule(t)
			db := newDatabase(t, m, false) // never published: truth = ABSENT
			dbSrv := httptest.NewServer(db.handler)
			defer dbSrv.Close()
			px := m.proxy(t, 0, "", nil)
			realGo(t, db.vkey+" "+dbSrv.URL, px.URL)
			goEnv = readGoEnv
			envf := filepath.Join(t.TempDir(), "goenv")
			t.Setenv("GOENV", envf)
			// realGo sets these in the environment, which beats the file; a user
			// who relies on the GOENV file has them unset.
			for _, k := range []string{"GOSUMDB", "GONOSUMDB", "GOPRIVATE"} {
				os.Unsetenv(k)
			}
			if err := os.WriteFile(envf, []byte("GOSUMDB="+db.vkey+" "+dbSrv.URL+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			inner := sleep
			sleep = func(d time.Duration) {
				body := line + "\n"
				if line != "GOSUMDB=off" {
					body += "GOSUMDB=" + db.vkey + " " + dbSrv.URL + "\n"
				}
				os.WriteFile(envf, []byte(body), 0o600)
				inner(d)
			}
			code, out, errs := drive("--deadline", "40s", "--interval", "15s", realPath+"@"+realVer)
			t.Logf("code %d out %q err %q", code, out, errs)
			if code == 0 {
				t.Fatalf("FALSE VERIFIED after %s was written to GOENV between rounds", line)
			}
		})
	}
}

// The snapshot carries every module-related variable and the rounds run with
// GOENV=off.
func TestReview516fSnapshotPinsTheEnvironment(t *testing.T) {
	cfg, err := parseGoEnv([]byte(`{"GOROOT":"/r","GOSUMDB":"s","GOPROXY":"p","GOVCS":"v","GOAUTH":"a","GOPATH":"/gp","GOINSECURE":"i","GONOPROXY":"np"}`))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOENV", "/some/file")
	env := pinnedEnv(cfg, "")
	got := map[string]string{}
	for _, e := range env {
		for i := 0; i < len(e); i++ {
			if e[i] == '=' {
				got[e[:i]] = e[i+1:]
				break
			}
		}
	}
	for k, want := range map[string]string{"GOENV": "off", "GOSUMDB": "s", "GOPROXY": "p", "GOVCS": "v", "GOAUTH": "a", "GOPATH": "/gp", "GOINSECURE": "i", "GONOPROXY": "np", "GOWORK": "off", "GOTOOLCHAIN": "local"} {
		if got[k] != want {
			t.Errorf("%s = %q, want %q", k, got[k], want)
		}
	}
	// Variables the go env did not name are still pinned (to empty): a value in
	// the process environment must not leak in.
	if v, ok := got["GONOSUMDB"]; !ok || v != "" {
		t.Errorf("GONOSUMDB = %q (set %v), want pinned empty", v, ok)
	}
}
