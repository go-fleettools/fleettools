package main

import (
	"context"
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
		case "GET /volume/v3/p1/volumes/nv":
			if v.oversize {
				io.WriteString(w, `{"volume":{"id":"nv","status":"creating","name":"`+strings.Repeat("a", 5<<20)+`"}}`)
				return
			}
			reply(200, `{"volume":{"id":"nv","size":60,"status":"`+v.next(&v.statuses)+`"}}`)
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
	volSleep = func(context.Context, time.Duration) error { return nil }
	t.Cleanup(func() { volNow, volSleep = on, os })
}

func TestVolumeFromImageSuccess(t *testing.T) {
	fakeClock(t)
	v := newVolFake(t)
	v.statuses = []string{"creating", "downloading", "available"}
	out, err := run(cloudArg, "volume-from-image", "--image=i1", "--name=golden", "--size-gb=60")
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
	_, err := run(cloudArg, "volume-from-image", "--image=i1", "--name=g", "--size-gb=60")
	if err == nil || !strings.Contains(err.Error(), "ended in status error") {
		t.Fatalf("err = %v", err)
	}
}

func TestVolumeFromImageTimeoutKeepsVolume(t *testing.T) {
	fakeClock(t)
	v := newVolFake(t)
	v.statuses = []string{"downloading"}
	out, err := run(cloudArg, "volume-from-image", "--image=i1", "--name=g", "--size-gb=60", "--timeout=10s")
	if err == nil || !strings.Contains(err.Error(), "still downloading after 10s") || !strings.Contains(out, "id=nv not available") {
		t.Fatalf("%v\n%s", err, out)
	}
	if len(v.deleted) != 0 {
		t.Fatalf("a timeout deleted %v", v.deleted)
	}
}

func TestVolumeFromImageArgs(t *testing.T) {
	newVolFake(t)
	for _, a := range [][]string{{"--name=g", "--size-gb=1"}, {"--image=i", "--size-gb=1"}, {"--image=i", "--name=g"}} {
		if _, err := run(append([]string{cloudArg, "volume-from-image"}, a...)...); err == nil || !strings.Contains(err.Error(), "required") {
			t.Errorf("%v: %v", a, err)
		}
	}
	if _, err := run("volume-from-image", "--image=i", "--name=g", "--size-gb=1"); err == nil || !strings.Contains(err.Error(), "--cloud is required") {
		t.Errorf("no cloud: %v", err)
	}
}

func TestVolumeVerbsBoundTheAnswer(t *testing.T) {
	fakeClock(t)
	v := newVolFake(t)
	v.oversize = true
	_, err := run(cloudArg, "volume-from-image", "--image=i1", "--name=g", "--size-gb=60")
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

func TestVolumeSnapshotSuccess(t *testing.T) {
	fakeClock(t)
	v := newVolFake(t)
	v.snaps = []string{"creating", "available"}
	out, err := run(cloudArg, "volume-snapshot", "--volume=v1", "--name=golden-snap")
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
	if _, err := run(cloudArg, "volume-snapshot", "--volume=v1", "--name=s"); err == nil || !strings.Contains(err.Error(), "ended in status error") {
		t.Fatalf("error status: %v", err)
	}
	v.snaps = []string{"creating"}
	out, err := run(cloudArg, "volume-snapshot", "--volume=v1", "--name=s", "--timeout=10s")
	if err == nil || !strings.Contains(err.Error(), "still creating after 10s") || !strings.Contains(out, "snapshot id=sn1 not available") {
		t.Fatalf("timeout: %v\n%s", err, out)
	}
	if len(v.deleted) != 0 {
		t.Fatalf("deleted %v", v.deleted)
	}
}

func TestVolumeSnapshotRefusesNotAvailable(t *testing.T) {
	v := newVolFake(t)
	v.attachedVolume = true // v1 is in-use
	_, err := run(cloudArg, "volume-snapshot", "--volume=v1", "--name=s")
	if err == nil || !strings.Contains(err.Error(), "v1 is in-use: only an available volume is snapshotted") {
		t.Fatalf("err = %v", err)
	}
	if len(v.posts) != 0 {
		t.Fatalf("a refusal posted %v", v.posts)
	}
	if _, err := run(cloudArg, "volume-snapshot", "--volume=v1"); err == nil || !strings.Contains(err.Error(), "required") {
		t.Fatalf("args: %v", err)
	}
}

func TestVolumeDeleteRefusesVolumeWithSnapshots(t *testing.T) {
	fastDelete(t)
	f := newFake(t)
	f.track = true
	f.snapsBody = `{"snapshots":[{"id":"sn1","volume_id":"v1"},{"id":"sn2","volume_id":"v1"},{"id":"other","volume_id":"v9"}]}`
	_, err := run(cloudArg, "volume-delete", "--id=v1", "--name=vm-data", "--confirm")
	if err == nil || !strings.Contains(err.Error(), "has 2 snapshot(s) (sn1, sn2)") {
		t.Fatalf("err = %v", err)
	}
	if d := f.deletes(); len(d) != 0 {
		t.Fatalf("deleted %v", d)
	}
}
