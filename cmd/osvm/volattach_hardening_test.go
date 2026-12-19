package main

import (
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Round 8 witnesses (review only, never committed). Each TestR8* test FAILS
// when the defect it names is present at the reviewed head.

func isCreate(r *http.Request) bool {
	return r.Method == "POST" && r.URL.Path == "/volume/v3/p1/volumes"
}

// N1. --type is not compared with the type of an existing volume.
func TestR8ExistingVolumeOfAnotherTypeIsAttached(t *testing.T) {
	v := newVAFake(t)
	v.vols["vol1"] = map[string]any{"id": "vol1", "name": "data-4", "size": 200, "status": "available", "attachments": []any{}, "volume_type": "plain", "metadata": map[string]any{attachMarkerKey: "s1"}}
	v.order = append(v.order, "vol1")
	out, err := run(append(append([]string(nil), vaSecArgs...), "--type=luks-encrypted")...)
	if err == nil && v.isAttached() {
		t.Errorf("--type=luks-encrypted asked, the existing volume is of type plain, and it was attached with exit 0:\n%s", out)
	}
}

// N2. An existing volume that is not empty is attached by a verb that says it
// attaches an empty volume.
func TestR8ExistingVolumeThatIsNotEmptyIsAttached(t *testing.T) {
	v := newVAFake(t)
	v.vols["vol1"] = map[string]any{"id": "vol1", "name": "data-4", "size": 200, "status": "available", "attachments": []any{}, "metadata": map[string]any{attachMarkerKey: "s1"},
		"bootable": "true", "snapshot_id": "snap-of-another-vm", "volume_image_metadata": map[string]any{"image_id": "i1"}}
	v.order = append(v.order, "vol1")
	out, err := run(vaSecArgs...)
	if err == nil && v.isAttached() {
		t.Errorf("a bootable volume made from a snapshot was attached as the empty data volume:\n%s", out)
	}
}

// N3. The quota arithmetic wraps.
func TestR8QuotaArithmeticWraps(t *testing.T) {
	const max = "9223372036854775807"
	cases := map[string]string{
		"gigabytes": `{"quota_set":{"id":"p1","gigabytes":{"in_use":` + max + `,"reserved":` + max + `,"limit":0},"volumes":{"in_use":0,"reserved":0,"limit":10}}}`,
		"volumes":   `{"quota_set":{"id":"p1","gigabytes":{"in_use":0,"reserved":0,"limit":5000},"volumes":{"in_use":` + max + `,"reserved":` + max + `,"limit":10}}}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			v := newVAFake(t)
			v.answer(200, body, func(r *http.Request) bool {
				return r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/volume/v3/p1/os-quota-sets/")
			})
			out, err := run(append(append([]string(nil), vaSecArgs...), "--size-gb=1")...)
			if err == nil || len(v.mutations()) != 0 {
				t.Errorf("a full quota was read as room (err=%v, sent %v):\n%s", err, v.mutations(), out)
			}
		})
	}
}

// N4. The sign-in is outside both bounds: no deadline, no body bound.
func TestR8SignInThatHangsIsNotBoundedByTimeout(t *testing.T) {
	v := newVAFake(t)
	release := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	next := v.f.srv.Config.Handler
	v.f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v3/auth/tokens" {
			select {
			case <-release:
			case <-r.Context().Done():
			}
			http.Error(w, "{}", 503)
			return
		}
		next.ServeHTTP(w, r)
	})
	done := make(chan error, 1)
	go func() {
		_, err := run(cloudArg, "volume", "create", "--id=s1", "--server=vm-4", "--name=data-4", "--size-gb=200", "--timeout=200ms")
		done <- err
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		unblock()
		<-done
		t.Error("--timeout=200ms: still waiting on the sign-in after 3 s")
	}
}

func TestR8SignInAnswerIsNotBounded(t *testing.T) {
	v := newVAFake(t)
	next := v.f.srv.Config.Handler
	v.f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v3/auth/tokens" {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("X-Subject-Token", "tok")
			w.WriteHeader(201)
			io.WriteString(w, strings.Replace(v.f.token(), `{"token":{`, `{"pad":"`+strings.Repeat("a", 2*maxAPIBody)+`","token":{`, 1))
			return
		}
		next.ServeHTTP(w, r)
	})
	out, err := run(cloudArg, "volume", "create", "--id=s1", "--server=vm-4", "--name=data-4", "--size-gb=200")
	if err == nil {
		t.Errorf("a sign-in answer of twice maxAPIBody was read whole:\n%s", out)
	}
}

// N5. cleanText returns a text with a raw C1 byte unchanged (fast path).
func TestR8CleanTextLetsARawC1ByteThrough(t *testing.T) {
	v := newVAFake(t)
	v.answer(500, "\x9b2Kosvm: attached", isCreate)
	_, err := run(vaSecArgs...)
	if err == nil {
		t.Fatal("no failure")
	}
	if strings.IndexByte(err.Error(), 0x9b) >= 0 {
		t.Errorf("the raw CSI byte 0x9b of an error body is in the error: %q", err.Error())
	}
	if s := cleanText("a‮b"); s == "a‮b" {
		t.Errorf("cleanText keeps U+202E (right-to-left override): %q", s)
	}
}

// N6. checkID accepts "" and "..".
func TestR8CreatedIDDotDotOrEmpty(t *testing.T) {
	for _, id := range []string{"..", ""} {
		t.Run("id="+id, func(t *testing.T) {
			v := newVAFake(t)
			var made atomic.Bool
			next := v.f.srv.Config.Handler
			v.f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case isCreate(r):
					made.Store(true)
					w.WriteHeader(202)
					io.WriteString(w, `{"volume":{"id":"`+id+`","name":"data-4","size":200,"status":"creating"}}`)
				case made.Load() && r.Method == "GET" && r.URL.Path == "/volume/v3/p1/volumes/detail":
					io.WriteString(w, `{"volumes":[{"id":"`+id+`","name":"data-4","size":200,"status":"available","attachments":[]}]}`)
				default:
					next.ServeHTTP(w, r)
				}
			})
			seen := v.paths()
			out, err := run(vaSecArgs...)
			t.Logf("err=%v out=%q", err, out)
			for _, p := range seen() {
				if strings.HasSuffix(p, "/volumes/..") || strings.HasSuffix(p, "/volumes/") {
					t.Errorf("the id %q the API answered was joined into a path: %s", id, p)
				}
			}
		})
	}
}

// N7. A failed answer is printed whole.
func TestR8ErrorBodyIsPrintedWhole(t *testing.T) {
	v := newVAFake(t)
	v.answer(500, strings.Repeat("A", 3<<20), isCreate)
	_, err := run(vaSecArgs...)
	if err == nil {
		t.Fatal("no failure")
	}
	if n := len(err.Error()); n > 64<<10 {
		t.Errorf("the error printed on the terminal is %d bytes long", n)
	}
}

// N8. The server name is printed unquoted on the parsed lines.
func TestR8ServerNameForgesAField(t *testing.T) {
	v := newVAFake(t)
	const name = "vm-4 id=s2 device=/dev/sda"
	v.answer(200, `{"server":{"id":"s1","name":"`+name+`","status":"ACTIVE"}}`,
		func(r *http.Request) bool { return r.Method == "GET" && r.URL.Path == "/compute/v2.1/servers/s1" })
	out, err := run(cloudArg, "volume", "create", "--id=s1", "--server="+name, "--name=data-4", "--size-gb=200", "--confirm")
	if err != nil {
		t.Fatal(err, out)
	}
	if strings.Contains(out, "server=vm-4 id=s2 device=/dev/sda id=s1") {
		t.Errorf("the attached line carries two id= and two device= fields:\n%s", out)
	}
}
