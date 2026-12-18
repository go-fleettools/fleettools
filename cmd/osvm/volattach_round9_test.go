package main

// Round 9 regression tests: the type, the blank check, the state named, the
// empty id, the quota arithmetic, the terminal text.

import (
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/gophercloud/gophercloud/v2/openstack/blockstorage/v3/quotasets"
)

var typedArgs = []string{cloudArg, "volume", "create", "--id=s1", "--server=vm-4", "--name=data-4", "--size-gb=200", "--type=ceph", "--confirm"}

// An existing available volume of the name and size but of ANOTHER type is
// refused: --type is compared on the idempotent path.
func TestRev578r8ExistingVolumeOfAnotherTypeIsRefused(t *testing.T) {
	v := newVAFake(t)
	existing(v, 200, "available", []any{})
	v.vols["vol1"]["volume_type"] = "hdd"
	out, err := run(typedArgs...)
	if err == nil || !strings.Contains(err.Error(), `has type hdd, not the ceph asked`) || v.isAttached() || len(v.mutations()) != 0 {
		t.Fatalf("err=%v out=%s mutations=%v", err, out, v.mutations())
	}
}

// The same volume with the type asked is attached.
func TestRev578r8ExistingVolumeOfTheTypeAskedIsAttached(t *testing.T) {
	v := newVAFake(t)
	existing(v, 200, "available", []any{})
	v.vols["vol1"]["volume_type"] = "ceph"
	out, err := run(typedArgs...)
	if err != nil || !v.isAttached() {
		t.Fatalf("err=%v out=%s", err, out)
	}
}

// A kept volume that is bootable, made from a snapshot, a volume or an image
// is somebody's data: refused, nothing sent. An empty one is still attached.
func TestRev578r8ExistingVolumeNotProvablyBlankIsRefused(t *testing.T) {
	for name, set := range map[string]func(m map[string]any){
		"bootable":   func(m map[string]any) { m["bootable"] = "true" },
		"snapshot":   func(m map[string]any) { m["snapshot_id"] = "snap1" },
		"source vol": func(m map[string]any) { m["source_volid"] = "vol0" },
		"image":      func(m map[string]any) { m["volume_image_metadata"] = map[string]any{"image_id": "i1"} },
	} {
		t.Run(name, func(t *testing.T) {
			v := newVAFake(t)
			existing(v, 200, "available", []any{})
			set(v.vols["vol1"])
			out, err := run(vaSecArgs...)
			if err == nil || !strings.Contains(err.Error(), "not provably empty") || v.isAttached() || len(v.mutations()) != 0 {
				t.Fatalf("err=%v out=%s mutations=%v", err, out, v.mutations())
			}
		})
	}
	v := newVAFake(t)
	existing(v, 200, "available", []any{})
	v.vols["vol1"]["bootable"] = "false"
	if out, err := run(vaSecArgs...); err != nil || !v.isAttached() {
		t.Fatalf("a blank volume: err=%v out=%s", err, out)
	}
}

// A volume of the name attached to THIS server but still "attaching" is
// refused, and the reason names its state.
func TestRev578r8AttachingOnThisServerIsRefused(t *testing.T) {
	v := newVAFake(t)
	existing(v, 200, "attaching", []any{map[string]any{"server_id": "s1", "device": "/dev/vdb"}})
	_, err := run(vaSecArgs...)
	if err == nil {
		t.Fatal("exit 0 on an attaching volume")
	}
	if !strings.Contains(err.Error(), `is in state attaching on server vm-4, not attached yet`) {
		t.Fatalf("err=%v", err)
	}
	if len(v.mutations()) != 0 {
		t.Fatalf("sent %v", v.mutations())
	}
}

// After the attach is accepted, a volume that stays "reserved" ends in the
// --timeout bound, reports what is still there, and says the volume is kept.
func TestRev578r8AttachStuckReservedTimesOutAndKeeps(t *testing.T) {
	v := newVAFake(t)
	v.answer(200, `{"volume":{"id":"vol1","name":"data-4","size":200,"status":"reserved","attachments":[]}}`,
		func(r *http.Request) bool { return volGET(r) && v.isAttached() })
	out, err := run(append(append([]string(nil), vaSecArgs...), "--timeout=5s")...)
	if err == nil || !strings.Contains(err.Error(), "still reserved after 5s") {
		t.Fatalf("err=%v out=%s", err, out)
	}
	if !strings.Contains(out, "volume vol1 is kept") {
		t.Fatalf("no kept notice:\n%s", out)
	}
	if strings.Contains(out, "attached: volume=") {
		t.Fatalf("an attached line on failure:\n%s", out)
	}
}

// The re-run after that timeout, once Nova finished, is exit 0 with no request
// that mutates.
func TestRev578r8RerunAfterAKeptAttachIsIdempotent(t *testing.T) {
	v := newVAFake(t)
	existing(v, 200, "available", []any{})
	if _, err := run(vaSecArgs...); err != nil {
		t.Fatal(err)
	}
	before := len(v.mutations())
	out, err := run(vaSecArgs...)
	if err != nil || len(v.mutations()) != before || !strings.Contains(out, "already attached to server") || !strings.Contains(out, "device=/dev/vdb") {
		t.Fatalf("err=%v mutations=%v out=%s", err, v.mutations()[before:], out)
	}
}

// checkID refuses the empty string: an existing volume listed with id "" is
// refused.
func TestRev578r8ExistingVolumeWithAnEmptyIDIsRefused(t *testing.T) {
	v := newVAFake(t)
	v.answer(200, `{"volumes":[{"id":"","name":"data-4","size":200,"status":"in-use","attachments":[{"server_id":"s1","device":"/dev/vdb"}]}]}`,
		func(r *http.Request) bool {
			return r.Method == "GET" && (r.URL.Path == "/volume/v3/p1/volumes/detail" || r.URL.Path == "/volume/v3/p1/volumes")
		})
	out, err := run(vaSecArgs...)
	if err == nil || !strings.Contains(err.Error(), "is not an id") {
		t.Fatalf("err=%v out=%s", err, out)
	}
}

func TestRev578r8CheckIDRefusesDots(t *testing.T) {
	for _, id := range []string{"", ".", ".."} {
		if checkID("x", id) == nil {
			t.Errorf("checkID accepted %q", id)
		}
	}
	if checkID("x", "a.b") != nil {
		t.Error("checkID refused a.b")
	}
}

func TestQuotaRoomRefusesWrappingArithmetic(t *testing.T) {
	const m = int(^uint(0) >> 1)
	var u quotasets.QuotaUsageSet
	u.Gigabytes = quotasets.QuotaUsage{InUse: m, Reserved: m, Limit: 100}
	u.Volumes = quotasets.QuotaUsage{Limit: -1}
	if quotaRoom(u, 1) == nil {
		t.Fatal("a wrapped sum passed the quota")
	}
	u.Gigabytes = quotasets.QuotaUsage{Limit: -1}
	u.Volumes = quotasets.QuotaUsage{InUse: m, Reserved: m, Limit: 10}
	if quotaRoom(u, 1) == nil {
		t.Fatal("a wrapped volume count passed the quota")
	}
}

func TestCleanTextCoversC1BidiAndRawBytes(t *testing.T) {
	for _, r := range []rune{0x202e, 0x2066, 0x200f, 0xfeff, 0x85, 0x2028} {
		s := "a" + string(r) + "b"
		if got := cleanText(s); got == s || strings.ContainsRune(got, r) {
			t.Errorf("cleanText(%U) = %q", r, got)
		}
	}
	for _, s := range []string{"a\x9bb", "a\xffb"} {
		got := cleanText(s)
		if got == s || strings.ContainsAny(got, "\x9b\xff") {
			t.Errorf("cleanText(%q) = %q", s, got)
		}
	}
	if cleanText("plain é text") != "plain é text" {
		t.Error("plain text changed")
	}
}

func TestCapTextBoundsAndKeepsRunes(t *testing.T) {
	long := strings.Repeat("é", maxErrText)
	got := capText(long)
	if len(got) > maxErrText+64 || !strings.Contains(got, "truncated") || !utf8.ValidString(got) {
		t.Fatalf("len=%d valid=%v", len(got), utf8.ValidString(got))
	}
	if capText("short") != "short" {
		t.Error("short text changed")
	}
}

// A create answered with id "" is caught by the duplicate check, not by
// checkID: the run fails and names no volume to keep.
func TestRev578r8CreatedEmptyIDIsCaughtLater(t *testing.T) {
	v := newVAFake(t)
	v.answer(202, `{"volume":{"id":"","name":"data-4","size":200,"status":"creating"}}`, isVolumeCreate)
	out, err := run(vaSecArgs...)
	if err == nil || v.isAttached() {
		t.Fatalf("err=%v out=%s", err, out)
	}
	t.Logf("err=%v\nout=%s", err, out)
}
