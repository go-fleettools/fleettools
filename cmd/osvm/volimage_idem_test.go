package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

var fromImage = []string{cloudArg, "volume-from-image", "--image=i1", "--name=golden", "--size-gb=60"}
var snapshotArgs = []string{cloudArg, "volume-snapshot", "--volume=v1", "--name=snap"}

func vol(id, name, status string) string {
	return fmt.Sprintf(`{"id":%q,"name":%q,"size":60,"status":%q}`, id, name, status)
}

func snap(id, volume, name, status string) string {
	return fmt.Sprintf(`{"id":%q,"volume_id":%q,"name":%q,"size":200,"status":%q}`, id, volume, name, status)
}

func TestVolumeFromImageReRunCreatesNothing(t *testing.T) {
	fakeClock(t)
	v := newVolFake(t)
	v.volList = `{"volumes":[` + vol("nv", "golden", "available") + `]}`
	v.statuses = []string{"available"}
	out, err := run(fromImage...)
	if err != nil || !strings.Contains(out, "already exists: id=nv") || !strings.Contains(out, "volume available: id=nv") {
		t.Fatalf("%v\n%s", err, out)
	}
	if len(v.posts) != 0 {
		t.Fatalf("a re-run posted %v", v.posts)
	}
}

func TestVolumeFromImageReusesAVolumeStillDownloading(t *testing.T) {
	fakeClock(t)
	v := newVolFake(t)
	v.volList = `{"volumes":[` + vol("nv", "golden", "downloading") + `]}`
	v.statuses = []string{"downloading", "downloading", "available"}
	out, err := run(fromImage...)
	if err != nil || !strings.Contains(out, "volume available: id=nv") {
		t.Fatalf("%v\n%s", err, out)
	}
	if len(v.posts) != 0 {
		t.Fatalf("posted %v", v.posts)
	}
}

func TestVolumeFromImageRefusesAnExistingVolumeThatCannotBecomeAvailable(t *testing.T) {
	for status, want := range map[string]string{
		"error":          "in status error: delete it",
		"error_deleting": "in status error_deleting: delete it",
		"deleting":       "in status deleting: not creating another",
		"in-use":         "in status in-use: not creating another",
	} {
		fakeClock(t)
		v := newVolFake(t)
		v.volList = `{"volumes":[` + vol("nv", "golden", status) + `]}`
		_, err := run(fromImage...)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v", status, err)
		}
		if len(v.posts) != 0 {
			t.Errorf("%s: posted %v", status, v.posts)
		}
	}
}

func TestVolumeFromImageRefusesSeveralVolumesOfTheName(t *testing.T) {
	fakeClock(t)
	v := newVolFake(t)
	v.volList = `{"volumes":[` + vol("a1", "golden", "available") + `,` + vol("b2", "golden", "error") + `]}`
	_, err := run(fromImage...)
	if err == nil || !strings.Contains(err.Error(), `2 volumes are named "golden" (a1, b2)`) {
		t.Fatalf("err = %v", err)
	}
	if len(v.posts) != 0 {
		t.Fatalf("posted %v", v.posts)
	}
}

func TestVolumeFromImageIgnoresVolumesOfAnotherName(t *testing.T) {
	fakeClock(t)
	v := newVolFake(t)
	// a server that ignores ?name= must neither hide nor invent a match
	v.volList = `{"volumes":[` + vol("x1", "other", "available") + `,` + vol("x2", "golden2", "available") + `]}`
	v.statuses = []string{"available"}
	if _, err := run(fromImage...); err != nil || len(v.posts) != 1 {
		t.Fatalf("%v posts %v", err, v.posts)
	}
}

func TestVolumeFromImageAsksTheServerForTheName(t *testing.T) {
	fakeClock(t)
	v := newVolFake(t)
	var q string
	h := v.srv.Config.Handler
	v.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/volume/v3/p1/volumes/detail" {
			q = r.URL.Query().Get("name")
		}
		h.ServeHTTP(w, r)
	})
	v.statuses = []string{"available"}
	if _, err := run(fromImage...); err != nil || q != "golden" {
		t.Fatalf("%v name query %q", err, q)
	}
}

func TestVolumeSnapshotReRunCreatesNothing(t *testing.T) {
	fakeClock(t)
	v := newVolFake(t)
	v.snapsBody = `{"snapshots":[` + snap("sn1", "v1", "snap", "available") + `]}`
	v.snaps = []string{"available"}
	out, err := run(snapshotArgs...)
	if err != nil || !strings.Contains(out, "already exists: id=sn1") || !strings.Contains(out, "snapshot available: id=sn1") {
		t.Fatalf("%v\n%s", err, out)
	}
	if len(v.posts) != 0 {
		t.Fatalf("a re-run posted %v", v.posts)
	}
}

func TestVolumeSnapshotReReRunWaitsOnASnapshotStillCreating(t *testing.T) {
	fakeClock(t)
	v := newVolFake(t)
	v.snapsBody = `{"snapshots":[` + snap("sn1", "v1", "snap", "creating") + `]}`
	v.snaps = []string{"creating", "creating", "available"}
	out, err := run(snapshotArgs...)
	if err != nil || !strings.Contains(out, "snapshot available: id=sn1") || len(v.posts) != 0 {
		t.Fatalf("%v posts %v\n%s", err, v.posts, out)
	}
}

func TestVolumeSnapshotReuseDoesNotNeedTheVolumeAvailable(t *testing.T) {
	fakeClock(t)
	v := newVolFake(t)
	v.attachedVolume = true // v1 is in-use
	v.snapsBody = `{"snapshots":[` + snap("sn1", "v1", "snap", "available") + `]}`
	v.snaps = []string{"available"}
	if _, err := run(snapshotArgs...); err != nil || len(v.posts) != 0 {
		t.Fatalf("%v posts %v", err, v.posts)
	}
}

func TestVolumeSnapshotRefusesAnExistingSnapshotThatCannotBecomeAvailable(t *testing.T) {
	for status, want := range map[string]string{
		"error":    "in status error: delete it",
		"deleting": "in status deleting: not creating another",
	} {
		fakeClock(t)
		v := newVolFake(t)
		v.snapsBody = `{"snapshots":[` + snap("sn1", "v1", "snap", status) + `]}`
		_, err := run(snapshotArgs...)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v", status, err)
		}
		if len(v.posts) != 0 {
			t.Errorf("%s: posted %v", status, v.posts)
		}
	}
}

func TestVolumeSnapshotRefusesSeveralSnapshotsOfTheName(t *testing.T) {
	fakeClock(t)
	v := newVolFake(t)
	v.snapsBody = `{"snapshots":[` + snap("s1", "v1", "snap", "available") + `,` + snap("s2", "v1", "snap", "error") + `]}`
	_, err := run(snapshotArgs...)
	if err == nil || !strings.Contains(err.Error(), `2 snapshots of volume v1 are named "snap" (s1, s2)`) {
		t.Fatalf("err = %v", err)
	}
	if len(v.posts) != 0 {
		t.Fatalf("posted %v", v.posts)
	}
}

func TestVolumeSnapshotIgnoresSnapshotsOfAnotherNameOrVolume(t *testing.T) {
	fakeClock(t)
	v := newVolFake(t)
	v.snapsBody = `{"snapshots":[` + snap("o1", "v9", "snap", "available") + `,` + snap("o2", "v1", "elsewhere", "available") + `]}`
	v.snaps = []string{"available"}
	if _, err := run(snapshotArgs...); err != nil || len(v.posts) != 1 {
		t.Fatalf("%v posts %v", err, v.posts)
	}
}

func TestVolumeFromImageChecksTheImageBeforeCreating(t *testing.T) {
	for name, c := range map[string]struct{ image, want string }{
		"queued":   {`{"id":"i1","status":"queued","min_disk":0}`, "image i1 is queued: only an active image"},
		"too big":  {`{"id":"i1","status":"active","min_disk":61}`, "--size-gb 60 is below the 61 GB the image i1 requires"},
		"conflict": {`{"id":"i1","status":"deactivated","min_disk":0}`, "is deactivated"},
	} {
		fakeClock(t)
		v := newVolFake(t)
		v.image = c.image
		_, err := run(fromImage...)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v", name, err)
		}
		if len(v.posts) != 0 {
			t.Errorf("%s: posted %v", name, v.posts)
		}
	}
}

func TestVolumeFromImageAcceptsAnImageAtTheBound(t *testing.T) {
	fakeClock(t)
	v := newVolFake(t)
	v.image = `{"id":"i1","status":"active","min_disk":60}` // --size-gb is exactly min_disk
	v.statuses = []string{"available"}
	if _, err := run(fromImage...); err != nil || len(v.posts) != 1 {
		t.Fatalf("%v posts %v", err, v.posts)
	}
}

func TestVolumeFromImageReportsAnUnreadableImage(t *testing.T) {
	fakeClock(t)
	v := newVolFake(t)
	args := append([]string{}, fromImage...)
	args[2] = "--image=gone"
	_, err := run(args...)
	if err == nil || !strings.Contains(err.Error(), "image gone") || len(v.posts) != 0 {
		t.Fatalf("err = %v posts %v", err, v.posts)
	}
}

func TestVolumeVerbsRefuseANonPositiveTimeout(t *testing.T) {
	for _, base := range [][]string{fromImage, snapshotArgs} {
		for _, d := range []string{"0s", "-1s"} {
			fakeClock(t)
			v := newVolFake(t)
			_, err := run(append(append([]string{}, base...), "--timeout="+d)...)
			if err == nil || !strings.Contains(err.Error(), "--timeout must be positive") || len(v.posts) != 0 {
				t.Errorf("%s %s: err = %v posts %v", base[1], d, err, v.posts)
			}
		}
		fakeClock(t)
		v := newVolFake(t)
		v.statuses, v.snaps = []string{"available"}, []string{"available"}
		if _, err := run(append(append([]string{}, base...), "--timeout=1s")...); err != nil {
			t.Errorf("%s 1s: %v", base[1], err)
		}
	}
}

func TestIncompleteLineGoesToStderrNotStdout(t *testing.T) {
	fakeClock(t)
	v := newVolFake(t)
	v.statuses, v.snaps = []string{"downloading"}, []string{"creating"}
	var out, errw bytes.Buffer
	err := volumeFromImageCLI(context.Background(), "test", "i1", "g", 60, 5*time.Second, &out, &errw)
	if err == nil || out.Len() != 0 || !strings.Contains(errw.String(), "volume-from-image incomplete: volume nv is kept") {
		t.Fatalf("volume: %v out %q err %q", err, out.String(), errw.String())
	}
	out.Reset()
	errw.Reset()
	err = volumeSnapshot(context.Background(), "test", "v1", "s", 5*time.Second, &out, &errw)
	if err == nil || out.Len() != 0 || !strings.Contains(errw.String(), "volume-snapshot incomplete: snapshot sn1 is kept") {
		t.Fatalf("snapshot: %v out %q err %q", err, out.String(), errw.String())
	}
}

// flaky answers code to the first n GETs of path, or to every call that is not
// a multiple of every when n < 0, and counts the GETs it saw.
type flaky struct {
	mu    sync.Mutex
	seen  int
	n     int
	every int
	code  int
}

func (f *flaky) wrap(next http.Handler, path string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == path {
			f.mu.Lock()
			f.seen++
			bad := f.seen <= f.n || (f.every > 0 && f.seen%f.every != 0)
			f.mu.Unlock()
			if bad {
				http.Error(w, `{"error":"flaky"}`, f.code)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func TestWaitToleratesFourTransientFailuresInARow(t *testing.T) {
	fakeClock(t)
	v := newVolFake(t)
	fl := &flaky{n: 4, code: 503}
	v.srv.Config.Handler = fl.wrap(v.srv.Config.Handler, "/volume/v3/p1/volumes/nv")
	v.statuses = []string{"available"}
	if out, err := run(fromImage...); err != nil || !strings.Contains(out, "volume available") {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestWaitGivesUpAfterFiveTransientFailuresInARow(t *testing.T) {
	fakeClock(t)
	v := newVolFake(t)
	fl := &flaky{n: 5, code: 503}
	v.srv.Config.Handler = fl.wrap(v.srv.Config.Handler, "/volume/v3/p1/volumes/nv")
	v.statuses = []string{"available"}
	_, err := run(fromImage...)
	if err == nil || !strings.Contains(err.Error(), "volume nv") || fl.seen != 5 {
		t.Fatalf("err = %v after %d looks", err, fl.seen)
	}
}

func TestWaitCountsOnlyFailuresInARow(t *testing.T) {
	fakeClock(t)
	v := newVolFake(t)
	// four failures, then one answer, over and over: sixteen failures, never five in a row
	fl := &flaky{every: 5, code: 502}
	v.srv.Config.Handler = fl.wrap(v.srv.Config.Handler, "/volume/v3/p1/volumes/nv")
	v.statuses = []string{"creating", "creating", "creating", "available"}
	if out, err := run(fromImage...); err != nil || !strings.Contains(out, "volume available") {
		t.Fatalf("%v after %d looks\n%s", err, fl.seen, out)
	}
}

func TestWaitFailsAtOnceOnAClientError(t *testing.T) {
	fakeClock(t)
	v := newVolFake(t)
	fl := &flaky{n: 1, code: 404}
	v.srv.Config.Handler = fl.wrap(v.srv.Config.Handler, "/volume/v3/p1/volumes/nv")
	v.statuses = []string{"available"}
	_, err := run(fromImage...)
	if err == nil || fl.seen != 1 {
		t.Fatalf("err = %v after %d looks", err, fl.seen)
	}
}

func TestTransient(t *testing.T) {
	if !transient(errors.New("dial tcp: connection refused")) {
		t.Error("a network error is transient")
	}
	for name, err := range map[string]error{
		"cancelled": fmt.Errorf("x: %w", context.Canceled),
		"deadline":  fmt.Errorf("x: %w", context.DeadlineExceeded),
		"too large": fmt.Errorf("x: %w", errBodyTooLarge),
	} {
		if transient(err) {
			t.Errorf("%s must not be retried", name)
		}
	}
}
