package main

import (
	"context"
	"crypto/md5"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/gophercloud/gophercloud/v2"
)

// fakeStore is a RADOS-Gateway-like object store and the keystone EC2 calls,
// served through fakeCloud.override.
type fakeStore struct {
	mu      sync.Mutex
	buckets map[string]map[string]string // bucket -> object -> content
	log     []string                     // "METHOD escaped-path"
	// answer, when it returns true, has answered in place of the store.
	answer func(w http.ResponseWriter, r *http.Request) bool
	keys   []string // access ids
	secret string
}

const swiftRoot = "/swift/v1/AUTH_p1"

func newStore(t *testing.T) (*fakeCloud, *fakeStore) {
	t.Helper()
	f := newFake(t)
	f.services = append(f.services, "object-store")
	s := &fakeStore{buckets: map[string]map[string]string{}, secret: "SEKRIT0123"}
	f.override = s.serve
	return f, s
}

func (s *fakeStore) requests(method string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, l := range s.log {
		if strings.HasPrefix(l, method+" ") {
			out = append(out, l)
		}
	}
	return out
}

func (s *fakeStore) serve(w http.ResponseWriter, r *http.Request) bool {
	p := r.URL.EscapedPath()
	isKeys := strings.HasPrefix(p, "/v3/users/")
	if !strings.HasPrefix(p, swiftRoot) && !isKeys {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.log = append(s.log, r.Method+" "+p)
	if s.answer != nil && s.answer(w, r) {
		return true
	}
	if isKeys {
		s.serveKeys(w, r, p)
		return true
	}
	var names []string
	for _, seg := range strings.Split(strings.TrimPrefix(strings.TrimPrefix(p, swiftRoot), "/"), "/") {
		if seg != "" {
			n, _ := url.PathUnescape(seg)
			names = append(names, n)
		}
	}
	q := r.URL.Query()
	page := func(all []string, row func(string) storeEntry) {
		slices.Sort(all)
		limit, _ := strconv.Atoi(q.Get("limit"))
		out := []storeEntry{}
		for _, n := range all {
			if n > q.Get("marker") && strings.HasPrefix(n, q.Get("prefix")) && len(out) < limit {
				out = append(out, row(n))
			}
		}
		_ = json.NewEncoder(w).Encode(out)
	}
	size := func(b string) (n int64) {
		for _, c := range s.buckets[b] {
			n += int64(len(c))
		}
		return n
	}
	switch len(names) {
	case 0:
		var all []string
		for n := range s.buckets {
			all = append(all, n)
		}
		page(all, func(n string) storeEntry {
			return storeEntry{Name: n, Count: int64(len(s.buckets[n])), Bytes: size(n)}
		})
	case 1:
		b := names[0]
		objs, ok := s.buckets[b]
		switch {
		case r.Method == "PUT" && ok:
			w.WriteHeader(202)
		case r.Method == "PUT":
			s.buckets[b] = map[string]string{}
			w.WriteHeader(201)
		case !ok:
			http.Error(w, "NoSuchBucket", 404)
		case r.Method == "HEAD":
			w.Header().Set("X-Container-Object-Count", strconv.Itoa(len(objs)))
			w.Header().Set("X-Container-Bytes-Used", strconv.FormatInt(size(b), 10))
			w.Header().Set("X-Container-Read", ".r:*")
			w.WriteHeader(204)
		case r.Method == "DELETE" && len(objs) > 0:
			http.Error(w, "BucketNotEmpty", 409)
		case r.Method == "DELETE":
			delete(s.buckets, b)
			w.WriteHeader(204)
		default:
			var all []string
			for n := range objs {
				all = append(all, n)
			}
			page(all, func(n string) storeEntry {
				return storeEntry{Name: n, Bytes: int64(len(objs[n])), LastModified: "2026-12-26T00:00:00"}
			})
		}
	default:
		b, o := names[0], names[1]
		content, ok := s.buckets[b][o]
		switch {
		case r.Method == "PUT":
			data, _ := io.ReadAll(r.Body)
			if r.Header.Get("ETag") != fmt.Sprintf("%x", md5.Sum(data)) {
				w.WriteHeader(422)
				return true
			}
			if ok && r.Header.Get("If-None-Match") == "*" {
				w.WriteHeader(412)
				return true
			}
			s.buckets[b][o] = string(data)
			w.WriteHeader(201)
		case !ok:
			http.Error(w, "NoSuchKey", 404)
		case r.Method == "DELETE":
			delete(s.buckets[b], o)
			w.WriteHeader(204)
		default:
			w.Header().Set("ETag", fmt.Sprintf("%x", md5.Sum([]byte(content))))
			w.Header().Set("Content-Length", strconv.Itoa(len(content)))
			if r.Method == "GET" {
				_, _ = io.WriteString(w, content)
			}
		}
	}
	return true
}

func (s *fakeStore) serveKeys(w http.ResponseWriter, r *http.Request, p string) {
	switch r.Method {
	case "GET":
		var cs []string
		for _, a := range s.keys {
			cs = append(cs, fmt.Sprintf(`{"access":%q,"secret":%q,"tenant_id":"p1"}`, a, s.secret))
		}
		fmt.Fprintf(w, `{"credentials":[%s]}`, strings.Join(cs, ","))
	case "POST":
		body, _ := io.ReadAll(r.Body)
		if string(body) != `{"tenant_id":"p1"}` {
			http.Error(w, "bad body", 400)
			return
		}
		s.keys = append(s.keys, "AK1")
		w.WriteHeader(201)
		fmt.Fprintf(w, `{"credential":{"access":"AK1","secret":%q,"tenant_id":"p1"}}`, s.secret)
	case "DELETE":
		a := p[strings.LastIndex(p, "/")+1:]
		s.keys = slices.DeleteFunc(s.keys, func(k string) bool { return k == a })
		w.WriteHeader(204)
	}
}

func osvmT(args ...string) (string, error) {
	return run(append([]string{"--cloud", "test"}, args...)...)
}

func mustOsvm(t *testing.T, args ...string) string {
	t.Helper()
	out, err := osvmT(args...)
	if err != nil {
		t.Fatalf("%v: %v\n%s", args, err, out)
	}
	return out
}

// refused runs args and wants an error holding want.
func refused(t *testing.T, want string, args ...string) error {
	t.Helper()
	out, err := osvmT(args...)
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("%v: error %v (output %q), want %q", args, err, out, want)
	}
	return err
}

func lowerPages(t *testing.T, size, pages int) {
	a, b := storagePage, maxStoragePages
	storagePage, maxStoragePages = size, pages
	t.Cleanup(func() { storagePage, maxStoragePages = a, b })
}

func inFile(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "in")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestBucketListShowCreate(t *testing.T) {
	_, s := newStore(t)
	lowerPages(t, 1, 10)
	s.buckets["b2"] = map[string]string{}
	s.buckets["a1"] = map[string]string{"o": "abc"}
	out := mustOsvm(t, "bucket", "list")
	if out != "bucket a1 objects=1 bytes=3\nbucket b2 objects=0 bytes=0\ntotal: 2 bucket(s)\n" {
		t.Fatalf("list: %q", out)
	}
	out = mustOsvm(t, "bucket", "show", "--name", "a1")
	for _, want := range []string{"bucket: a1\n", "objects: 1\n", "bytes: 3\n", "read-acl: .r:*\n", "/swift/v1/AUTH_p1/a1\n", "s3-endpoint: http://127.0.0.1:"} {
		if !strings.Contains(out, want) {
			t.Fatalf("show: %q lacks %q", out, want)
		}
	}
	if strings.Contains(out, "write-acl") {
		t.Fatalf("show prints an absent header: %q", out)
	}
	if out = mustOsvm(t, "bucket", "create", "--name", "new-one"); out != "created bucket new-one\n" {
		t.Fatalf("create: %q", out)
	}
	if out = mustOsvm(t, "bucket", "create", "--name", "Up_"); !strings.Contains(out, "not a strict S3 bucket name") {
		t.Fatalf("create: %q", out)
	}
	refused(t, "already exists", "bucket", "create", "--name", "a1")
	err := refused(t, "HTTP 404", "bucket", "show", "--name", "nope")
	if exitCodeOf(err) != 3 {
		t.Fatalf("exit %d", exitCodeOf(err))
	}
}

func TestS3Name(t *testing.T) {
	for n, want := range map[string]bool{
		"abc": true, "a-b.c9": true, "0ab": true, strings.Repeat("a", 63): true,
		"ab": false, strings.Repeat("a", 64): false, "-ab": false, "ab-": false, "aBc": false, "a_b": false,
	} {
		if s3Name(n) != want {
			t.Errorf("s3Name(%q) = %v", n, !want)
		}
	}
}

func TestStorageNamesRefusedBeforeSignIn(t *testing.T) {
	f, s := newStore(t)
	for want, args := range map[string][]string{
		"bucket name is required":            {"bucket", "show"},
		"cannot hold '/'":                    {"bucket", "create", "--name", "a/b"},
		"is a path segment":                  {"bucket", "delete", "--name", "..", "--confirm"},
		"control character":                  {"bucket", "show", "--name", "a\nb"},
		"not UTF-8":                          {"object", "list", "--bucket", "a\xff"},
		"longer than 255":                    {"bucket", "create", "--name", strings.Repeat("a", 256)},
		"object name is required":            {"object", "delete", "--bucket", "b"},
		"cannot start with '/'":              {"object", "delete", "--bucket", "b", "--name", "/x"},
		`path segment: "."`:                  {"object", "get", "--bucket", "b", "--name", ".", "--file", "f"},
		`path segment: "a/../../other/x"`:    {"object", "delete", "--bucket", "b", "--name", "a/../../other/x", "--confirm"},
		`path segment: "a/.."`:               {"object", "get", "--bucket", "b", "--name", "a/..", "--file", "f"},
		"longer than 1024":                   {"object", "put", "--bucket", "b", "--name", strings.Repeat("a", 1025), "--file", "f"},
		"--file is required":                 {"object", "put", "--bucket", "b", "--name", "o"},
		"--max-bytes must be positive":       {"object", "get", "--bucket", "b", "--name", "o", "--file", "f", "--max-bytes", "0"},
		"--out is required":                  {"s3key", "create"},
		"the key name is required":           {"s3key", "delete"},
		"bucket name cannot hold '/': \"/\"": {"object", "put", "--bucket", "/", "--name", "o", "--file", "f"},
	} {
		refused(t, want, args...)
	}
	if n := f.callCount("POST /v3/auth/tokens"); n != 0 || len(s.log) != 0 {
		t.Fatalf("signed in %d time(s), %v", n, s.log)
	}
}

func TestStorageSignInFailures(t *testing.T) {
	newStore(t)
	if _, err := run("bucket", "list"); err == nil || !strings.Contains(err.Error(), "--cloud is required") {
		t.Fatal(err)
	}
	f := newFake(t)
	refused(t, "no usable object-store service", "bucket", "list")
	f.denyAuth = true
	refused(t, "authenticate", "bucket", "list")
	refused(t, "authenticate", "s3key", "list")
}

func TestBucketDelete(t *testing.T) {
	_, s := newStore(t)
	lowerPages(t, 2, 10)
	s.buckets["b"] = map[string]string{"a": "1", "d/e": "2", "f g?#": "3", "mid/lead": "4", "x/..y/...": "5"}
	s.buckets["empty"] = map[string]string{}
	refused(t, "is not empty; --recursive", "bucket", "delete", "--name", "b", "--confirm")
	if out := mustOsvm(t, "bucket", "delete", "--name", "b", "--recursive"); out != "would delete bucket b and its 5 object(s); nothing deleted (add --confirm)\n" {
		t.Fatalf("plan: %q", out)
	}
	if out := mustOsvm(t, "bucket", "delete", "--name", "empty"); !strings.Contains(out, "its 0 object(s)") {
		t.Fatalf("plan: %q", out)
	}
	if d := s.requests("DELETE"); len(d) != 0 {
		t.Fatalf("deleted without --confirm: %v", d)
	}
	if out := mustOsvm(t, "bucket", "delete", "--name", "b", "--recursive", "--confirm"); out != "deleted bucket b (5 object(s))\n" {
		t.Fatalf("delete: %q", out)
	}
	if !slices.Contains(s.requests("DELETE"), "DELETE "+swiftRoot+"/b/x%2F..y%2F...") {
		t.Fatalf("an object name did not travel as one segment: %v", s.requests("DELETE"))
	}
	mustOsvm(t, "bucket", "delete", "--name", "empty", "--confirm")
	if len(s.buckets) != 0 {
		t.Fatalf("left %v", s.buckets)
	}
	refused(t, "HTTP 404", "bucket", "delete", "--name", "b", "--confirm")
}

func TestBucketDeleteRefusals(t *testing.T) {
	_, s := newStore(t)
	s.buckets["b"] = map[string]string{"o": "1"}
	fail := func(method, path string, code int, body string) {
		s.answer = func(w http.ResponseWriter, r *http.Request) bool {
			if r.Method != method || r.URL.EscapedPath() != path {
				return false
			}
			w.WriteHeader(code)
			fmt.Fprint(w, body)
			return true
		}
	}
	del := []string{"bucket", "delete", "--name", "b", "--recursive", "--confirm"}
	fail("GET", swiftRoot+"/b", 500, "boom")
	refused(t, "HTTP 500 boom", del...)
	fail("GET", swiftRoot+"/b", 200, "<html>")
	refused(t, "not a JSON listing", del...)
	fail("DELETE", swiftRoot+"/b/o", 403, "AccessDenied")
	refused(t, "0 object(s) already deleted", del...)
	// Swift lists nothing, yet the gateway holds S3 versions.
	fail("DELETE", swiftRoot+"/b", 409, "BucketNotEmpty")
	refused(t, "S3 object versions", del...)
	s.buckets["b"] = map[string]string{}
	fail("DELETE", swiftRoot+"/b", 403, "AccessDenied")
	if err := refused(t, "HTTP 403 AccessDenied", del...); strings.Contains(err.Error(), "S3 object") {
		t.Fatal(err)
	}
	for _, seg := range []string{".", "..", "a/../../other/x", "a/./b", "a/.."} {
		s.answer = nil
		s.buckets["b"] = map[string]string{seg: "1"}
		s.log = nil
		// A name that IS a dot segment, and one that only holds one.
		want := "holds a \".\" or \"..\" path segment and cannot be addressed safely"
		if seg == "." || seg == ".." {
			want = fmt.Sprintf("object %q cannot be addressed safely", seg)
		}
		refused(t, want, del...)
		if d := s.requests("DELETE"); len(d) != 0 {
			t.Fatalf("%q: %v", seg, d)
		}
	}
}

func TestListingBounds(t *testing.T) {
	_, s := newStore(t)
	lowerPages(t, 1, 2)
	s.buckets["b"] = map[string]string{"a": "", "b": "", "c": ""}
	refused(t, "more than 2 pages", "object", "list", "--bucket", "b")
	if n := len(s.requests("GET")); n != 2 {
		t.Fatalf("%d pages asked", n)
	}
	for _, body := range []string{`[{"name":"a"}]`, `[{"name":""}]`} {
		s.log = nil
		lowerPages(t, 1, 5)
		s.answer = func(w http.ResponseWriter, _ *http.Request) bool { fmt.Fprint(w, body); return true }
		refused(t, "does not advance", "bucket", "list")
	}
	s.answer = func(w http.ResponseWriter, _ *http.Request) bool { fmt.Fprint(w, "nope"); return true }
	refused(t, "not a JSON listing", "bucket", "list")
	s.answer = func(w http.ResponseWriter, _ *http.Request) bool { w.WriteHeader(204); return true }
	if out := mustOsvm(t, "bucket", "list"); out != "total: 0 bucket(s)\n" {
		t.Fatalf("%q", out)
	}
	s.answer = func(w http.ResponseWriter, _ *http.Request) bool {
		fmt.Fprint(w, "["+strings.Repeat(" ", maxAPIBody)+"]")
		return true
	}
	refused(t, "larger than the bound", "bucket", "list")
}

func TestStoreErrorIsClippedAndEscaped(t *testing.T) {
	_, s := newStore(t)
	s.answer = func(w http.ResponseWriter, _ *http.Request) bool {
		w.WriteHeader(500)
		fmt.Fprint(w, "\x1b[2J"+strings.Repeat("z", 900))
		return true
	}
	err := refused(t, `HTTP 500 \u001b[2Jzzz`, "bucket", "list")
	if len(err.Error()) > 300 || !strings.HasSuffix(err.Error(), "...") || exitCodeOf(err) != 1 {
		t.Fatalf("%d %q", exitCodeOf(err), err)
	}
}

func TestObjectListPutGetDelete(t *testing.T) {
	_, s := newStore(t)
	s.buckets["b"] = map[string]string{}
	in := inFile(t, "hello")
	out := mustOsvm(t, "object", "put", "--bucket", "b", "--name", "dir/x y", "--file", in)
	if out != "put object \"dir/x y\" bytes=5 md5=5d41402abc4b2a76b9719d911017c592\n" || s.buckets["b"]["dir/x y"] != "hello" {
		t.Fatalf("%q %v", out, s.buckets)
	}
	mustOsvm(t, "object", "put", "--bucket", "b", "--name", "z", "--file", inFile(t, ""))
	out = mustOsvm(t, "object", "list", "--bucket", "b", "--prefix", "dir/")
	if out != "object \"dir/x y\" bytes=5 modified=2026-12-26T00:00:00\ntotal: 1 object(s)\n" {
		t.Fatalf("%q", out)
	}
	refused(t, "--overwrite replaces it", "object", "put", "--bucket", "b", "--name", "z", "--file", in)
	if s.buckets["b"]["z"] != "" {
		t.Fatal("overwritten")
	}
	mustOsvm(t, "object", "put", "--bucket", "b", "--name", "z", "--file", in, "--overwrite")
	if s.buckets["b"]["z"] != "hello" {
		t.Fatal("not overwritten")
	}
	dst := filepath.Join(t.TempDir(), "out")
	out = mustOsvm(t, "object", "get", "--bucket", "b", "--name", "dir/x y", "--file", dst, "--max-bytes", "5")
	got, err := os.ReadFile(dst)
	if err != nil || string(got) != "hello" || !strings.Contains(out, "bytes=5 md5-verified=true") {
		t.Fatalf("%q %q %v", got, out, err)
	}
	if st, _ := os.Stat(dst); st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", st.Mode())
	}
	refused(t, "already exists", "object", "get", "--bucket", "b", "--name", "z", "--file", dst)
	if e, _ := os.ReadDir(filepath.Dir(dst)); len(e) != 1 {
		t.Fatalf("temporary file left: %v", e)
	}
	if out = mustOsvm(t, "object", "delete", "--bucket", "b", "--name", "z"); out != "would delete object z (5 bytes) from b; nothing deleted (add --confirm)\n" {
		t.Fatalf("%q", out)
	}
	if _, ok := s.buckets["b"]["z"]; !ok {
		t.Fatal("deleted without --confirm")
	}
	mustOsvm(t, "object", "delete", "--bucket", "b", "--name", "z", "--confirm")
	if _, ok := s.buckets["b"]["z"]; ok {
		t.Fatal("not deleted")
	}
	refused(t, "HTTP 404", "object", "delete", "--bucket", "b", "--name", "z", "--confirm")
	refused(t, "HTTP 404", "object", "list", "--bucket", "nope")
}

func TestObjectPutRefusals(t *testing.T) {
	_, s := newStore(t)
	s.buckets["b"] = map[string]string{}
	in := inFile(t, "hello")
	put := func(file string, more ...string) []string {
		return append([]string{"object", "put", "--bucket", "b", "--name", "o", "--file", file}, more...)
	}
	refused(t, "no such file", put(in+".none")...)
	refused(t, "not a regular file", put(t.TempDir())...)
	refused(t, "not a regular file", put(os.DevNull)...)
	refused(t, "over the bound of 4", put(in, "--max-bytes", "4")...)
	big := inFile(t, "")
	if err := os.Truncate(big, maxSinglePut+1); err != nil {
		t.Fatal(err)
	}
	refused(t, "over the bound of 5368709120", put(big, "--max-bytes", "9000000000")...)
	if len(s.log) != 0 {
		t.Fatalf("asked the store: %v", s.log)
	}
	s.answer = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == "HEAD" {
			w.WriteHeader(403)
			return true
		}
		return false
	}
	refused(t, "HTTP 403", put(in)...)
	if p := s.requests("PUT"); len(p) != 0 {
		t.Fatalf("wrote after an unread check: %v", p)
	}
	s.answer = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == "PUT" {
			w.WriteHeader(413)
			fmt.Fprint(w, "QuotaExceeded")
			return true
		}
		return false
	}
	refused(t, "HTTP 413 QuotaExceeded", put(in)...)
	// another writer got there between the HEAD and the PUT
	s.answer = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == "HEAD" {
			s.buckets["b"]["o"] = "theirs"
			w.WriteHeader(404)
			return true
		}
		return false
	}
	refused(t, "HTTP 412", put(in)...)
}

// RADOS Gateway's Swift PUT does not read If-None-Match: a writer between the
// HEAD and the PUT is replaced. This records that known limit.
func TestObjectPutIsNotAtomicWhereTheHeaderIsIgnored(t *testing.T) {
	_, s := newStore(t)
	s.buckets["b"] = map[string]string{}
	s.answer = func(w http.ResponseWriter, r *http.Request) bool {
		switch r.Method {
		case "HEAD":
			s.buckets["b"]["o"] = "theirs"
			w.WriteHeader(404)
		case "PUT":
			data, _ := io.ReadAll(r.Body)
			s.buckets["b"]["o"] = string(data)
			w.WriteHeader(201)
		}
		return true
	}
	mustOsvm(t, "object", "put", "--bucket", "b", "--name", "o", "--file", inFile(t, "mine"))
	if s.buckets["b"]["o"] != "mine" {
		t.Fatal(s.buckets)
	}
}

type tripFunc func(*http.Request) (*http.Response, error)

func (f tripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// An error answer to a download is read whole by gophercloud: it stays
// bounded. Only a 200 is the object, bounded by --max-bytes instead.
func TestObjectGetBoundsAnErrorAnswer(t *testing.T) {
	r, err := http.NewRequestWithContext(context.WithValue(context.Background(), transferKey{}, true), "GET", "http://store", nil)
	if err != nil {
		t.Fatal(err)
	}
	for code, whole := range map[int]bool{200: true, 206: false, 403: false, 502: false} {
		resp, err := storageTransport{tripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(strings.Repeat("x", maxAPIBody+1)))}, nil
		})}.RoundTrip(r)
		if err != nil {
			t.Fatal(err)
		}
		n, err := io.Copy(io.Discard, resp.Body)
		if whole != (n == int64(maxAPIBody+1) && err == nil) || !whole && n > int64(maxAPIBody) {
			t.Fatalf("%d: %d bytes read, %v", code, n, err)
		}
	}
}

func TestObjectGetRefusals(t *testing.T) {
	_, s := newStore(t)
	s.buckets["b"] = map[string]string{"o": "hello"}
	dir := t.TempDir()
	dst := filepath.Join(dir, "out")
	get := func(more ...string) []string {
		return append([]string{"object", "get", "--bucket", "b", "--name", "o", "--file", dst}, more...)
	}
	none := func() {
		t.Helper()
		if e, _ := os.ReadDir(dir); len(e) != 0 {
			t.Fatalf("files left: %v", e)
		}
	}
	refused(t, "it holds 5 bytes, over --max-bytes 4", get("--max-bytes", "4")...)
	none()
	refused(t, "HTTP 404", "object", "get", "--bucket", "b", "--name", "nope", "--file", dst)
	none()
	answer := func(hdr map[string]string, body string) {
		s.answer = func(w http.ResponseWriter, _ *http.Request) bool {
			for k, v := range hdr {
				w.Header().Set(k, v)
			}
			if _, chunked := hdr["X-Chunked"]; chunked {
				w.(http.Flusher).Flush()
			}
			_, _ = io.WriteString(w, body)
			return true
		}
	}
	// no announced length: the reader is the bound
	answer(map[string]string{"X-Chunked": "1"}, "0123456789")
	refused(t, "it is over --max-bytes 4", get("--max-bytes", "4")...)
	none()
	answer(map[string]string{"Content-Length": "9"}, "abc")
	refused(t, "unexpected EOF", get()...)
	none()
	answer(map[string]string{"ETag": strings.Repeat("0", 32)}, "hello")
	refused(t, "does not match its ETag", get()...)
	none()
	for _, h := range []map[string]string{
		{"ETag": strings.Repeat("0", 32), "X-Object-Manifest": "c/p"},
		{"ETag": strings.Repeat("0", 32), "X-Static-Large-Object": "True"},
		{"ETag": `"` + strings.Repeat("0", 32) + `-2"`},
		{"ETag": "abcd"},
		{"X-Chunked": "1"},
	} {
		answer(h, "hello")
		out := mustOsvm(t, get("--max-bytes", "9223372036854775807")...)
		if !strings.Contains(out, "bytes=5 md5-verified=false") {
			t.Fatalf("%v: %q", h, out)
		}
		if err := os.Remove(dst); err != nil {
			t.Fatal(err)
		}
	}
	// a stored Content-Encoding is content, not a transfer to undo
	answer(map[string]string{"Content-Encoding": "gzip"}, "not really gzip")
	mustOsvm(t, get()...)
	if b, _ := os.ReadFile(dst); string(b) != "not really gzip" {
		t.Fatalf("%q", b)
	}
	_ = os.Remove(dst)
	// a content larger than an API answer may be is still a transfer
	answer(nil, strings.Repeat("a", maxAPIBody+1))
	mustOsvm(t, get()...)
	_ = os.Remove(dst)
	// the destination appears while the content arrives
	s.answer = func(w http.ResponseWriter, _ *http.Request) bool {
		_ = os.WriteFile(dst, []byte("mine"), 0o600)
		_, _ = io.WriteString(w, "theirs")
		return true
	}
	refused(t, "file exists", get()...)
	if b, _ := os.ReadFile(dst); string(b) != "mine" {
		t.Fatalf("replaced: %q", b)
	}
	s.answer = nil
	s.log = nil
	refused(t, "not a directory", "object", "get", "--bucket", "b", "--name", "o", "--file", filepath.Join(dst, "x"))
	if g := s.requests("GET"); len(g) != 0 {
		t.Fatalf("asked for content with an unusable --file: %v", g)
	}
	refused(t, "no such file", "object", "get", "--bucket", "b", "--name", "o", "--file", filepath.Join(dir, "no", "x"))
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// net/http reports a short body itself. The check behind it is for a transport
// that does not, so it is driven by one.
func TestObjectGetShortBodyWithoutTransportError(t *testing.T) {
	s := &storage{obj: &gophercloud.ServiceClient{Endpoint: "http://gateway/", ProviderClient: &gophercloud.ProviderClient{
		HTTPClient: http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Header: http.Header{}, ContentLength: 9,
				Body: io.NopCloser(strings.NewReader("abc")), Request: r}, nil
		})},
	}}}
	dst := filepath.Join(t.TempDir(), "out")
	err := objectGet(context.Background(), s, "b", "o", dst, 100, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "3 bytes received of 9") {
		t.Fatal(err)
	}
	if _, err := os.Lstat(dst); err == nil {
		t.Fatal("a truncated file was kept")
	}
}

// swap sets *p to v until the test ends.
func swap[T any](t *testing.T, p *T, v T) {
	t.Helper()
	old := *p
	*p = v
	t.Cleanup(func() { *p = old })
}

func TestObjectGetKeepsNothingWhenTheCloseFails(t *testing.T) {
	_, s := newStore(t)
	s.buckets["b"] = map[string]string{"o": "hello"}
	swap(t, &closeTemp, func(f *os.File) error { _ = f.Close(); return errors.New("close refused") })
	dir := t.TempDir()
	refused(t, "close refused", "object", "get", "--bucket", "b", "--name", "o", "--file", filepath.Join(dir, "out"))
	if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
		t.Fatal(left, err)
	}
}

func TestObjectDeleteStopsAtARefusal(t *testing.T) {
	_, s := newStore(t)
	s.buckets["b"] = map[string]string{"o": "hello"}
	del := []string{"object", "delete", "--bucket", "b", "--name"}
	// a dry run of an object that is not there announces no deletion
	refused(t, "HTTP 404", append(del, "nope")...)
	s.answer = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != "DELETE" {
			return false
		}
		w.WriteHeader(403)
		return true
	}
	refused(t, "HTTP 403", append(del, "o", "--confirm")...)
}

func TestS3KeyNeedsAUserAndAProject(t *testing.T) {
	f, s := newStore(t)
	p := filepath.Join(t.TempDir(), "cred")
	create := []string{"s3key", "create", "--out", p}
	token := func(without string) {
		body := strings.Replace(f.token(), without, "", 1)
		if body == f.token() {
			t.Fatalf("the token holds no %s", without)
		}
		f.garbled["POST /v3/auth/tokens"] = body
	}
	for _, without := range []string{`"user":{"id":"u1"},`, `"id":"u1"`} {
		token(without)
		refused(t, "does not say which user", "s3key", "list")
	}
	token(`"project":{"id":"p1","name":"demo"},`)
	refused(t, "not scoped to a project", create...)
	if _, err := os.Lstat(p); err == nil || len(s.requests("POST")) != 0 {
		t.Fatal("a key or a file was made without a project", s.log)
	}
}

func TestS3KeyRefusesAnUnknownSignIn(t *testing.T) {
	_, s := newStore(t)
	swap(t, &authResult, func(*gophercloud.ProviderClient) gophercloud.AuthResult { return nil })
	refused(t, "not a Keystone v3", "s3key", "list")
	if len(s.log) != 0 {
		t.Fatal(s.log)
	}
}

func TestS3KeyWithoutAnIdentityClient(t *testing.T) {
	_, s := newStore(t)
	swap(t, &newIdentity, func(*gophercloud.ProviderClient, gophercloud.EndpointOpts) (*gophercloud.ServiceClient, error) {
		return nil, errors.New("no identity endpoint")
	})
	refused(t, "no identity endpoint", "s3key", "list")
	if len(s.log) != 0 {
		t.Fatal(s.log)
	}
}

func TestS3KeyCreateDeletesAKeyItCannotKeep(t *testing.T) {
	_, s := newStore(t)
	p := filepath.Join(t.TempDir(), "cred")
	fails := func(want string) {
		t.Helper()
		s.log = nil
		refused(t, want, "s3key", "create", "--out", p)
		if _, err := os.Lstat(p); err == nil || len(s.keys) != 0 || len(s.requests("DELETE")) != 1 {
			t.Fatal("key or file left behind", s.keys, s.log)
		}
	}
	t.Run("write", func(t *testing.T) {
		swap(t, &credWriter, func(*os.File) io.Writer { return failingWriter{} })
		fails("write refused")
	})
	t.Run("sync", func(t *testing.T) {
		swap(t, &syncCred, func(*os.File) error { return errors.New("sync refused") })
		fails("sync refused")
	})
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("write refused") }

func TestS3EndpointOfAnUnparsableEndpoint(t *testing.T) {
	s := &storage{obj: &gophercloud.ServiceClient{Endpoint: "http://%zz"}}
	if got := s.s3Endpoint(); got != "" {
		t.Fatalf("%q", got)
	}
}

func TestBucketCreateAndDeleteStopAtARefusal(t *testing.T) {
	_, s := newStore(t)
	s.buckets["b"] = map[string]string{}
	s.answer = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != "PUT" && r.Method != "HEAD" {
			return false
		}
		w.WriteHeader(map[string]int{"PUT": 500, "HEAD": 403}[r.Method])
		return true
	}
	refused(t, "HTTP 500", "bucket", "create", "--name", "new")
	refused(t, "HTTP 403", "bucket", "delete", "--name", "b", "--confirm")
	if d := s.requests("DELETE"); len(d) != 0 {
		t.Fatalf("deleted after an unread check: %v", d)
	}
}

// failingBody is a file that cannot be read, or cannot be rewound.
type failingBody struct{ read, seek error }

func (b failingBody) Read([]byte) (int, error) {
	if b.read != nil {
		return 0, b.read
	}
	return 0, io.EOF
}

func (b failingBody) Seek(int64, int) (int64, error) { return 0, b.seek }

func TestObjectPutUnreadableFile(t *testing.T) {
	_, s := newStore(t)
	s.buckets["b"] = map[string]string{}
	in := inFile(t, "hello")
	put := []string{"object", "put", "--bucket", "b", "--name", "o", "--file", in}
	stat, body := statOpen, uploadBody
	t.Cleanup(func() { statOpen, uploadBody = stat, body })

	statOpen = func(*os.File) (os.FileInfo, error) { return nil, errors.New("stat refused") }
	refused(t, "stat refused", put...)
	statOpen = stat
	for want, b := range map[string]failingBody{
		"read refused": {read: errors.New("read refused")},
		"seek refused": {seek: errors.New("seek refused")},
	} {
		uploadBody = func(*os.File, int64) io.ReadSeeker { return b }
		refused(t, want, put...)
	}
	uploadBody = body
	if len(s.log) != 0 {
		t.Fatalf("asked the store: %v", s.log)
	}
	// root opens a file whatever its mode
	if os.Geteuid() == 0 {
		return
	}
	if err := os.Chmod(in, 0); err != nil {
		t.Fatal(err)
	}
	refused(t, "permission denied", put...)
}

func TestS3Key(t *testing.T) {
	_, s := newStore(t)
	s.keys = []string{"OLD"}
	out := mustOsvm(t, "s3key", "list")
	if out != "s3key access=OLD project=p1\ntotal: 1 key(s); secrets are not shown\n" {
		t.Fatalf("%q", out)
	}
	p := filepath.Join(t.TempDir(), "cred")
	out = mustOsvm(t, "s3key", "create", "--out", p)
	if strings.Contains(out, s.secret) || !strings.Contains(out, "access=AK1") {
		t.Fatalf("%q", out)
	}
	b, err := os.ReadFile(p)
	if err != nil || !strings.HasPrefix(string(b), "# S3 endpoint: http://127.0.0.1:") ||
		!strings.HasSuffix(string(b), "\n[default]\naws_access_key_id = AK1\naws_secret_access_key = SEKRIT0123\n") {
		t.Fatalf("%q %v", b, err)
	}
	if st, _ := os.Stat(p); st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", st.Mode())
	}
	s.log = nil
	refused(t, "--out", "s3key", "create", "--out", p)
	if len(s.requests("POST")) != 0 {
		t.Fatal("a key was made with nowhere to go")
	}
	if out = mustOsvm(t, "s3key", "delete", "--access", "AK1"); !strings.Contains(out, "would delete s3key access=AK1 project=p1") || len(s.keys) != 2 {
		t.Fatalf("%q %v", out, s.keys)
	}
	mustOsvm(t, "s3key", "delete", "--access", "AK1", "--confirm")
	if !slices.Equal(s.keys, []string{"OLD"}) {
		t.Fatal(s.keys)
	}
	s.log = nil
	if e := refused(t, "no key \"NOPE\"", "s3key", "delete", "--access", "NOPE", "--confirm"); exitCodeOf(e) != 3 || len(s.requests("DELETE")) != 0 {
		t.Fatal(e)
	}
}

func TestS3KeyFailuresKeepNoSecretAndNoFile(t *testing.T) {
	_, s := newStore(t)
	p := filepath.Join(t.TempDir(), "cred")
	create := []string{"s3key", "create", "--out", p}
	answer := func(method string, code int, body string) {
		s.answer = func(w http.ResponseWriter, r *http.Request) bool {
			if r.Method != method {
				return false
			}
			w.WriteHeader(code)
			fmt.Fprint(w, body)
			return true
		}
	}
	check := func(want string, args ...string) string {
		t.Helper()
		err := refused(t, want, args...)
		if strings.Contains(err.Error(), "SEKRIT") {
			t.Fatalf("secret in the error: %v", err)
		}
		if _, e := os.Lstat(p); e == nil {
			t.Fatal("file left behind")
		}
		return err.Error()
	}
	// a 200 where 201 is due: the answer holds a secret and is not quoted
	answer("POST", 200, `{"credential":{"access":"A","secret":"SEKRIT"}}`)
	check("create key: HTTP 200", create...)
	check("a key may exist, see `s3key list`", create...)
	answer("POST", 201, `SEKRIT`)
	// this error already points to the listing: the hint is not added twice
	if msg := check("not the expected JSON", create...); strings.Contains(msg, "may exist") {
		t.Fatalf("hint added twice: %s", msg)
	}
	s.log = nil
	answer("POST", 201, `{"credential":{"access":"A","secret":"SEKRIT\nx"}}`)
	check("the new key was deleted", create...)
	if d := s.requests("DELETE"); len(d) != 1 || !strings.HasSuffix(d[0], "/OS-EC2/A") {
		t.Fatalf("%v", d)
	}
	s.log = nil
	answer("POST", 201, `{"credential":{"access":"A B","secret":"SEKRIT"}}`)
	check("see `s3key list`", create...)
	if d := s.requests("DELETE"); len(d) != 0 {
		t.Fatalf("%v", d)
	}
	s.answer = func(w http.ResponseWriter, r *http.Request) bool {
		w.WriteHeader(map[string]int{"POST": 201, "DELETE": 500}[r.Method])
		fmt.Fprint(w, `{"credential":{"access":"A","secret":""}}`)
		return true
	}
	check("the key A is left behind: delete key: HTTP 500", create...)
	answer("GET", 200, `SEKRIT`)
	check("not the expected JSON", "s3key", "list")
	answer("GET", 403, `SEKRIT`)
	check("list keys: HTTP 403", "s3key", "list")
	check("list keys: HTTP 403", "s3key", "delete", "--access", "A")
	s.answer = nil
	s.keys = []string{"A"}
	answer("DELETE", 403, `SEKRIT`)
	check("delete key: HTTP 403", "s3key", "delete", "--access", "A", "--confirm")
}

func TestPlainToken(t *testing.T) {
	for v, want := range map[string]bool{"a1+/=": true, "": false, "a b": false, "a\n": false, "é": false, "a\x7f": false} {
		if plainToken(v) != want {
			t.Errorf("plainToken(%q) = %v", v, !want)
		}
	}
}
