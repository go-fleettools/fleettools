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
	meta := `"volume_image_metadata":{"image_id":"i1"}`
	if status == "creating" || status == "downloading" {
		meta = "" // Cinder records the image only after the copy ends
	}
	return volWith(id, name, status, 60, meta)
}

// volWith is a listed volume of the given size; meta is a raw JSON member (or "").
func volWith(id, name, status string, size int, meta string) string {
	if meta != "" {
		meta = "," + meta
	}
	return fmt.Sprintf(`{"id":%q,"name":%q,"size":%d,"status":%q%s}`, id, name, size, status, meta)
}

// dupAfterPost makes the listing at path answer body once a POST was made.
func dupAfterPost(v *volFake, path, body string) {
	h := v.srv.Config.Handler
	v.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		v.vmu.Lock()
		posted := len(v.posts) > 0
		v.vmu.Unlock()
		if posted && r.Method == http.MethodGet && r.URL.Path == path {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, body)
			return
		}
		h.ServeHTTP(w, r)
	})
}

func TestVolumeFromImageRefusesAReusedVolumeOfAnotherImageSizeOrUnknownSource(t *testing.T) {
	for name, tc := range map[string]struct{ list, want string }{
		"other image": {volWith("nv", "golden", "available", 60, `"volume_image_metadata":{"image_id":"old"}`), "was made from image old, not i1"},
		"smaller":     {volWith("nv", "golden", "available", 59, `"volume_image_metadata":{"image_id":"i1"}`), "59 GB, smaller than --size-gb 60"},
		"no metadata": {volWith("nv", "golden", "available", 60, ""), "no volume_image_metadata image_id"},
		"no image_id": {volWith("nv", "golden", "available", 60, `"volume_image_metadata":{"x":"y"}`), "no volume_image_metadata image_id"},
	} {
		fakeClock(t)
		v := newVolFake(t)
		v.volList = `{"volumes":[` + tc.list + `]}`
		_, err := run(fromImage...)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v", name, err)
		}
		if len(v.posts) != 0 {
			t.Errorf("%s: posted %v", name, v.posts)
		}
	}
}

func TestVolumeFromImageReusesALargerVolumeOfTheSameImage(t *testing.T) {
	fakeClock(t)
	v := newVolFake(t)
	v.volList = `{"volumes":[` + volWith("nv", "golden", "available", 61, `"volume_image_metadata":{"image_id":"i1"}`) + `]}`
	v.statuses = []string{"available"}
	if _, err := run(fromImage...); err != nil || len(v.posts) != 0 {
		t.Fatalf("%v posts %v", err, v.posts)
	}
}

func TestVolumeFromImageStopsWhenTheListAfterCreateHasTwo(t *testing.T) {
	fakeClock(t)
	v := newVolFake(t)
	dupAfterPost(v, "/volume/v3/p1/volumes/detail", `{"volumes":[`+vol("nv", "golden", "creating")+`,`+vol("other", "golden", "creating")+`]}`)
	v.statuses = []string{"available"}
	var out, errw bytes.Buffer
	err := volumeFromImageCLI(context.Background(), "test", "i1", "golden", 60, time.Minute, &out, &errw)
	if err == nil || !strings.Contains(err.Error(), "nv, other") || !strings.Contains(errw.String(), "nv, other") || out.Len() != 0 {
		t.Fatalf("err %v out %q errw %q", err, out.String(), errw.String())
	}
	if len(v.deleted) != 0 {
		t.Fatalf("deleted %v", v.deleted)
	}
}

func TestVolumeSnapshotStopsWhenTheListAfterCreateHasTwo(t *testing.T) {
	fakeClock(t)
	v := newVolFake(t)
	dupAfterPost(v, "/volume/v3/p1/snapshots", `{"snapshots":[`+snap("sn1", "v1", "snap", "creating")+`,`+snap("other", "v1", "snap", "creating")+`]}`)
	v.snaps = []string{"available"}
	var out, errw bytes.Buffer
	err := volumeSnapshot(context.Background(), "test", "v1", "snap", time.Minute, &out, &errw)
	if err == nil || !strings.Contains(err.Error(), "sn1, other") || !strings.Contains(errw.String(), "sn1, other") || out.Len() != 0 {
		t.Fatalf("err %v out %q errw %q", err, out.String(), errw.String())
	}
	if len(v.deleted) != 0 {
		t.Fatalf("deleted %v", v.deleted)
	}
}

// failList makes GET path answer 403.
func failList(v *volFake, path string) {
	h := v.srv.Config.Handler
	v.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == path {
			http.Error(w, `{"error":"no"}`, http.StatusForbidden)
			return
		}
		h.ServeHTTP(w, r)
	})
}

func TestVolumeVerbsStopWhenTheLookupByNameFails(t *testing.T) {
	fakeClock(t)
	v := newVolFake(t)
	failList(v, "/volume/v3/p1/volumes/detail")
	_, err := run(fromImage...)
	if err == nil || !strings.Contains(err.Error(), `look up volume "golden"`) || len(v.posts) != 0 {
		t.Fatalf("volume: err %v posts %v", err, v.posts)
	}
	fakeClock(t)
	v = newVolFake(t)
	failList(v, "/volume/v3/p1/snapshots")
	_, err = run(snapshotArgs...)
	if err == nil || !strings.Contains(err.Error(), `look up snapshot "snap"`) || len(v.posts) != 0 {
		t.Fatalf("snapshot: err %v posts %v", err, v.posts)
	}
}

func TestVolumeVerbsDocumentTheConcurrencyLimit(t *testing.T) {
	for _, verb := range []string{"volume-from-image", "volume-snapshot"} {
		out, err := run(cloudArg, verb, "--help")
		if err != nil || !strings.Contains(out, "Cinder cannot prevent it") || !strings.Contains(out, "refuses the duplicates") {
			t.Errorf("%s: %v\n%s", verb, err, out)
		}
	}
}

func TestVolumeSnapshotReuseIsPinnedToTheVolume(t *testing.T) {
	fakeClock(t)
	v := newVolFake(t)
	// the same name on ANOTHER volume must not be reused
	v.snapsBody = `{"snapshots":[` + snap("o1", "v9", "snap", "available") + `]}`
	v.snaps = []string{"available"}
	if _, err := run(snapshotArgs...); err != nil || len(v.posts) != 1 {
		t.Fatalf("%v posts %v", err, v.posts)
	}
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
	v.getMeta = `"volume_image_metadata":{"image_id":"i1"}`
	out, err := run(fromImage...)
	if err != nil || !strings.Contains(out, "volume available: id=nv") {
		t.Fatalf("%v\n%s", err, out)
	}
	if len(v.posts) != 0 {
		t.Fatalf("posted %v", v.posts)
	}
}

func TestVolumeFromImageRefusesADownloadingVolumeOfAnotherImageAfterTheWait(t *testing.T) {
	for _, status := range []string{"creating", "downloading"} {
		fakeClock(t)
		v := newVolFake(t)
		v.volList = `{"volumes":[` + vol("nv", "golden", status) + `]}`
		v.statuses = []string{status, "available"}
		v.getMeta = `"volume_image_metadata":{"image_id":"old"}`
		_, err := run(fromImage...)
		if err == nil || !strings.Contains(err.Error(), "was made from image old, not i1") {
			t.Errorf("%s: err = %v", status, err)
		}
		if len(v.posts) != 0 || len(v.deleted) != 0 {
			t.Errorf("%s: posted %v deleted %v", status, v.posts, v.deleted)
		}
	}
}

func TestVolumeFromImageRefusesADownloadingVolumeWithNoImageAfterTheWait(t *testing.T) {
	fakeClock(t)
	v := newVolFake(t)
	v.volList = `{"volumes":[` + vol("nv", "golden", "downloading") + `]}`
	v.statuses = []string{"downloading", "available"}
	_, err := run(fromImage...)
	if err == nil || !strings.Contains(err.Error(), "no volume_image_metadata image_id") || len(v.posts) != 0 {
		t.Fatalf("err = %v posts %v", err, v.posts)
	}
}

func TestVolumeFromImageRefusesADownloadingVolumeThatTimesOutOrFails(t *testing.T) {
	for name, tc := range map[string]struct {
		statuses []string
		want     string
	}{
		"timeout": {[]string{"downloading"}, "still downloading after 10s"},
		"error":   {[]string{"downloading", "error"}, "ended in status error"},
	} {
		fakeClock(t)
		v := newVolFake(t)
		v.volList = `{"volumes":[` + vol("nv", "golden", "downloading") + `]}`
		v.statuses = tc.statuses
		v.getMeta = `"volume_image_metadata":{"image_id":"i1"}`
		var out, errw bytes.Buffer
		err := volumeFromImageCLI(context.Background(), "test", "i1", "golden", 60, 10*time.Second, &out, &errw)
		if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(errw.String(), "nothing was deleted") {
			t.Errorf("%s: err = %v stderr %q", name, err, errw.String())
		}
		if len(v.posts) != 0 || len(v.deleted) != 0 {
			t.Errorf("%s: posted %v deleted %v", name, v.posts, v.deleted)
		}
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
