package main

// Witness tests for the review of go-fleettools/fleettools#578. Each is red at
// head f8d3c2a7a186f1a1919c30bbf838405dd708868e.

import (
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// The idempotent path exits 0 for a volume of the name that is attached to
// NO server: exactly the state the tool's own "volume is kept" failure leaves.
// A re-run can never finish the attach, yet reports success.
func TestReviewVolumeAttachExistingUnattachedVolumeIsNotSuccess(t *testing.T) {
	v := newVAFake(t)
	v.vols["vol9"] = map[string]any{"id": "vol9", "name": "data-4", "size": 5, "status": "available", "attachments": []any{}}
	v.order = append(v.order, "vol9")
	out, err := run(cloudArg, "volume", "create", "--id=s1", "--server=vm-4", "--name=data-4", "--size-gb=5", "--confirm")
	if err == nil && !v.isAttached() {
		t.Fatalf("exit 0 while volume data-4 is attached to nothing:\n%s", out)
	}
}

// Same for a volume of the name attached to ANOTHER server: exit 0, and
// server s1 has no disk.
func TestReviewVolumeAttachExistingVolumeOnAnotherServerIsNotSuccess(t *testing.T) {
	v := newVAFake(t)
	v.vols["vol9"] = map[string]any{"id": "vol9", "name": "data-4", "size": 5, "status": "in-use",
		"attachments": []any{map[string]any{"server_id": "s2", "device": "/dev/vdb"}}}
	v.order = append(v.order, "vol9")
	out, err := run(cloudArg, "volume", "create", "--id=s1", "--server=vm-4", "--name=data-4", "--size-gb=5", "--confirm")
	if err == nil {
		t.Fatalf("exit 0 while data-4 is attached to s2, not s1:\n%s", out)
	}
}

// Nova answers the attach POST once the volume is reserved; if the compute
// host then fails, Cinder rolls the volume back to "available". The in-use wait
// treats that terminal state as "not yet" and polls for the whole --timeout.
func TestReviewVolumeAttachRolledBackAttachFailsFast(t *testing.T) {
	v := newVAFake(t)
	var polls atomic.Int32
	var attachSent atomic.Bool
	next := v.f.srv.Config.Handler
	v.f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/os-volume_attachments") {
			attachSent.Store(true)
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"volumeAttachment":{"volumeId":"vol1","device":"/dev/vdb"}}`)
			return // the volume stays "available": the attach was rolled back
		}
		if attachSent.Load() && r.Method == "GET" && r.URL.Path == "/volume/v3/p1/volumes/vol1" {
			polls.Add(1)
		}
		next.ServeHTTP(w, r)
	})
	_, err := run(cloudArg, "volume", "create", "--id=s1", "--server=vm-4", "--name=data-4", "--size-gb=5", "--confirm")
	if err == nil {
		t.Fatal("a rolled-back attach reported success")
	}
	if n := polls.Load(); n > 3 {
		t.Fatalf("polled %d times after the attach on a volume back to available (err: %v)", n, err)
	}
}

// --timeout is documented as the bound of each wait, but one stalled GET has
// no deadline: the provider's http.Client has no Timeout and the context none.
func TestReviewVolumeAttachTimeoutBoundsAStalledLook(t *testing.T) {
	v := newVAFake(t)
	release := make(chan struct{})
	next := v.f.srv.Config.Handler
	v.f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && r.URL.Path == "/volume/v3/p1/volumes/vol1" {
			<-release
		}
		next.ServeHTTP(w, r)
	})
	done := make(chan error, 1)
	go func() {
		_, err := run(cloudArg, "volume", "create", "--id=s1", "--server=vm-4", "--name=data-4", "--size-gb=5", "--confirm", "--timeout=1s")
		done <- err
	}()
	defer close(release)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("--timeout=1s: still waiting on one volume GET after 5 s")
	}
}
