package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// oracleSplit is cmd/internal/quoted.Split of the go1.27.4 toolchain
// (src/cmd/internal/quoted/quoted.go:25-59), copied verbatim as the oracle.
func oracleSplit(s string) ([]string, error) {
	var f []string
	for len(s) > 0 {
		for len(s) > 0 && isSpaceByte(s[0]) {
			s = s[1:]
		}
		if len(s) == 0 {
			break
		}
		if s[0] == '"' || s[0] == '\'' {
			quote := s[0]
			s = s[1:]
			i := 0
			for i < len(s) && s[i] != quote {
				i++
			}
			if i >= len(s) {
				return nil, fmt.Errorf("unterminated %c string", quote)
			}
			f = append(f, s[:i])
			s = s[i+1:]
			continue
		}
		i := 0
		for i < len(s) && !isSpaceByte(s[i]) {
			i++
		}
		f = append(f, s[:i])
		s = s[i:]
	}
	return f, nil
}

func FuzzReview516eSplitParity(f *testing.F) {
	for _, s := range []string{``, `a`, `"-modfile=x"`, `'a b' c`, `"x`, " \t\r\n", `a"b"c`, `''`, `"" ''`} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		a, ea := splitQuoted(s)
		b, eb := oracleSplit(s)
		if (ea == nil) != (eb == nil) || (ea != nil && ea.Error() != eb.Error()) || fmt.Sprint(a) != fmt.Sprint(b) || len(a) != len(b) {
			t.Fatalf("%q: ours %q %v, oracle %q %v", s, a, ea, b, eb)
		}
	})
}

// overlayRig: a never-published database (truth = ABSENT) and an overlay that
// maps the RELATIVE path "go.sum" (resolved by fsys.abs against the cwd, which
// is sumwait's run dir) to a file listing the module's real hashes.
func overlayRig(t *testing.T) string {
	m := newRealModule(t)
	db := newDatabase(t, m, false)
	dbSrv := httptest.NewServer(db.handler)
	t.Cleanup(dbSrv.Close)
	px := m.proxy(t, 0, "", nil)
	realGo(t, db.vkey+" "+dbSrv.URL, px.URL)
	goEnv = readGoEnv
	side := t.TempDir()
	sum := filepath.Join(side, "x.sum")
	if err := os.WriteFile(sum, m.gosum, 0o600); err != nil {
		t.Fatal(err)
	}
	ov, _ := json.Marshal(map[string]map[string]string{"Replace": {"go.sum": sum}})
	ovf := filepath.Join(side, "ov.json")
	if err := os.WriteFile(ovf, ov, 0o600); err != nil {
		t.Fatal(err)
	}
	return ovf
}

// MUST: -overlay is a mod-common flag (base/flag.go:78) and readGoSumFile
// honours it (modfetch/fetch.go:678). refusal() does not refuse it.
func TestReview516eOverlayGoSumGivesFalseVerified(t *testing.T) {
	ovf := overlayRig(t)
	t.Setenv("GOFLAGS", "-overlay="+ovf)
	code, out, errs := drive("--deadline", "20s", "--interval", "15s", realPath+"@"+realVer)
	if code == 0 {
		t.Fatalf("FALSE VERIFIED with a 404 database (overlay go.sum): code %d out %q err %q", code, out, errs)
	}
}

// Same, with GOFLAGS only in a GOENV file (go env reports it; newRunner
// re-exports it as the GOFLAGS env var).
func TestReview516eOverlayFromGOENVGivesFalseVerified(t *testing.T) {
	ovf := overlayRig(t)
	envf := filepath.Join(t.TempDir(), "goenv")
	if err := os.WriteFile(envf, []byte("GOFLAGS=-overlay="+ovf+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOFLAGS", "")
	t.Setenv("GOENV", envf)
	code, out, errs := drive("--deadline", "20s", "--interval", "15s", realPath+"@"+realVer)
	if code == 0 {
		t.Fatalf("FALSE VERIFIED via GOENV overlay: code %d out %q err %q", code, out, errs)
	}
}

// Probes: other GOFLAGS must never turn a 404 database into exit 0.
func TestReview516eOtherGOFLAGSNeverVerify(t *testing.T) {
	for _, fl := range []string{"-mod=mod", "-mod=vendor", "-mod=readonly", "-modcacherw"} {
		t.Run(fl, func(t *testing.T) {
			m := newRealModule(t)
			db := newDatabase(t, m, false)
			dbSrv := httptest.NewServer(db.handler)
			defer dbSrv.Close()
			px := m.proxy(t, 0, "", nil)
			realGo(t, db.vkey+" "+dbSrv.URL, px.URL)
			goEnv = readGoEnv
			t.Setenv("GOFLAGS", fl)
			code, out, errs := drive("--deadline", "20s", "--interval", "15s", realPath+"@"+realVer)
			t.Logf("%s: code %d out %q err %q", fl, code, out, errs)
			if code == 0 {
				t.Fatalf("FALSE VERIFIED with %s", fl)
			}
		})
	}
}

// SHOULD: the exit-3 decision is strings.Contains over the WHOLE Error
// (main.go:399), which includes the "server response:" text of a 404. A proxy
// (or the origin text the proxy relays) spoofs a checksum mismatch.
func TestReview516eProxyBodySpoofsSecurityError(t *testing.T) {
	for _, body := range []string{"SECURITY ERROR", "requires go >= 1.99"} {
		t.Run(body, func(t *testing.T) {
			m := newRealModule(t)
			db := newDatabase(t, m, true)
			dbSrv := httptest.NewServer(db.handler)
			defer dbSrv.Close()
			px := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Error(w, "not found: "+body, http.StatusNotFound)
			}))
			defer px.Close()
			realGo(t, db.vkey+" "+dbSrv.URL, px.URL)
			code, out, errs := drive("--deadline", "20s", "--interval", "15s", realPath+"@"+realVer)
			t.Logf("code %d out %q err %q", code, out, errs)
			if code != 1 || !strings.Contains(out, "still absent") {
				t.Fatalf("a plain proxy 404 whose body says %q was not ABSENT: code %d", body, code)
			}
		})
	}
}
