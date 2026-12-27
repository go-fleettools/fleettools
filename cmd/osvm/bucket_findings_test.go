package main

import (
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// redirecting answers every request of this method with a redirect of this code
// to a same-origin URL that answers 200.
func redirecting(method string, code int) func(http.ResponseWriter, *http.Request) bool {
	return func(w http.ResponseWriter, r *http.Request) bool {
		if strings.HasSuffix(r.URL.Path, "/landing") {
			_, _ = io.WriteString(w, `{}`)
			return true
		}
		if r.Method != method {
			return false
		}
		target := swiftRoot + "/landing"
		if strings.HasPrefix(r.URL.Path, "/v3/users/") {
			target = "/v3/users/u/landing"
		}
		http.Redirect(w, r, target, code)
		return true
	}
}

func TestRedirectedWriteIsRefused(t *testing.T) {
	for _, code := range []int{301, 302, 303, 307, 308} {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			_, s := newStore(t)
			s.buckets["full"] = map[string]string{"o": "x"}
			s.buckets["empty"] = map[string]string{}
			s.keys = []string{"AK0"}
			in := inFile(t, "data")
			out := filepath.Join(t.TempDir(), "cred")
			for _, c := range []struct {
				method string
				args   []string
			}{
				{"DELETE", []string{"object", "delete", "--bucket", "full", "--name", "o", "--confirm"}},
				{"DELETE", []string{"bucket", "delete", "--name", "empty", "--confirm"}},
				{"DELETE", []string{"bucket", "delete", "--name", "full", "--recursive", "--confirm"}},
				{"DELETE", []string{"s3key", "delete", "--access", "AK0", "--confirm"}},
				{"PUT", []string{"bucket", "create", "--name", "new"}},
				{"PUT", []string{"object", "put", "--bucket", "full", "--name", "p", "--file", in, "--overwrite"}},
				{"POST", []string{"s3key", "create", "--out", out}},
			} {
				if c.method == "POST" {
					// The sign-in is a POST too, but is not served by the store.
					s.answer = redirecting("POST", code)
				} else {
					s.answer = redirecting(c.method, code)
				}
				refused(t, "HTTP "+strconv.Itoa(code), c.args...)
			}
			for _, l := range s.log {
				if strings.Contains(l, "landing") {
					t.Fatalf("a redirect of a write was followed: %v", s.log)
				}
			}
		})
	}
}

func TestRedirectedReadIsFollowed(t *testing.T) {
	_, s := newStore(t)
	s.answer = func(w http.ResponseWriter, r *http.Request) bool {
		if strings.HasSuffix(r.URL.Path, "/landing") {
			_, _ = io.WriteString(w, `[]`)
			return true
		}
		http.Redirect(w, r, swiftRoot+"/landing", http.StatusFound)
		return true
	}
	if out := mustOsvm(t, "bucket", "list"); !strings.Contains(out, "total: 0 bucket(s)") {
		t.Fatal(out)
	}
}

func TestRedirectLimitOfReads(t *testing.T) {
	get, err := http.NewRequest(http.MethodGet, "http://x", nil)
	if err != nil {
		t.Fatal(err)
	}
	via := []*http.Request{get, get, get, get, get, get, get, get, get}
	if err := noWriteRedirect(get, via); err != nil {
		t.Fatal(err)
	}
	if err := noWriteRedirect(get, append(via, get)); err == nil {
		t.Fatal("the tenth redirect of a read was followed")
	}
}

func TestDeleteAnswering200IsNotDeleted(t *testing.T) {
	_, s := newStore(t)
	s.buckets["full"] = map[string]string{"o": "x"}
	s.buckets["empty"] = map[string]string{}
	s.answer = func(w http.ResponseWriter, r *http.Request) bool { return r.Method == "DELETE" }
	for _, args := range [][]string{
		{"object", "delete", "--bucket", "full", "--name", "o", "--confirm"},
		{"bucket", "delete", "--name", "empty", "--confirm"},
		{"bucket", "delete", "--name", "full", "--recursive", "--confirm"},
	} {
		refused(t, "HTTP 200", args...)
	}
}

func TestEmptySegmentIsRefused(t *testing.T) {
	_, s := newStore(t)
	refused(t, "empty path segment", "object", "delete", "--bucket", "b1", "--name", "a//b", "--confirm")
	refused(t, "empty path segment", "object", "get", "--bucket", "b1", "--name", "a//", "--file", filepath.Join(t.TempDir(), "o"))
	if len(s.log) != 0 {
		t.Fatalf("a request was made: %v", s.log)
	}
	s.buckets["b1"] = map[string]string{"a//b": "x"}
	refused(t, `holds an empty path segment`, "bucket", "delete", "--name", "b1", "--recursive", "--confirm")
	if d := s.requests("DELETE"); len(d) != 0 {
		t.Fatalf("deleted: %v", d)
	}
}

func TestObjectGetWithoutHardLinksStopsBeforeTheTransfer(t *testing.T) {
	_, s := newStore(t)
	s.buckets["b1"] = map[string]string{"o": "content"}
	// A wrong ETag: a transfer that went on would be refused for that instead.
	s.answer = func(w http.ResponseWriter, r *http.Request) bool {
		w.Header().Set("ETag", "00000000000000000000000000000000")
		_, _ = io.WriteString(w, "content")
		return true
	}
	swap(t, &linkFile, func(_, _ string) error { return errors.New("operation not supported") })
	dir := t.TempDir()
	refused(t, "takes no hard link", "object", "get", "--bucket", "b1", "--name", "o", "--file", filepath.Join(dir, "o"))
	left, err := os.ReadDir(dir)
	if err != nil || len(left) != 0 {
		t.Fatalf("left behind: %v %v", left, err)
	}
}

func TestObjectGetLeavesNoProbe(t *testing.T) {
	_, s := newStore(t)
	s.buckets["b1"] = map[string]string{"o": "content"}
	dir := t.TempDir()
	mustOsvm(t, "object", "get", "--bucket", "b1", "--name", "o", "--file", filepath.Join(dir, "o"))
	left, err := os.ReadDir(dir)
	if err != nil || len(left) != 1 {
		t.Fatalf("left in the directory: %v %v", left, err)
	}
}

// A name which stops a recursive delete stops it before the first DELETE, and
// the dry run says so too.
func TestRecursiveDeleteChecksEveryNameFirst(t *testing.T) {
	_, s := newStore(t)
	lowerPages(t, 1, 10)
	for name, want := range map[string]string{
		"z/..":  "path segment",
		"z//x":  "empty path segment",
		"~/x//": "empty path segment",
		"/lead": `starts with "/"`,
	} {
		// Pages of one name: "a" is listed before some of the bad ones.
		s.buckets["b"] = map[string]string{name: "1", "a": "2"}
		s.log = nil
		refused(t, want, "bucket", "delete", "--name", "b", "--recursive")
		refused(t, "(nothing deleted)", "bucket", "delete", "--name", "b", "--recursive", "--confirm")
		if d := s.requests("DELETE"); len(d) != 0 {
			t.Fatalf("%q: deleted %v", name, d)
		}
	}
}

// Past the listing's page bound the names are not all checked: it says so, and
// the delete goes on as far as the bound.
func TestRecursiveDeletePastThePageBound(t *testing.T) {
	_, s := newStore(t)
	lowerPages(t, 1, 2)
	s.buckets["b"] = map[string]string{"a": "1", "b": "2", "c": "3"}
	out := mustOsvm(t, "bucket", "delete", "--name", "b", "--recursive")
	if !strings.Contains(out, "only the names of the first 2 pages were checked") || !strings.Contains(out, "nothing deleted") {
		t.Fatalf("plan: %q", out)
	}
	refused(t, "2 object(s) already deleted): list: more than 2 pages", "bucket", "delete", "--name", "b", "--recursive", "--confirm")
}
