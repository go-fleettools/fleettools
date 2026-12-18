package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// volFake layers the volume and snapshot routes of these verbs over newFake:
// everything else (auth, the v1 volume) is the shared fake's.
type volFake struct {
	*fakeCloud
	vmu      sync.Mutex
	statuses []string // successive statuses of volume nv; the last repeats
	snaps    []string // same for snapshot sn1
	oversize bool
	posts    []string
	deleted  []string
	volList  string // answer of the volume listing (default: none); snapshots use snapsBody
	getMeta  string // raw JSON member added to GET of nv once it is available
	image    string // answer of GET of image i / i1 (default: active, min_disk 0)
}

func (v *volFake) next(list *[]string) string {
	v.vmu.Lock()
	defer v.vmu.Unlock()
	s := (*list)[0]
	if len(*list) > 1 {
		*list = (*list)[1:]
	}
	return s
}

func newVolFake(t *testing.T) *volFake {
	t.Helper()
	v := &volFake{fakeCloud: newFake(t)}
	v.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Method + " " + r.URL.Path
		reply := func(code int, body string) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(code)
			io.WriteString(w, body)
		}
		switch key {
		case "POST /volume/v3/p1/volumes", "POST /volume/v3/p1/snapshots":
			b, _ := io.ReadAll(r.Body)
			v.vmu.Lock()
			v.posts = append(v.posts, key+" "+string(b))
			v.vmu.Unlock()
			if strings.HasSuffix(key, "volumes") {
				reply(202, `{"volume":{"id":"nv","size":60,"status":"creating"}}`)
			} else {
				reply(202, `{"snapshot":{"id":"sn1","size":200,"status":"creating","volume_id":"v1"}}`)
			}
		case "GET /volume/v3/p1/volumes/detail":
			if v.volList == "" {
				reply(200, `{"volumes":[]}`)
				return
			}
			reply(200, v.volList)
		case "GET /image/v2/images/i", "GET /image/v2/images/i1":
			if v.image == "" {
				reply(200, `{"id":"i1","status":"active","min_disk":0}`)
				return
			}
			reply(200, v.image)
		case "GET /volume/v3/p1/volumes/nv":
			if v.oversize {
				io.WriteString(w, `{"volume":{"id":"nv","status":"creating","name":"`+strings.Repeat("a", 5<<20)+`"}}`)
				return
			}
			// like Cinder, the image metadata appears only once the copy is done
			st, meta := v.next(&v.statuses), ""
			if st == "available" && v.getMeta != "" {
				meta = "," + v.getMeta
			}
			reply(200, `{"volume":{"id":"nv","size":60,"status":"`+st+`"`+meta+`}}`)
		case "GET /volume/v3/p1/snapshots/sn1":
			reply(200, `{"snapshot":{"id":"sn1","size":200,"status":"`+v.next(&v.snaps)+`","volume_id":"v1"}}`)
		default:
			if r.Method == http.MethodDelete {
				v.vmu.Lock()
				v.deleted = append(v.deleted, key)
				v.vmu.Unlock()
			}
			v.fakeCloud.handle(w, r)
		}
	})
	return v
}

// fakeClock makes every look at the clock cost one second and every sleep
// nothing, so a 30 minute timeout is crossed in microseconds.
func fakeClock(t *testing.T) {
	t.Helper()
	on, os := volNow, volSleep
	var now time.Time = time.Unix(1_000_000, 0)
	volNow = func() time.Time { now = now.Add(time.Second); return now }
	sleeps := 0
	// a loop that no longer ends fails after 500 sleeps instead of hanging
	volSleep = func(context.Context, time.Duration) error {
		if sleeps++; sleeps > 500 {
			return errors.New("runaway poll loop")
		}
		return nil
	}
	t.Cleanup(func() { volNow, volSleep = on, os })
}

func TestVolumeFromImageSuccess(t *testing.T) {
	fakeClock(t)
	v := newVolFake(t)
	v.statuses = []string{"creating", "downloading", "available"}
	out, err := run(cloudArg, "volume", "create", "--image=i1", "--name=golden", "--size-gb=60")
	if err != nil || !strings.Contains(out, "volume available: id=nv size=60GB elapsed=") {
		t.Fatalf("%v\n%s", err, out)
	}
	if len(v.posts) != 1 || !strings.Contains(v.posts[0], `"imageRef":"i1"`) || !strings.Contains(v.posts[0], `"size":60`) || !strings.Contains(v.posts[0], `"name":"golden"`) {
		t.Fatalf("posts %v", v.posts)
	}
}

func TestVolumeFromImageErrorStatus(t *testing.T) {
	fakeClock(t)
	v := newVolFake(t)
	v.statuses = []string{"creating", "error"}
	_, err := run(cloudArg, "volume", "create", "--image=i1", "--name=g", "--size-gb=60")
	if err == nil || !strings.Contains(err.Error(), "ended in status error") {
		t.Fatalf("err = %v", err)
	}
}

func TestVolumeFromImageTimeoutKeepsVolume(t *testing.T) {
	fakeClock(t)
	v := newVolFake(t)
	v.statuses = []string{"downloading"}
	out, err := run(cloudArg, "volume", "create", "--image=i1", "--name=g", "--size-gb=60", "--timeout=10s")
	if err == nil || !strings.Contains(err.Error(), "still downloading after 10s") || !strings.Contains(out, "volume nv is kept") {
		t.Fatalf("%v\n%s", err, out)
	}
	if len(v.deleted) != 0 {
		t.Fatalf("a timeout deleted %v", v.deleted)
	}
}

func TestVolumeFromImageArgs(t *testing.T) {
	newVolFake(t)
	for _, a := range [][]string{{"--name=g", "--size-gb=1"}, {"--image=i", "--size-gb=1"}, {"--image=i", "--name=g"}} {
		if _, err := run(append([]string{cloudArg, "volume", "create"}, a...)...); err == nil || !strings.Contains(err.Error(), "required") {
			t.Errorf("%v: %v", a, err)
		}
	}
	if _, err := run("volume", "create", "--image=i", "--name=g", "--size-gb=1"); err == nil || !strings.Contains(err.Error(), "--cloud is required") {
		t.Errorf("no cloud: %v", err)
	}
}

func TestVolumeSnapshotNeedsACloud(t *testing.T) {
	newVolFake(t)
	if _, err := run("volume", "snapshot", "--volume=v1", "--name=s"); err == nil || !strings.Contains(err.Error(), "--cloud is required") {
		t.Errorf("no cloud: %v", err)
	}
}

func TestWaitStatusReportsAnInterruptedSleep(t *testing.T) {
	fakeClock(t)
	volSleep = func(context.Context, time.Duration) error { return errors.New("interrupted") }
	v := newVolFake(t)
	v.statuses = []string{"creating"}
	_, err := run(cloudArg, "volume", "create", "--image=i", "--name=g", "--size-gb=1")
	if err == nil || !strings.Contains(err.Error(), "still creating: interrupted") {
		t.Fatalf("err = %v", err)
	}
}

func TestVolumeVerbsBoundTheAnswer(t *testing.T) {
	fakeClock(t)
	v := newVolFake(t)
	v.oversize = true
	_, err := run(cloudArg, "volume", "create", "--image=i1", "--name=g", "--size-gb=60")
	if err == nil || !strings.Contains(err.Error(), errBodyTooLarge.Error()) {
		t.Fatalf("err = %v", err)
	}
}

func TestLimitedBodyBoundary(t *testing.T) {
	ok := &limitedBody{ReadCloser: io.NopCloser(strings.NewReader("abcd")), left: 4}
	if b, err := io.ReadAll(ok); err != nil || string(b) != "abcd" {
		t.Fatalf("at the bound: %q %v", b, err)
	}
	over := &limitedBody{ReadCloser: io.NopCloser(strings.NewReader("abcde")), left: 4}
	if _, err := io.ReadAll(over); err != errBodyTooLarge {
		t.Fatalf("past the bound: %v", err)
	}
}

// countReader counts the reads that reach the wrapped body.
type countReader struct {
	io.Reader
	reads int
}

func (c *countReader) Read(p []byte) (int, error) { c.reads++; return c.Reader.Read(p) }
func (c *countReader) Close() error               { return nil }

func TestLimitedBodyFailsAtOnceAndStaysFailed(t *testing.T) {
	cr := &countReader{Reader: strings.NewReader("abcdefgh")}
	b := &limitedBody{ReadCloser: cr, left: 4}
	buf := make([]byte, 64)
	if n, err := b.Read(buf); n != 0 || err != errBodyTooLarge {
		t.Fatalf("first read past the bound: n=%d err=%v", n, err)
	}
	reads := cr.reads
	if n, err := b.Read(buf); n != 0 || err != errBodyTooLarge || cr.reads != reads {
		t.Fatalf("read after the failure: n=%d err=%v, underlying reads %d -> %d", n, err, reads, cr.reads)
	}
}

func TestVolumeVerbsRefuseWithoutAuthOrBlockStorage(t *testing.T) {
	for _, verb := range [][]string{
		{"volume", "create", "--image=i", "--name=g", "--size-gb=1"},
		{"volume", "snapshot", "--volume=v1", "--name=s"},
	} {
		f := newVolFake(t)
		f.denyAuth = true
		if _, err := run(append([]string{cloudArg}, verb...)...); err == nil || !strings.Contains(err.Error(), "authenticate") {
			t.Errorf("%s denied auth: %v", verb[0], err)
		}
		f = newVolFake(t)
		f.services = []string{"compute", "network", "image", "identity"}
		if _, err := run(append([]string{cloudArg}, verb...)...); err == nil || !strings.Contains(err.Error(), "no block storage service") {
			t.Errorf("%s without block storage: %v", verb[0], err)
		}
	}
}

func TestVolumeVerbsReportApiFailures(t *testing.T) {
	fakeClock(t)
	cases := map[string]struct {
		key  string
		args []string
		want string
	}{
		"create volume":   {"POST /volume/v3/p1/volumes", []string{"volume", "create", "--image=i", "--name=g", "--size-gb=1"}, "create volume from image i"},
		"read volume":     {"GET /volume/v3/p1/volumes/nv", []string{"volume", "create", "--image=i", "--name=g", "--size-gb=1"}, "volume nv"},
		"get volume":      {"GET /volume/v3/p1/volumes/v1", []string{"volume", "snapshot", "--volume=v1", "--name=s"}, "volume v1"},
		"create snapshot": {"POST /volume/v3/p1/snapshots", []string{"volume", "snapshot", "--volume=v1", "--name=s"}, "snapshot volume v1"},
		"read snapshot":   {"GET /volume/v3/p1/snapshots/sn1", []string{"volume", "snapshot", "--volume=v1", "--name=s"}, "snapshot sn1"},
		"list snapshots":  {"GET /volume/v3/p1/snapshots", []string{"volume", "delete", "--id=v1", "--name=vm-data", "--confirm"}, "list snapshots of volume v1"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := newVolFake(t)
			f.statuses, f.snaps = []string{"creating"}, []string{"creating"}
			f.track = true    // a delete that wrongly goes ahead finishes at once
			f.fail[c.key] = 0 // every call to it answers 500
			f.srv.Config.Handler = failing(f.srv.Config.Handler, c.key)
			_, err := run(append([]string{cloudArg}, c.args...)...)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
			if len(f.deleted) != 0 {
				t.Fatalf("deleted %v", f.deleted)
			}
		})
	}
}

// failing answers 500 to the one method+path key and delegates the rest.
func failing(next http.Handler, key string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method+" "+r.URL.Path == key {
			http.Error(w, `{"error":"boom"}`, 500)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func TestVolumeSnapshotSuccess(t *testing.T) {
	fakeClock(t)
	v := newVolFake(t)
	v.snaps = []string{"creating", "available"}
	out, err := run(cloudArg, "volume", "snapshot", "--volume=v1", "--name=golden-snap")
	if err != nil || !strings.Contains(out, "snapshot available: id=sn1 size=200GB elapsed=") {
		t.Fatalf("%v\n%s", err, out)
	}
	p := v.posts[0]
	if len(v.posts) != 1 || !strings.Contains(p, `"volume_id":"v1"`) || !strings.Contains(p, `"name":"golden-snap"`) || strings.Contains(p, `"force":true`) {
		t.Fatalf("posts %v", v.posts)
	}
}

func TestVolumeSnapshotErrorAndTimeout(t *testing.T) {
	fakeClock(t)
	v := newVolFake(t)
	v.snaps = []string{"creating", "error"}
	if _, err := run(cloudArg, "volume", "snapshot", "--volume=v1", "--name=s"); err == nil || !strings.Contains(err.Error(), "ended in status error") {
		t.Fatalf("error status: %v", err)
	}
	v.snaps = []string{"creating"}
	out, err := run(cloudArg, "volume", "snapshot", "--volume=v1", "--name=s", "--timeout=10s")
	if err == nil || !strings.Contains(err.Error(), "still creating after 10s") || !strings.Contains(out, "snapshot sn1 is kept") {
		t.Fatalf("timeout: %v\n%s", err, out)
	}
	if len(v.deleted) != 0 {
		t.Fatalf("deleted %v", v.deleted)
	}
}

func TestVolumeSnapshotRefusesNotAvailable(t *testing.T) {
	v := newVolFake(t)
	v.attachedVolume = true // v1 is in-use
	_, err := run(cloudArg, "volume", "snapshot", "--volume=v1", "--name=s")
	if err == nil || !strings.Contains(err.Error(), "v1 is in-use: only an available volume is snapshotted") {
		t.Fatalf("err = %v", err)
	}
	if len(v.posts) != 0 {
		t.Fatalf("a refusal posted %v", v.posts)
	}
	if _, err := run(cloudArg, "volume", "snapshot", "--volume=v1"); err == nil || !strings.Contains(err.Error(), "required") {
		t.Fatalf("args: %v", err)
	}
}

func TestVolumeDeleteRefusesVolumeWithSnapshots(t *testing.T) {
	fastDelete(t)
	f := newFake(t)
	f.track = true
	f.snapsBody = `{"snapshots":[{"id":"sn1","volume_id":"v1"},{"id":"sn2","volume_id":"v1"},{"id":"other","volume_id":"v9"}]}`
	_, err := run(cloudArg, "volume", "delete", "--id=v1", "--name=vm-data", "--confirm")
	if err == nil || !strings.Contains(err.Error(), "has 2 snapshot(s) (sn1, sn2)") {
		t.Fatalf("err = %v", err)
	}
	if d := f.deletes(); len(d) != 0 {
		t.Fatalf("deleted %v", d)
	}
}
