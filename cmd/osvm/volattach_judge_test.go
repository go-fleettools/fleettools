package main

import (
	"net/http"
	"strings"
	"testing"
)

// existing seeds the volume of the name as this command leaves it after a run
// that created it for server s1: the metadata names s1.
func existing(v *vaFake, size int, status string, att []any) {
	existingUnmarked(v, size, status, att)
	v.vols["vol1"]["metadata"] = map[string]any{attachMarkerKey: "s1"}
}

// existingUnmarked seeds a volume of the name that this command did not create
// (no metadata): it may be a kept data volume.
func existingUnmarked(v *vaFake, size int, status string, att []any) {
	v.vols["vol1"] = map[string]any{"id": "vol1", "name": "data-4", "size": size, "status": status, "attachments": att}
	v.order = append(v.order, "vol1")
}

func volGET(r *http.Request) bool {
	return r.Method == "GET" && r.URL.Path == "/volume/v3/p1/volumes/vol1"
}

// An existing volume of the name is judged, not just printed.
func TestVolumeAttachJudgesAnExistingVolume(t *testing.T) {
	cases := []struct {
		name   string
		size   int
		status string
		att    []any
		args   []string
		wantOK bool
		want   string // substring of the error
		attach bool
	}{
		{"available dry run", 200, "available", []any{}, nil, true, "", false},
		{"available confirmed", 200, "available", []any{}, []string{"--confirm"}, true, "", true},
		{"wrong size", 5, "available", []any{}, []string{"--confirm"}, false, "is 5 GiB, not the 200 GiB asked", false},
		{"creating", 200, "creating", []any{}, []string{"--confirm"}, false, `is "creating" and not attached`, false},
		{"error", 200, "error", []any{}, []string{"--confirm"}, false, `is "error" and not attached`, false},
		{"available but attached to another server", 200, "available", []any{map[string]any{"server_id": "s2", "device": "/dev/vdb"}}, []string{"--confirm"}, false, "attached to another server", false},
		{"other server", 200, "in-use", []any{map[string]any{"server_id": "s2", "device": "/dev/vdb"}}, []string{"--confirm"}, false, "attached to another server", false},
		{"this server", 200, "in-use", []any{map[string]any{"server_id": "s1", "device": "/dev/vdb"}}, []string{"--confirm"}, true, "", false},
		{"this server bad device", 200, "in-use", []any{map[string]any{"server_id": "s1", "device": "x y"}}, []string{"--confirm"}, false, "not a device path", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			v := newVAFake(t)
			existing(v, c.size, c.status, c.att)
			args := append([]string{cloudArg, "volume", "create", "--id=s1", "--server=vm-4", "--name=data-4", "--size-gb=200"}, c.args...)
			out, err := run(args...)
			if c.wantOK != (err == nil) {
				t.Fatalf("err=%v out=%s", err, out)
			}
			if err != nil && !strings.Contains(err.Error(), c.want) {
				t.Errorf("error %q lacks %q", err, c.want)
			}
			if c.attach != (len(v.mutations()) > 0 && v.isAttached()) {
				t.Errorf("attach=%v, mutations %v", c.attach, v.mutations())
			}
			if !c.attach && len(v.mutations()) != 0 {
				t.Errorf("sent %v", v.mutations())
			}
		})
	}
}

// A wait that ends in error fails at once and keeps the volume.
func TestVolumeAttachWaitEndsInError(t *testing.T) {
	v := newVAFake(t)
	v.answer(200, `{"volume":{"id":"vol1","name":"data-4","size":200,"status":"error"}}`, volGET)
	out, err := run(vaSecArgs...)
	if err == nil || !strings.Contains(err.Error(), "ended in status error") {
		t.Fatalf("err=%v out=%s", err, out)
	}
	if v.isAttached() {
		t.Error("a volume in error was attached")
	}
}

// A wait that never ends is bounded by --timeout, at each stage.
func TestVolumeAttachWaitTimesOut(t *testing.T) {
	v := newVAFake(t)
	v.answer(200, `{"volume":{"id":"vol1","name":"data-4","size":200,"status":"creating"}}`, volGET)
	_, err := run(append(append([]string(nil), vaSecArgs...), "--timeout=5s")...)
	if err == nil || !strings.Contains(err.Error(), "still creating after 5s") {
		t.Fatalf("err=%v", err)
	}
}

// Another volume answering the duplicate check is not the one just created.
func TestVolumeAttachDuplicateCheckComparesTheID(t *testing.T) {
	v := newVAFake(t)
	v.answer(200, `{"volumes":[{"id":"other","name":"data-4","size":200,"status":"available","attachments":[]}]}`,
		func(r *http.Request) bool {
			return r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/volume/v3/p1/volumes") && r.URL.Path != "/volume/v3/p1/volumes/vol1" && v.created()
		})
	_, err := run(vaSecArgs...)
	if err == nil || !strings.Contains(err.Error(), "created volume") {
		t.Fatalf("err=%v", err)
	}
}
