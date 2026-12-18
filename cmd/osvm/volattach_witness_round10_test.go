package main

import (
	"strings"
	"testing"
)

// Witnesses for round 10 of go-fleettools/fleettools#578. The first two are the
// reviewer's, ported: they fail under the mutant that limits the
// "attached to another server" guard to in-use volumes and relaxes the
// available branch to Status == "available".

// An existing volume of the name whose attachment names another server ends in
// a refusal and sends nothing. isAttached() counts an attach to ANY server, so
// an `err == nil && !v.isAttached()` check accepts a run that re-attaches the
// other server's volume and exits 0. This test does not.
func TestWitness578rAnotherServerIsRefusedAndSendsNothing(t *testing.T) {
	v := newVAFake(t)
	v.vols["vol1"] = map[string]any{"id": "vol1", "name": "data-4", "size": 200, "status": "available",
		"metadata":    map[string]any{attachMarkerKey: "s1"},
		"attachments": []any{map[string]any{"server_id": "s2", "device": "/dev/vdb"}}}
	v.order = append(v.order, "vol1")
	out, err := run(vaSecArgs...)
	if err == nil {
		t.Fatalf("exit 0 for a volume attached to s2:\n%s", out)
	}
	if m := v.mutations(); len(m) != 0 {
		t.Fatalf("sent %v for a volume attached to s2", m)
	}
}

// Success only when vol1 ends attached to s1, not merely when something is
// attached somewhere.
func TestWitness578rKeptVolumeEndsOnTheNamedServer(t *testing.T) {
	v := newVAFake(t)
	existing(v, 200, "available", []any{})
	out, err := run(vaSecArgs...)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if v.attached["vol1"] != "s1" {
		t.Fatalf("attached %v, want vol1 on s1", v.attached)
	}
}

// Round 10: a create writes the mark naming the target server.
func TestVolumeAttachCreateWritesTheServerMark(t *testing.T) {
	v := newVAFake(t)
	if out, err := run(vaSecArgs...); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if b := v.bodies[0]; !strings.Contains(b, `"metadata":{"`+attachMarkerKey+`":"s1"}`) {
		t.Fatalf("create body %s", b)
	}
}

// Round 10: an available, unattached, right-size volume this command did not
// create is refused and kept, in a dry run and with --confirm; nothing is sent.
func TestVolumeAttachRefusesAKeptDataVolumeWithoutTheMark(t *testing.T) {
	for name, meta := range map[string]map[string]any{
		"no metadata":        nil,
		"empty metadata":     {},
		"other server":       {attachMarkerKey: "s2"},
		"unrelated metadata": {"owner": "s1"},
		"empty mark":         {attachMarkerKey: ""},
	} {
		for _, confirm := range []bool{false, true} {
			t.Run(name, func(t *testing.T) {
				v := newVAFake(t)
				existingUnmarked(v, 200, "available", []any{})
				if meta != nil {
					v.vols["vol1"]["metadata"] = meta
				}
				args := []string{cloudArg, "volume", "create", "--id=s1", "--server=vm-4", "--name=data-4", "--size-gb=200"}
				if confirm {
					args = append(args, "--confirm")
				}
				out, err := run(args...)
				if err == nil || !strings.Contains(err.Error(), "was not created by volume create for server s1") {
					t.Fatalf("err=%v out=%s", err, out)
				}
				if strings.Contains(out, "plan: attach the existing") {
					t.Fatalf("a plan was printed for a refused volume:\n%s", out)
				}
				if m := v.mutations(); len(m) != 0 || v.isAttached() {
					t.Fatalf("sent %v, attached %v", m, v.attached)
				}
			})
		}
	}
}

// Round 10: a run that created the volume, failed to attach it, is resumed by
// the re-run: the mark written at create time is what the re-run reads.
func TestVolumeAttachResumesTheVolumeItCreated(t *testing.T) {
	v := newVAFake(t)
	next := v.f.srv.Config.Handler
	v.f.srv.Config.Handler = failing(next, "POST /compute/v2.1/servers/s1/os-volume_attachments")
	if _, err := run(vaSecArgs...); err == nil {
		t.Fatal("the attach was made to fail and the run succeeded")
	}
	v.f.srv.Config.Handler = next
	out, err := run(vaSecArgs...)
	if err != nil || v.attached["vol1"] != "s1" {
		t.Fatalf("err=%v attached=%v\n%s", err, v.attached, out)
	}
	if len(v.bodies) != 1 {
		t.Fatalf("a second volume was created: %d create bodies", len(v.bodies))
	}
}
