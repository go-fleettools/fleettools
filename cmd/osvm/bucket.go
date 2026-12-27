package main

// Buckets and objects through the Swift API of the object store, and the EC2
// keys an S3 client needs for the same buckets.
//
// The store these verbs are written for is Ceph RADOS Gateway, which serves
// both APIs, not a Swift proxy. Read 2026-12-26:
//   - https://docs.ceph.com/en/latest/radosgw/ : "The S3 API and the Swift API
//     share a common namespace."
//   - https://docs.ceph.com/en/latest/radosgw/swift/containerops/ : container
//     names are under 256 bytes without '/'; PUT of an existing own container
//     answers 202; a listing holds at most 10000 names (marker, limit, prefix);
//     only an empty container is deleted.
//   - https://docs.ceph.com/en/latest/radosgw/swift/objectops/ : PUT replaces;
//     ETag is the MD5 of the content.
//   - https://docs.ceph.com/en/latest/radosgw/keystone/ : S3 requests are
//     authenticated against Keystone EC2 credentials when the gateway sets
//     rgw_s3_auth_use_keystone.
//   - https://docs.openstack.org/api-ref/object-store/ : container DELETE is
//     204, 409 when not empty; listings page with limit and marker.
//   - gophercloud v2.16.0 openstack/identity/v3/ec2credentials:
//     /v3/users/{user_id}/credentials/OS-EC2, tenant_id, 201 on create.
//     Its calls are not used here: they decode and quote whole answers, which
//     hold secrets.
//   - https://github.com/ceph/ceph/blob/main/src/common/options/rgw.yaml.in :
//     rgw_max_put_size defaults to 5_G.

import (
	"context"
	"crypto/md5" //nolint:gosec // the store's ETag is MD5: transfer integrity, not authentication
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/gophercloud/gophercloud/v2"
	"github.com/gophercloud/gophercloud/v2/openstack"
	"github.com/gophercloud/gophercloud/v2/openstack/identity/v3/tokens"
	"github.com/spf13/cobra"
)

const (
	maxContainerName = 255
	maxObjectName    = 1024
	// defaultMaxBytes bounds one transfer unless --max-bytes says otherwise;
	// maxSinglePut is the gateway's default rgw_max_put_size (5 GiB): a larger
	// object needs a multipart upload, which these verbs do not do.
	defaultMaxBytes = int64(1) << 30
	maxSinglePut    = int64(5) << 30
)

// storagePage is the names asked for per listing request and maxStoragePages the
// requests one listing may take. storagePage keeps the worst answer (long,
// escaped names) under maxAPIBody. Variables so that a test can lower them.
var (
	storagePage     = 500
	maxStoragePages = 2000
)

// transferKey marks a request whose 200 answer is an object's content, bounded
// by its reader (--max-bytes) instead of by maxAPIBody. Any other status is an
// error text, which gophercloud reads whole: it keeps the bound.
type transferKey struct{}

type storageTransport struct{ next http.RoundTripper }

func (t storageTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := t.next.RoundTrip(r)
	if err == nil && resp.Body != nil && (r.Context().Value(transferKey{}) == nil || resp.StatusCode != http.StatusOK) {
		resp.Body = &limitedBody{ReadCloser: resp.Body, left: maxAPIBody}
	}
	return resp, err
}

type storage struct {
	c   *clients
	obj *gophercloud.ServiceClient
}

func connectStorage(ctx context.Context, cloud string) (*storage, error) {
	if cloud == "" {
		return nil, errors.New("--cloud is required")
	}
	base := http.DefaultTransport.(*http.Transport).Clone()
	// A stored "Content-Encoding: gzip" object must arrive as it is stored.
	base.DisableCompression = true
	base.ResponseHeaderTimeout = requestTimeout
	c, err := connectWith(ctx, cloud, &http.Client{Transport: storageTransport{base}, CheckRedirect: noWriteRedirect})
	if err != nil {
		return nil, err
	}
	obj, err := openstack.NewObjectStorageV1(c.provider, gophercloud.EndpointOpts{})
	if err != nil {
		return nil, fmt.Errorf("the catalog of %q has no usable object-store service: %w", cloud, err)
	}
	return &storage{c: c, obj: obj}, nil
}

// noWriteRedirect never follows the redirect of a write: after 301, 302 or 303
// net/http sends a GET instead, whose 200 would read as "deleted" or "created"
// while nothing was. The redirect answer itself is returned, and refused as any
// unexpected status. Reads keep the default limit of net/http.
func noWriteRedirect(_ *http.Request, via []*http.Request) error {
	switch via[0].Method {
	case http.MethodPut, http.MethodPost, http.MethodDelete:
		return http.ErrUseLastResponse
	}
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	return nil
}

// s3Endpoint is the gateway host of the Swift endpoint: RADOS Gateway serves S3
// at its root. Derived, not read from the catalog.
func (s *storage) s3Endpoint() string {
	// A value, not url.Parse's nil pointer: without the refusal the answer is
	// wrong rather than a crash.
	var u url.URL
	err := u.UnmarshalBinary([]byte(s.obj.Endpoint))
	if err != nil {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// url builds a request URL from unescaped names. Every name is one escaped
// segment ('/' of an object name travels as %2F). That does not protect against
// a proxy that decodes the path and then cleans it, so names holding a "." or
// ".." segment are refused as well (hasDotSegment).
func (s *storage) url(query url.Values, names ...string) string {
	u := strings.TrimSuffix(s.obj.Endpoint, "/")
	for _, n := range names {
		u += "/" + url.PathEscape(n)
	}
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	return u
}

// call does one request whose answer, if any, is read here and bounded.
func (s *storage) call(ctx context.Context, method, u string, hdr map[string]string, ok ...int) (*http.Response, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	// The Swift API documents 204 for a DELETE: a 200, which callers may list,
	// is not taken as "deleted".
	if method == http.MethodDelete {
		ok = slices.DeleteFunc(ok, func(code int) bool { return code == http.StatusOK })
	}
	resp, err := s.obj.Request(ctx, method, u, &gophercloud.RequestOpts{OkCodes: ok, MoreHeaders: hdr, KeepResponseBody: true})
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	return resp, body, err
}

// statusOf is the HTTP status of a refused request, 0 when there was none.
func statusOf(err error) int {
	var e gophercloud.ErrUnexpectedResponseCode
	if errors.As(err, &e) {
		return e.Actual
	}
	return 0
}

// storeError renders a gateway refusal: the status and the clipped answer, which
// is where the gateway names its error (BucketAlreadyExists, QuotaExceeded).
// Never use it for a credential call, whose answer can hold a secret.
func storeError(what string, err error) error {
	var e gophercloud.ErrUnexpectedResponseCode
	if !errors.As(err, &e) {
		return fmt.Errorf("%s: %w", what, err)
	}
	b := strings.TrimSpace(string(e.Body))
	if len(b) > 200 {
		b = b[:200] + "..."
	}
	out := fmt.Errorf("%s: HTTP %d %s", what, e.Actual, cleanText(b))
	if e.Actual == http.StatusNotFound {
		return &exitError{code: 3, err: out}
	}
	return out
}

// storeName refuses a name that cannot be one URL path segment.
func storeName(kind, n string, limit int) error {
	switch {
	case n == "":
		return fmt.Errorf("the %s name is required", kind)
	case len(n) > limit:
		return fmt.Errorf("the %s name is longer than %d bytes", kind, limit)
	case n == "." || n == "..":
		return fmt.Errorf("%q is a path segment, not a %s name", n, kind)
	case !utf8.ValidString(n) || strings.IndexFunc(n, isControlRune) >= 0:
		return fmt.Errorf("the %s name %q holds a control character or is not UTF-8", kind, n)
	}
	return nil
}

func validContainer(n string) error {
	if strings.Contains(n, "/") {
		return fmt.Errorf("a bucket name cannot hold '/': %q", n)
	}
	return storeName("bucket", n, maxContainerName)
}

func validObject(n string) error {
	if strings.HasPrefix(n, "/") {
		return fmt.Errorf("an object name cannot start with '/': %q", n)
	}
	if hasDotSegment(n) {
		return fmt.Errorf("an object name cannot hold a \".\" or \"..\" path segment: %q", n)
	}
	// Legal in Swift, but a proxy that decodes then cleans the path would make
	// "a//b" reach "a/b", another object: the same reason as for dot segments.
	if hasEmptySegment(n) {
		return fmt.Errorf("an object name cannot hold an empty path segment (\"//\"): %q", n)
	}
	return storeName("object", n, maxObjectName)
}

// hasDotSegment says whether a path cleaner could rewrite the name once decoded.
func hasDotSegment(n string) bool {
	return slices.ContainsFunc(strings.Split(n, "/"), func(s string) bool { return s == "." || s == ".." })
}

// hasEmptySegment says whether a path cleaner would merge slashes of the name.
func hasEmptySegment(n string) bool { return strings.Contains(n, "//") }

// s3Name says whether an S3 client can address a bucket of this name under the
// gateway's strict rules.
func s3Name(n string) bool {
	if len(n) < 3 || len(n) > 63 {
		return false
	}
	alnum := func(r byte) bool { return r >= 'a' && r <= 'z' || r >= '0' && r <= '9' }
	if !alnum(n[0]) || !alnum(n[len(n)-1]) {
		return false
	}
	for i := 0; i < len(n); i++ {
		if !alnum(n[i]) && n[i] != '-' && n[i] != '.' {
			return false
		}
	}
	return true
}

type storeEntry struct {
	Name         string `json:"name"`
	Count        int64  `json:"count"`
	Bytes        int64  `json:"bytes"`
	LastModified string `json:"last_modified"`
}

// eachPage lists the account (no names) or a bucket, page by page, following the
// marker. A page that does not move the marker ends in a refusal.
func (s *storage) eachPage(ctx context.Context, prefix string, fn func([]storeEntry) error, names ...string) error {
	marker := ""
	for page := 0; page < maxStoragePages; page++ {
		v := url.Values{"format": {"json"}, "limit": {strconv.Itoa(storagePage)}}
		if marker != "" {
			v.Set("marker", marker)
		}
		if prefix != "" {
			v.Set("prefix", prefix)
		}
		_, body, err := s.call(ctx, "GET", s.url(v, names...), nil, 200, 204)
		if err != nil {
			return storeError("list", err)
		}
		var es []storeEntry
		if len(body) > 0 {
			if err := json.Unmarshal(body, &es); err != nil {
				return fmt.Errorf("list: the answer is not a JSON listing: %w", err)
			}
		}
		if len(es) == 0 {
			return nil
		}
		last := es[len(es)-1].Name
		if last == "" || last == marker {
			return errors.New("list: the service does not advance the listing marker; refusing to loop")
		}
		if err := fn(es); err != nil {
			return err
		}
		// A short page is not the end: the gateway may return fewer than asked.
		marker = last
	}
	return fmt.Errorf("list: more than %d pages (%w)", maxStoragePages, errPageLimit)
}

// errPageLimit ends a listing longer than maxStoragePages.
var errPageLimit = errors.New("object list takes --prefix; a recursive delete run again goes on with what is left")

func bucketList(ctx context.Context, s *storage, w io.Writer) error {
	n := 0
	err := s.eachPage(ctx, "", func(es []storeEntry) error {
		for _, e := range es {
			fmt.Fprintf(w, "bucket %s objects=%d bytes=%d\n", q(e.Name), e.Count, e.Bytes)
			n++
		}
		return nil
	})
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "total: %d bucket(s)\n", n)
	return nil
}

func (s *storage) head(ctx context.Context, what string, names ...string) (http.Header, error) {
	resp, _, err := s.call(ctx, "HEAD", s.url(nil, names...), nil, 200, 204)
	if err != nil {
		return nil, storeError(what, err)
	}
	return resp.Header, nil
}

func bucketShow(ctx context.Context, s *storage, name string, w io.Writer) error {
	h, err := s.head(ctx, "show bucket "+strconv.Quote(name), name)
	if err != nil {
		return err
	}
	fmt.Fprintln(w, "bucket:", q(name))
	for _, f := range [][2]string{
		{"objects", "X-Container-Object-Count"}, {"bytes", "X-Container-Bytes-Used"},
		{"read-acl", "X-Container-Read"}, {"write-acl", "X-Container-Write"},
		{"storage-policy", "X-Storage-Policy"}, {"versions-location", "X-Versions-Location"},
		{"quota-bytes", "X-Container-Meta-Quota-Bytes"}, {"quota-count", "X-Container-Meta-Quota-Count"},
	} {
		if v := h.Get(f[1]); v != "" {
			fmt.Fprintf(w, "%s: %s\n", f[0], q(v))
		}
	}
	fmt.Fprintln(w, "swift-url:", s.url(nil, name))
	fmt.Fprintln(w, "s3-endpoint:", s.s3Endpoint(), "(the gateway host; derived, not in the catalog)")
	return nil
}

func bucketCreate(ctx context.Context, s *storage, name string, w io.Writer) error {
	resp, _, err := s.call(ctx, "PUT", s.url(nil, name), nil, 201, 202, 204)
	if err != nil {
		return storeError("create bucket "+strconv.Quote(name), err)
	}
	if resp.StatusCode == http.StatusAccepted {
		return fmt.Errorf("bucket %q already exists; nothing was created", name)
	}
	fmt.Fprintln(w, "created bucket", q(name))
	if !s3Name(name) {
		fmt.Fprintln(w, "note: not a strict S3 bucket name (3-63 of a-z 0-9 . -): S3 clients may not reach it")
	}
	return nil
}

func bucketDelete(ctx context.Context, s *storage, name string, recursive, confirm bool, w io.Writer) error {
	what := "delete bucket " + strconv.Quote(name)
	h, err := s.head(ctx, what, name)
	if err != nil {
		return err
	}
	_, body, err := s.call(ctx, "GET", s.url(url.Values{"format": {"json"}, "limit": {"1"}}, name), nil, 200, 204)
	if err != nil {
		return storeError(what, err)
	}
	var first []storeEntry
	if len(body) > 0 {
		if err := json.Unmarshal(body, &first); err != nil {
			return fmt.Errorf("%s: the answer is not a JSON listing: %w", what, err)
		}
	}
	if len(first) > 0 && !recursive {
		return fmt.Errorf("bucket %q is not empty; --recursive deletes its objects too", name)
	}
	deleted := 0
	deleting := false
	// One walk of the listing, run twice: it only checks the names, then it
	// deletes, so that a name which stops it does so before anything is gone.
	walk := func(es []storeEntry) error {
		for _, e := range es {
			// A listed name may hold what a typed one may not (it travels
			// escaped), but these two are path segments however escaped.
			if e.Name == "." || e.Name == ".." {
				return fmt.Errorf("object %q cannot be addressed safely: delete it with an S3 client", e.Name)
			}
			// The same inside a longer name, for a proxy that decodes then cleans.
			if hasDotSegment(e.Name) {
				return fmt.Errorf("object %q holds a \".\" or \"..\" path segment and cannot be addressed safely: delete it with an S3 client", e.Name)
			}
			if hasEmptySegment(e.Name) {
				return fmt.Errorf("object %q holds an empty path segment (\"//\") and cannot be addressed safely: delete it with an S3 client", e.Name)
			}
			// A leading "/" makes "//" in the URL, after the bucket.
			if strings.HasPrefix(e.Name, "/") {
				return fmt.Errorf("object %q starts with \"/\" and cannot be addressed safely: delete it with an S3 client", e.Name)
			}
			if !deleting {
				continue
			}
			_, _, err := s.call(ctx, "DELETE", s.url(nil, name, e.Name), nil, 204, 200, 404)
			if err != nil {
				return storeError("delete object "+strconv.Quote(e.Name), err)
			}
			deleted++
		}
		return nil
	}
	if len(first) > 0 {
		if err := s.eachPage(ctx, "", walk, name); err != nil {
			if !errors.Is(err, errPageLimit) {
				return fmt.Errorf("%s (nothing deleted): %w", what, err)
			}
			fmt.Fprintf(w, "note: only the names of the first %d pages were checked\n", maxStoragePages)
		}
	}
	if !confirm {
		n := h.Get("X-Container-Object-Count")
		if len(first) == 0 {
			n = "0"
		}
		fmt.Fprintf(w, "would delete bucket %s and its %s object(s); nothing deleted (add --confirm)\n", q(name), q(n))
		return nil
	}
	deleting = true
	if len(first) > 0 {
		err = s.eachPage(ctx, "", walk, name)
		if err != nil {
			return fmt.Errorf("%s (%d object(s) already deleted): %w", what, deleted, err)
		}
	}
	if _, _, err := s.call(ctx, "DELETE", s.url(nil, name), nil, 204, 200); err != nil {
		e := storeError(what, err)
		if statusOf(err) == http.StatusConflict {
			e = fmt.Errorf("%w (%d object(s) deleted; S3 object versions or unfinished multipart uploads are not listed by Swift: remove them with an S3 client)", e, deleted)
		}
		return e
	}
	fmt.Fprintf(w, "deleted bucket %s (%d object(s))\n", q(name), deleted)
	return nil
}

func objectList(ctx context.Context, s *storage, bucket, prefix string, w io.Writer) error {
	n := 0
	err := s.eachPage(ctx, prefix, func(es []storeEntry) error {
		for _, e := range es {
			fmt.Fprintf(w, "object %s bytes=%d modified=%s\n", q(e.Name), e.Bytes, q(e.LastModified))
			n++
		}
		return nil
	}, bucket)
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "total: %d object(s)\n", n)
	return nil
}

func checkMax(max int64) error {
	if max <= 0 {
		return errors.New("--max-bytes must be positive")
	}
	return nil
}

// The calls below do not fail on demand: an open regular file, a client built
// from a signed-in provider. They are variables so that a test can make them.
var (
	statOpen    = (*os.File).Stat
	uploadBody  = func(f *os.File, size int64) io.ReadSeeker { return io.NewSectionReader(f, 0, size) }
	closeTemp   = (*os.File).Close
	syncCred    = (*os.File).Sync
	credWriter  = func(f *os.File) io.Writer { return f }
	newIdentity = openstack.NewIdentityV3
	authResult  = (*gophercloud.ProviderClient).GetAuthResult
)

// canLink tries, on the temporary file of a download, the hard link that will
// publish it.
func canLink(name string) error {
	probe := name + ".link"
	defer os.Remove(probe)
	return linkFile(name, probe)
}

func objectPut(ctx context.Context, s *storage, bucket, name, file string, max int64, overwrite bool, w io.Writer) error {
	// Stat before opening: opening a FIFO blocks until it has a writer.
	st, err := os.Stat(file)
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return fmt.Errorf("--file %s is not a regular file", file)
	}
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	if st, err = statOpen(f); err != nil {
		return err
	}
	limit := min(max, maxSinglePut)
	if st.Size() > limit {
		return fmt.Errorf("--file %s holds %d bytes, over the bound of %d (--max-bytes, itself at most %d)", file, st.Size(), limit, maxSinglePut)
	}
	body := uploadBody(f, st.Size())
	sum := md5.New() //nolint:gosec
	if _, err := io.Copy(sum, body); err != nil {
		return err
	}
	if _, err := body.Seek(0, io.SeekStart); err != nil {
		return err
	}
	what := "put object " + strconv.Quote(name)
	hdr := map[string]string{"ETag": hex.EncodeToString(sum.Sum(nil))}
	if !overwrite {
		exists := fmt.Errorf("%s: it already exists in %q; --overwrite replaces it", what, bucket)
		_, _, err := s.call(ctx, "HEAD", s.url(nil, bucket, name), nil, 200, 204)
		if err == nil {
			return exists
		}
		if statusOf(err) != http.StatusNotFound {
			return storeError(what, err)
		}
		// The HEAD above is NOT atomic with the PUT. OpenStack Swift honours this
		// header; the Swift PUT of RADOS Gateway (v19.2.3, rgw_rest_swift.cc) does
		// not read it, so there a concurrent writer is silently replaced.
		hdr["If-None-Match"] = "*"
	}
	resp, err := s.obj.Request(ctx, "PUT", s.url(nil, bucket, name), &gophercloud.RequestOpts{RawBody: body, MoreHeaders: hdr, OkCodes: []int{201}})
	if err != nil {
		return storeError(what, err)
	}
	if resp.Body != nil {
		resp.Body.Close()
	}
	fmt.Fprintf(w, "put object %s bytes=%d md5=%s\n", q(name), st.Size(), hdr["ETag"])
	return nil
}

func objectGet(ctx context.Context, s *storage, bucket, name, file string, max int64, w io.Writer) error {
	exists := fmt.Errorf("--file %s already exists; it is not overwritten", file)
	if _, err := os.Lstat(file); err == nil {
		return exists
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	what := "get object " + strconv.Quote(name)
	resp, err := s.obj.Request(context.WithValue(ctx, transferKey{}, true), "GET", s.url(nil, bucket, name),
		&gophercloud.RequestOpts{OkCodes: []int{200}, KeepResponseBody: true})
	if err != nil {
		return storeError(what, err)
	}
	defer resp.Body.Close()
	if resp.ContentLength > max {
		return fmt.Errorf("%s: it holds %d bytes, over --max-bytes %d", what, resp.ContentLength, max)
	}
	tmp, err := os.CreateTemp(filepath.Dir(file), ".osvm-get-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	// Found out before the transfer, not after it. There is no fallback: a
	// rename would replace a file that appeared meanwhile.
	if err := canLink(tmp.Name()); err != nil {
		return fmt.Errorf("%s: the directory of --file takes no hard link, which is how the file is published without replacing one; get it on another file system: %w", what, err)
	}
	sum := md5.New() //nolint:gosec
	src := io.Reader(resp.Body)
	if max < 1<<62 {
		src = io.LimitReader(src, max+1)
	}
	n, err := io.Copy(io.MultiWriter(tmp, sum), src)
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	if n > max {
		return fmt.Errorf("%s: it is over --max-bytes %d", what, max)
	}
	if resp.ContentLength >= 0 && n != resp.ContentLength {
		return fmt.Errorf("%s: %d bytes received of %d", what, n, resp.ContentLength)
	}
	// The ETag is the content's MD5 except for large (manifest) and multipart
	// objects, whose ETag is not 32 hex digits or comes with a manifest header.
	etag := strings.Trim(resp.Header.Get("Etag"), `"`)
	verified := false
	if d, err := hex.DecodeString(etag); err == nil && len(d) == md5.Size &&
		resp.Header.Get("X-Object-Manifest") == "" && resp.Header.Get("X-Static-Large-Object") == "" {
		if !slices.Equal(d, sum.Sum(nil)) {
			return fmt.Errorf("%s: the content does not match its ETag %s", what, etag)
		}
		verified = true
	}
	if err := closeTemp(tmp); err != nil {
		return err
	}
	// Link, not Rename: it fails instead of replacing a file that appeared.
	if err := os.Link(tmp.Name(), file); err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	fmt.Fprintf(w, "got object %s bytes=%d md5-verified=%v file=%s\n", q(name), n, verified, q(file))
	return nil
}

func objectDelete(ctx context.Context, s *storage, bucket, name string, confirm bool, w io.Writer) error {
	what := "delete object " + strconv.Quote(name)
	h, err := s.head(ctx, what, bucket, name)
	if err != nil {
		return err
	}
	if !confirm {
		fmt.Fprintf(w, "would delete object %s (%s bytes) from %s; nothing deleted (add --confirm)\n", q(name), q(h.Get("Content-Length")), q(bucket))
		return nil
	}
	if _, _, err := s.call(ctx, "DELETE", s.url(nil, bucket, name), nil, 204, 200); err != nil {
		return storeError(what, err)
	}
	fmt.Fprintf(w, "deleted object %s from %s\n", q(name), q(bucket))
	return nil
}

// ec2Key is what a listing keeps of a credential: the secret is never decoded.
type ec2Key struct {
	Access   string `json:"access"`
	TenantID string `json:"tenant_id"`
}

type keystone struct {
	*storage
	id   *gophercloud.ServiceClient
	user string
}

func connectKeys(ctx context.Context, cloud string) (*keystone, error) {
	s, err := connectStorage(ctx, cloud)
	if err != nil {
		return nil, err
	}
	id, err := newIdentity(s.c.provider, gophercloud.EndpointOpts{})
	if err != nil {
		return nil, err
	}
	r, ok := authResult(s.c.provider).(tokens.CreateResult)
	if !ok {
		return nil, errors.New("the sign-in is not a Keystone v3 password or token result, so its user is not known")
	}
	u, err := r.ExtractUser()
	if err != nil || u == nil || u.ID == "" {
		return nil, errors.New("the sign-in does not say which user this is")
	}
	return &keystone{storage: s, id: id, user: u.ID}, nil
}

// keyError reports a credential call by its status alone: an answer can hold a
// secret, so none of it is quoted.
func keyError(what string, err error) error {
	if code := statusOf(err); code != 0 {
		return fmt.Errorf("%s: HTTP %d", what, code)
	}
	return fmt.Errorf("%s: %w", what, err)
}

func (k *keystone) url(parts ...string) string {
	u := k.id.ServiceURL("users", url.PathEscape(k.user), "credentials", "OS-EC2")
	for _, p := range parts {
		u += "/" + url.PathEscape(p)
	}
	return u
}

func (k *keystone) list(ctx context.Context) ([]ec2Key, error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	var out struct {
		Credentials []ec2Key `json:"credentials"`
	}
	resp, err := k.id.Request(ctx, "GET", k.url(), &gophercloud.RequestOpts{OkCodes: []int{200}, KeepResponseBody: true})
	if err != nil {
		return nil, keyError("list keys", err)
	}
	defer resp.Body.Close()
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, errors.New("list keys: the answer is not the expected JSON")
	}
	return out.Credentials, nil
}

func s3keyList(ctx context.Context, k *keystone, w io.Writer) error {
	ks, err := k.list(ctx)
	if err != nil {
		return err
	}
	for _, c := range ks {
		fmt.Fprintf(w, "s3key access=%s project=%s\n", q(c.Access), q(c.TenantID))
	}
	fmt.Fprintf(w, "total: %d key(s); secrets are not shown\n", len(ks))
	return nil
}

func (k *keystone) delete(ctx context.Context, access string) error {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	resp, err := k.id.Request(ctx, "DELETE", k.url(access), &gophercloud.RequestOpts{OkCodes: []int{204}})
	if err != nil {
		return keyError("delete key", err)
	}
	if resp.Body != nil {
		resp.Body.Close()
	}
	return nil
}

// post creates a credential for the project of the token.
func (k *keystone) post(ctx context.Context) (access, secret string, err error) {
	pid := projectID(k.c.provider)
	if pid == "" {
		return "", "", errors.New("the sign-in is not scoped to a project")
	}
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	resp, err := k.id.Request(ctx, "POST", k.url(), &gophercloud.RequestOpts{
		JSONBody: map[string]string{"tenant_id": pid}, OkCodes: []int{201}, KeepResponseBody: true,
	})
	if err != nil {
		return "", "", keyError("create key", err)
	}
	defer resp.Body.Close()
	var out struct {
		Credential struct {
			Access string `json:"access"`
			Secret string `json:"secret"`
		} `json:"credential"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", "", errors.New("create key: the answer is not the expected JSON; see `s3key list` for a key left behind")
	}
	return out.Credential.Access, out.Credential.Secret, nil
}

// plainToken is a value that can stand on one line of a credentials file.
func plainToken(v string) bool {
	return v != "" && !strings.ContainsFunc(v, func(r rune) bool { return r <= ' ' || r >= 0x7f })
}

// s3keyCreate writes the new key to a 0600 file that must not exist. The file is
// taken BEFORE the key is created, so a key is never made with nowhere to go.
func s3keyCreate(ctx context.Context, k *keystone, out string, w io.Writer) (err error) {
	f, err := os.OpenFile(out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("--out: %w", err)
	}
	kept := false
	defer func() {
		f.Close()
		if !kept {
			os.Remove(out)
		}
	}()
	access, secret, err := k.post(ctx)
	// A lost or unexpected answer does not say that no key was made.
	if err != nil && !strings.Contains(err.Error(), "`s3key list`") {
		return fmt.Errorf("%w; if the request reached Keystone a key may exist, see `s3key list`", err)
	}
	if err != nil {
		return err
	}
	// undo removes a key whose secret could not be kept.
	undo := func(cause error) error {
		if !plainToken(access) {
			return fmt.Errorf("%w; the key was created, see `s3key list`", cause)
		}
		if derr := k.delete(context.WithoutCancel(ctx), access); derr != nil {
			return fmt.Errorf("%w; the key %s is left behind: %v", cause, q(access), derr)
		}
		return fmt.Errorf("%w; the new key was deleted", cause)
	}
	if !plainToken(access) || !plainToken(secret) {
		return undo(errors.New("create key: the service answered a key that cannot be written to a credentials file"))
	}
	if _, err := fmt.Fprintf(credWriter(f), "# S3 endpoint: %s\n[default]\naws_access_key_id = %s\naws_secret_access_key = %s\n", k.s3Endpoint(), access, secret); err != nil {
		return undo(fmt.Errorf("--out: %w", err))
	}
	if err := syncCred(f); err != nil {
		return undo(fmt.Errorf("--out: %w", err))
	}
	kept = true
	fmt.Fprintf(w, "created s3key access=%s; secret written to %s (mode 0600)\ns3-endpoint: %s (the gateway host; derived)\n", q(access), q(out), k.s3Endpoint())
	return nil
}

func s3keyDelete(ctx context.Context, k *keystone, access string, confirm bool, w io.Writer) error {
	ks, err := k.list(ctx)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(ks, func(c ec2Key) bool { return c.Access == access })
	if i < 0 {
		return &exitError{code: 3, err: fmt.Errorf("no key %q among this user's", access)}
	}
	if !confirm {
		fmt.Fprintf(w, "would delete s3key access=%s project=%s; nothing deleted (add --confirm)\n", q(access), q(ks[i].TenantID))
		return nil
	}
	if err := k.delete(ctx, access); err != nil {
		return err
	}
	fmt.Fprintf(w, "deleted s3key access=%s\n", q(access))
	return nil
}

// storageVerb is a verb on the object store; check runs before the sign-in.
func storageVerb(cloud *string, c *cobra.Command, check func() error, run func(ctx context.Context, s *storage, w io.Writer) error) *cobra.Command {
	c.Args = cobra.NoArgs
	c.RunE = func(cmd *cobra.Command, _ []string) error {
		if check != nil {
			if err := check(); err != nil {
				return err
			}
		}
		s, err := connectStorage(cmd.Context(), *cloud)
		if err != nil {
			return err
		}
		return run(cmd.Context(), s, cmd.OutOrStdout())
	}
	return c
}

func bucketGroupCmd(cloud *string) *cobra.Command {
	var name string
	var recursive, confirm bool
	check := func() error { return validContainer(name) }
	list := storageVerb(cloud, &cobra.Command{Use: "list", Short: "list the project's buckets with object and byte counts (read-only)"}, nil, bucketList)
	show := storageVerb(cloud, &cobra.Command{Use: "show", Short: "one bucket's counts, ACLs, quota and URLs (read-only)"}, check,
		func(ctx context.Context, s *storage, w io.Writer) error { return bucketShow(ctx, s, name, w) })

	create := storageVerb(cloud, &cobra.Command{Use: "create", Short: "create a private bucket"}, check,
		func(ctx context.Context, s *storage, w io.Writer) error { return bucketCreate(ctx, s, name, w) })

	del := storageVerb(cloud, &cobra.Command{Use: "delete", Short: "delete an empty bucket, or with --recursive its objects too (dry run unless --confirm)",
		Long: "Delete an empty bucket, or with --recursive its objects too. A dry run unless --confirm.\nThe segments of a large object (SLO, DLO) are other objects: those kept in another bucket stay.\n--recursive refuses an object name starting with \"/\" or holding \"//\", \".\" or \"..\" segments: delete that one\nwith an S3 client. All names are checked before the first delete (and by the dry run), up to the listing's page bound."}, check,
		func(ctx context.Context, s *storage, w io.Writer) error {
			return bucketDelete(ctx, s, name, recursive, confirm, w)
		})

	for _, c := range []*cobra.Command{show, create, del} {
		c.Flags().StringVar(&name, "name", "", "bucket name (required)")
	}
	del.Flags().BoolVar(&recursive, "recursive", false, "delete the bucket's objects first")
	del.Flags().BoolVar(&confirm, "confirm", false, "really delete")
	return resourceGroup("bucket", "object-store buckets (Swift containers, also visible through S3): list, show, create, delete", list, show, create, del)
}

// objectNameHelp states what validObject refuses though Swift allows it.
const objectNameHelp = "An object name with an empty (\"//\"), \".\" or \"..\" path segment is refused: a proxy that cleans\nthe path would reach another object. Use an S3 client for it."

func objectGroupCmd(cloud *string) *cobra.Command {
	var bucket, name, file, prefix string
	var max int64
	var overwrite, confirm bool
	named := func() error {
		if err := validContainer(bucket); err != nil {
			return err
		}
		return validObject(name)
	}
	transfer := func() error {
		if err := named(); err != nil {
			return err
		}
		if file == "" {
			return errors.New("--file is required")
		}
		return checkMax(max)
	}
	list := storageVerb(cloud, &cobra.Command{Use: "list", Short: "list a bucket's objects (read-only)"}, func() error { return validContainer(bucket) },
		func(ctx context.Context, s *storage, w io.Writer) error { return objectList(ctx, s, bucket, prefix, w) })

	put := storageVerb(cloud, &cobra.Command{Use: "put", Short: "upload one file as an object",
		Long: "Upload one file as an object. Without --overwrite an existing object is refused; on RADOS Gateway\nthat check is made before the upload and is not atomic: two concurrent puts can replace each other.\n" + objectNameHelp}, transfer,
		func(ctx context.Context, s *storage, w io.Writer) error {
			return objectPut(ctx, s, bucket, name, file, max, overwrite, w)
		})

	get := storageVerb(cloud, &cobra.Command{Use: "get", Short: "download one object to a new file",
		Long: "Download one object to a new file; an existing file is never replaced. The directory of --file must\ntake hard links (exFAT, FAT and some network shares do not): that is checked before the transfer.\n" + objectNameHelp}, transfer,
		func(ctx context.Context, s *storage, w io.Writer) error {
			return objectGet(ctx, s, bucket, name, file, max, w)
		})

	del := storageVerb(cloud, &cobra.Command{Use: "delete", Short: "delete one object (dry run unless --confirm)",
		Long: "Delete one object. A dry run unless --confirm.\nThe segments of a large object (SLO, DLO) are other objects and are not deleted with it.\n" + objectNameHelp}, named,
		func(ctx context.Context, s *storage, w io.Writer) error {
			return objectDelete(ctx, s, bucket, name, confirm, w)
		})

	for _, c := range []*cobra.Command{list, put, get, del} {
		c.Flags().StringVar(&bucket, "bucket", "", "bucket name (required)")
	}
	list.Flags().StringVar(&prefix, "prefix", "", "only objects whose name starts with this")
	for _, c := range []*cobra.Command{put, get, del} {
		c.Flags().StringVar(&name, "name", "", "object name (required)")
	}
	for _, c := range []*cobra.Command{put, get} {
		c.Flags().StringVar(&file, "file", "", "local file (required)")
		c.Flags().Int64Var(&max, "max-bytes", defaultMaxBytes, "refuse a larger transfer (an upload is at most 5 GiB)")
	}
	put.Flags().BoolVar(&overwrite, "overwrite", false, "replace an object that exists")
	del.Flags().BoolVar(&confirm, "confirm", false, "really delete")
	return resourceGroup("object", "objects of a bucket: list, put, get, delete", list, put, get, del)
}

func s3keyGroupCmd(cloud *string) *cobra.Command {
	var out, access string
	var confirm bool
	verb := func(c *cobra.Command, check func() error, run func(context.Context, *keystone, io.Writer) error) *cobra.Command {
		c.Args = cobra.NoArgs
		c.RunE = func(cmd *cobra.Command, _ []string) error {
			if err := check(); err != nil {
				return err
			}
			k, err := connectKeys(cmd.Context(), *cloud)
			if err != nil {
				return err
			}
			return run(cmd.Context(), k, cmd.OutOrStdout())
		}
		return c
	}
	list := verb(&cobra.Command{Use: "list", Short: "list this user's EC2 keys, without their secrets (read-only)"}, func() error { return nil }, s3keyList)
	create := verb(&cobra.Command{Use: "create", Short: "create an EC2 key of this project and write it to a new 0600 file"}, func() error {
		if out == "" {
			return errors.New("--out is required: the secret is written there and never printed")
		}
		return nil
	}, func(ctx context.Context, k *keystone, w io.Writer) error { return s3keyCreate(ctx, k, out, w) })

	create.Flags().StringVar(&out, "out", "", "new credentials file (AWS format, mode 0600; required)")
	del := verb(&cobra.Command{Use: "delete", Short: "delete one EC2 key (dry run unless --confirm)"}, func() error { return storeName("key", access, 255) },
		func(ctx context.Context, k *keystone, w io.Writer) error {
			return s3keyDelete(ctx, k, access, confirm, w)
		})

	del.Flags().StringVar(&access, "access", "", "access key id (required)")
	del.Flags().BoolVar(&confirm, "confirm", false, "really delete")
	return resourceGroup("s3key", "EC2 keys for S3 clients: list, create, delete", list, create, del)
}
