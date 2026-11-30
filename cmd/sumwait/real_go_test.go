package main

import (
	"bytes"
	"crypto/rand"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/mod/module"
	"golang.org/x/mod/sumdb"
	"golang.org/x/mod/sumdb/dirhash"
	"golang.org/x/mod/sumdb/note"
	modzip "golang.org/x/mod/zip"
)

// The tests below run the REAL go command against an in-process GOPROXY and
// GOSUMDB (a signed x/mod/sumdb test server on loopback), so that "sumwait
// agrees with go" is measured, not assumed: no network, no secret, a GOPATH
// and a module cache of their own.

const realPath, realVer = "sumwait.example/m", "v1.0.0"

type memFile struct {
	name string
	data []byte
}

func (f memFile) Path() string                 { return f.name }
func (f memFile) Lstat() (fs.FileInfo, error)  { return memInfo{f}, nil }
func (f memFile) Open() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(f.data)), nil }

type memInfo struct{ f memFile }

func (i memInfo) Name() string       { return filepath.Base(i.f.name) }
func (i memInfo) Size() int64        { return int64(len(i.f.data)) }
func (i memInfo) Mode() fs.FileMode  { return 0o644 }
func (i memInfo) ModTime() time.Time { return time.Time{} }
func (i memInfo) IsDir() bool        { return false }
func (i memInfo) Sys() any           { return nil }

// realModule is the module the proxy serves and the sumdb vouches for.
type realModule struct {
	goMod, zip []byte
	gosum      []byte // the two go.sum lines
}

func newRealModule(t *testing.T) *realModule {
	t.Helper()
	goMod := []byte("module " + realPath + "\n")
	files := []modzip.File{memFile{"go.mod", goMod}, memFile{"m.go", []byte("package m\n")}}
	var zb bytes.Buffer
	if err := modzip.Create(&zb, module.Version{Path: realPath, Version: realVer}, files); err != nil {
		t.Fatal(err)
	}
	zf := filepath.Join(t.TempDir(), "m.zip")
	if err := os.WriteFile(zf, zb.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	zh, err := dirhash.HashZip(zf, dirhash.Hash1)
	if err != nil {
		t.Fatal(err)
	}
	mh, err := dirhash.Hash1([]string{"go.mod"}, func(string) (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(goMod)), nil })
	if err != nil {
		t.Fatal(err)
	}
	gs := fmt.Sprintf("%s %s %s\n%s %s/go.mod %s\n", realPath, realVer, zh, realPath, realVer, mh)
	return &realModule{goMod: goMod, zip: zb.Bytes(), gosum: []byte(gs)}
}

// proxy serves the GOPROXY protocol for the module, with status for every
// request when status != 0, and a checksum database under /sumdb/<name>/ when
// db != nil.
func (m *realModule) proxy(t *testing.T, status int, name string, db http.Handler) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if db != nil && strings.HasPrefix(p, "/sumdb/"+name+"/") {
			if p == "/sumdb/"+name+"/supported" {
				return
			}
			http.StripPrefix("/sumdb/"+name, db).ServeHTTP(w, r)
			return
		}
		if status != 0 {
			http.Error(w, "not available", status)
			return
		}
		base := "/" + realPath + "/@v/" + realVer
		switch p {
		case base + ".info":
			fmt.Fprintf(w, `{"Version":%q,"Time":"2020-01-01T00:00:00Z"}`, realVer)
		case base + ".mod":
			w.Write(m.goMod)
		case base + ".zip":
			w.Write(m.zip)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// database is a signed checksum database that knows the module once published.
type database struct {
	published atomic.Bool
	vkey      string
	handler   http.Handler
}

func newDatabase(t *testing.T, m *realModule, published bool) *database {
	t.Helper()
	skey, vkey, err := note.GenerateKey(rand.Reader, "sumwait.test")
	if err != nil {
		t.Fatal(err)
	}
	d := &database{vkey: vkey}
	d.published.Store(published)
	d.handler = sumdb.NewServer(sumdb.NewTestServer(skey, func(path, vers string) ([]byte, error) {
		if !d.published.Load() || path != realPath || vers != realVer {
			return nil, os.ErrNotExist // the server answers 404
		}
		return m.gosum, nil
	}))
	return d
}

// realGo points sumwait at the real go command with a hermetic environment.
func realGo(t *testing.T, gosumdb, goproxy string) {
	t.Helper()
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go command on PATH")
	}
	rig(t, config{sumdb: gosumdb})
	goCmd = "go"
	goTimeout = time.Minute
	for k, v := range map[string]string{
		"GOSUMDB": gosumdb, "GOPROXY": goproxy, "GONOSUMDB": "", "GOPRIVATE": "", "GOINSECURE": "", "GOFLAGS": "",
		"GONOPROXY": "", "GOENV": "off", "GOPATH": t.TempDir(), "SUMWAIT_FAKEGO": "",
	} {
		t.Setenv(k, v)
	}
}

func TestRealGoVerifiesAPublishedModule(t *testing.T) {
	m := newRealModule(t)
	db := newDatabase(t, m, true)
	dbSrv := httptest.NewServer(db.handler)
	defer dbSrv.Close()
	px := m.proxy(t, 0, "", nil)
	realGo(t, db.vkey+" "+dbSrv.URL, px.URL)
	code, out, errs := drive(realPath + "@" + realVer)
	if code != 0 || !strings.Contains(out, "verified") {
		t.Fatalf("code %d out %q err %q", code, out, errs)
	}
}

// The database says 404 until the module is published (the post-tag lag), then
// the next round verifies it: the message sumwait classified is go's own.
func TestRealGoSumdbLagIsAbsentThenVerified(t *testing.T) {
	m := newRealModule(t)
	db := newDatabase(t, m, false)
	dbSrv := httptest.NewServer(db.handler)
	defer dbSrv.Close()
	px := m.proxy(t, 0, "", nil)
	realGo(t, db.vkey+" "+dbSrv.URL, px.URL)
	inner := sleep
	sleep = func(d time.Duration) { db.published.Store(true); inner(d) }
	code, out, errs := drive("--interval", "15s", realPath+"@"+realVer)
	if code != 0 || !strings.Contains(out, "verified after 15s") {
		t.Fatalf("code %d out %q err %q", code, out, errs)
	}
}

// Never published: exit 1 at the deadline, go's own message quoted. (A fresh
// database: a signed log keeps a record once it has looked it up.)
func TestRealGoSumdbNeverPublishedIsAbsentAtTheDeadline(t *testing.T) {
	m := newRealModule(t)
	db := newDatabase(t, m, false)
	dbSrv := httptest.NewServer(db.handler)
	defer dbSrv.Close()
	px := m.proxy(t, 0, "", nil)
	realGo(t, db.vkey+" "+dbSrv.URL, px.URL)
	code, out, errs := drive("--deadline", "20s", "--interval", "15s", realPath+"@"+realVer)
	if code != 1 || !strings.Contains(out, "still absent") || !strings.Contains(out, "404 Not Found") || !strings.Contains(out, "blocked until at least") {
		t.Fatalf("code %d out %q err %q", code, out, errs)
	}
}

// The proxy does not know the version yet: absent too (the go command's own
// 404 for the module), not unread.
func TestRealGoProxyNotFoundIsAbsent(t *testing.T) {
	m := newRealModule(t)
	db := newDatabase(t, m, true)
	dbSrv := httptest.NewServer(db.handler)
	defer dbSrv.Close()
	px := m.proxy(t, http.StatusNotFound, "", nil)
	realGo(t, db.vkey+" "+dbSrv.URL, px.URL)
	code, out, errs := drive("--deadline", "20s", "--interval", "15s", realPath+"@"+realVer)
	if code != 1 || !strings.Contains(out, "still absent") {
		t.Fatalf("code %d out %q err %q", code, out, errs)
	}
}

// Review round 2, finding 2: "a|b" with a=500 and b=404. TryProxies keeps a's
// 500 as the best error, so go FAILS; sumwait used to go direct and answer 0.
func TestRealGoPipeErrorThenNotFoundIsUnreadLikeGo(t *testing.T) {
	m := newRealModule(t)
	db := newDatabase(t, m, true)
	dbSrv := httptest.NewServer(db.handler)
	defer dbSrv.Close()
	a := m.proxy(t, http.StatusInternalServerError, "", nil)
	b := m.proxy(t, http.StatusNotFound, "", nil)
	realGo(t, db.vkey+" "+dbSrv.URL, a.URL+"|"+b.URL)
	code, out, errs := drive("--deadline", "20s", "--interval", "15s", realPath+"@"+realVer)
	if code != 2 || !strings.Contains(out, "UNREAD") || !strings.Contains(out, "500") {
		t.Fatalf("code %d out %q err %q", code, out, errs)
	}
	// And the go command itself fails the same way, outside sumwait.
	if err := goDownloadFails(t); err == nil {
		t.Fatal("the go command downloaded the module through a=500|b=404; sumwait's reading of it is wrong")
	}
}

// Review round 2, finding 1: an http:// entry before "|" is asked by go
// (web.DefaultSecurity), and it supports the sumdb and says 404. go install
// fails; sumwait used to skip the entry and answer 0 from the next server.
func TestRealGoAsksAnHTTPEntryBeforeAPipe(t *testing.T) {
	m := newRealModule(t)
	corpDB := newDatabase(t, m, false)
	corp := m.proxy(t, 0, "sumwait.test", corpDB.handler)
	pub := m.proxy(t, 0, "", nil)
	realGo(t, corpDB.vkey, corp.URL+"|"+pub.URL)
	code, out, errs := drive("--deadline", "20s", "--interval", "15s", realPath+"@"+realVer)
	if code != 1 || !strings.Contains(out, "still absent") {
		t.Fatalf("go asks corp first (supported: 200), its database says 404: code %d out %q err %q", code, out, errs)
	}
}

// goDownloadFails runs the go command itself, as a consumer would, in the
// environment realGo set.
func goDownloadFails(t *testing.T) error {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module consumer.invalid\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := exec.Command("go", "mod", "download", realPath+"@"+realVer)
	c.Dir = dir
	c.Env = append(os.Environ(), "GOMODCACHE="+t.TempDir(), "GOTOOLCHAIN=local", "GOFLAGS=-modcacherw", "GOWORK=off")
	return c.Run()
}
