package main

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// rsManifest writes a manifest to a fresh directory and returns its path.
func rsManifest(t *testing.T, mut func(m *manifest)) string {
	t.Helper()
	m := &manifest{
		Version: 1, Created: "2026-12-15T10:00:00Z", Project: "p1", Server: manifestServer{ID: "s1", Name: "vm"}, FlavorID: "f1", Keypair: "k",
		SecurityGroups: []string{"sg-a", "sg-b"}, Networks: []manifestNet{{Name: "private-network", ID: "n1", FixedIP: "192.168.1.94"}},
		Zone: "nova", Metadata: map[string]string{"owner": "me"}, Volumes: []manifestVolume{{ID: "v2", Device: "/dev/vdb"}}, ImageID: "ib1", ImageName: "vm-backup",
		ImageSize: 1024, ImageChecksum: "abc123",
	}
	if mut != nil {
		mut(m)
	}
	p := filepath.Join(t.TempDir(), "vm.json")
	if err := saveManifest(p, m); err != nil {
		t.Fatal(err)
	}
	return p
}

func rsReady(t *testing.T) *bkCloud {
	b := newBk(t)
	b.status = "ACTIVE" // the booted server, not the stopped one backup reads
	b.images["ib1"] = imageBody("ib1", "vm-backup", "active", "s1")
	b.f.portsBody = `{"ports":[]}`
	return b
}

func rsArgs(path string, extra ...string) []string {
	return with([]string{cloudArg, "server", "restore", "--manifest=" + path, "--timeout=5s"}, extra...)
}

func (b *bkCloud) created() string { return strings.Join(b.f.created, "\n") }

func TestRestoreDryRunCreatesNothing(t *testing.T) {
	b := rsReady(t)
	out, err := run(rsArgs(rsManifest(t, nil))...)
	if err != nil {
		t.Fatal(err, out)
	}
	for _, want := range []string{`plan: boot server "vm" from image "vm-backup" (ib1) flavor=f1 keypair="k" security-groups=["sg-a" "sg-b"] networks=1`, "plan: reattach volume v2 as /dev/vdb", "dry run: nothing created"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if len(b.f.created) != 0 || b.attached {
		t.Fatalf("a dry run mutated: %v attached=%v", b.f.created, b.attached)
	}
	if strings.Contains(out, "quota before") {
		t.Fatalf("a dry run read the quota:\n%s", out)
	}
}

func TestRestoreDryRunNamesAutoDevice(t *testing.T) {
	rsReady(t)
	out, err := run(rsArgs(rsManifest(t, func(m *manifest) { m.Volumes[0].Device = "" }))...)
	if err != nil || !strings.Contains(out, "plan: reattach volume v2 as auto") {
		t.Fatal(err, out)
	}
}

func TestRestoreBootsThenAttaches(t *testing.T) {
	b := rsReady(t)
	b.buildReads = 2
	b.f.coresSeq = []int{4, 10}
	out, err := run(rsArgs(rsManifest(t, nil), "--confirm", "--wait")...)
	if err != nil {
		t.Fatal(err, out)
	}
	for _, want := range []string{"quota before: project cores in use 4, ram in use 8192 MB", "server created: vm id=s1", "server ACTIVE: vm id=s1",
		"volume attached: v2", "quota after: project cores in use 10, ram in use 8192 MB", "restored: vm id=s1"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	c := b.created()
	for _, want := range []string{`"name":"vm"`, `"flavorRef":"f1"`, `"imageRef":"ib1"`, `"key_name":"k"`, `"sg-a"`, `"sg-b"`, `"fixed_ip":"192.168.1.94"`, `"uuid":"n1"`, `"owner":"me"`, `"availability_zone":"nova"`} {
		if !strings.Contains(c, want) {
			t.Errorf("boot request lacks %s:\n%s", want, c)
		}
	}
	if !b.attached || b.buildReads != 0 {
		t.Fatalf("attached=%v buildReads=%d: the volume must be attached after ACTIVE", b.attached, b.buildReads)
	}
}

func TestRestoreAttachRequestCarriesTheDevice(t *testing.T) {
	b := rsReady(t)
	if out, err := run(rsArgs(rsManifest(t, nil), "--confirm")...); err != nil {
		t.Fatal(err, out)
	}
	if c := b.created(); !strings.Contains(c, `"volumeId":"v2"`) || !strings.Contains(c, `"device":"/dev/vdb"`) {
		t.Fatalf("attach request:\n%s", c)
	}
}

func TestRestoreWithoutVolumesDoesNotWaitUnlessAsked(t *testing.T) {
	b := rsReady(t)
	b.buildReads = 100
	out, err := run(rsArgs(rsManifest(t, func(m *manifest) { m.Volumes = []manifestVolume{} }), "--confirm")...)
	if err != nil {
		t.Fatal(err, out)
	}
	if strings.Contains(out, "server ACTIVE") || b.buildReads != 100 {
		t.Fatalf("restore waited without --wait and without volumes:\n%s", out)
	}
	if !strings.Contains(out, "restored: vm id=s1") {
		t.Fatal(out)
	}
}

func TestRestoreTakenFixedIP(t *testing.T) {
	b := rsReady(t)
	b.f.portsBody = `{"ports":[{"id":"px","network_id":"n1"}]}`
	path := rsManifest(t, nil)
	out, err := run(rsArgs(path, "--confirm")...)
	if err == nil || !strings.Contains(err.Error(), "1 fixed IP(s) of the manifest are taken") {
		t.Fatalf("err = %v\n%s", err, out)
	}
	if !strings.Contains(out, "fixed IP 192.168.1.94 on network private-network is taken by port px") {
		t.Fatalf("the taken address was not named:\n%s", out)
	}
	if len(b.f.created) != 0 {
		t.Fatalf("a refused restore created: %v", b.f.created)
	}
	// the dry run refuses too: the answer must not depend on --confirm
	if _, err := run(rsArgs(path)...); err == nil {
		t.Fatal("the dry run did not refuse a taken address")
	}
	out, err = run(rsArgs(path, "--confirm", "--any-ip")...)
	if err != nil {
		t.Fatal(err, out)
	}
	if !strings.Contains(out, "is taken by port px") || !strings.Contains(out, "restored: vm") {
		t.Fatalf("output:\n%s", out)
	}
	c := b.created()
	if strings.Contains(c, "fixed_ip") || !strings.Contains(c, `"uuid":"n1"`) {
		t.Fatalf("with --any-ip the boot request must name the network but no address:\n%s", c)
	}
}

func TestRestoreFreeFixedIPIsRequested(t *testing.T) {
	b := rsReady(t)
	if out, err := run(rsArgs(rsManifest(t, nil), "--confirm", "--any-ip")...); err != nil {
		t.Fatal(err, out)
	}
	if !strings.Contains(b.created(), `"fixed_ip":"192.168.1.94"`) {
		t.Fatalf("a free address was not requested:\n%s", b.created())
	}
}

func TestRestoreNetworkWithoutFixedIP(t *testing.T) {
	b := rsReady(t)
	b.f.portsBody = `{"ports":[{"id":"px"}]}`
	out, err := run(rsArgs(rsManifest(t, func(m *manifest) { m.Networks[0].FixedIP = "" }), "--confirm")...)
	if err != nil {
		t.Fatal(err, out)
	}
	if b.f.callCount("GET /network/v2.0/ports") != 0 || strings.Contains(b.created(), "fixed_ip") {
		t.Fatalf("a network without an address was checked for one: %v", b.f.callsSnapshot())
	}
}

func TestRestoreRefusals(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(b *bkCloud)
		mut   func(m *manifest)
		want  string
	}{
		{"image not active", func(b *bkCloud) { b.images["ib1"] = imageBody("ib1", "vm-backup", "queued", "") }, nil, `is "queued", not active`},
		{"image missing", func(b *bkCloud) { delete(b.images, "ib1") }, nil, "image ib1"},
		{"manifest of another project", nil, func(m *manifest) { m.Project = "p9" }, `project "p9" and this token is for project "p1"`},
		{"image of another server", func(b *bkCloud) { b.images["ib1"] = imageBody("ib1", "vm-backup", "active", "s9") }, nil, "does not say it was made from server s1"},
		{"image without server", func(b *bkCloud) { b.images["ib1"] = imageBody("ib1", "vm-backup", "active", "") }, nil, "does not say it was made from server s1"},
		{"image size changed", nil, func(m *manifest) { m.ImageSize = 2048 }, "is not the one the manifest was written with"},
		{"image checksum changed", nil, func(m *manifest) { m.ImageChecksum = "ffff" }, "is not the one the manifest was written with"},
		{"server of that name exists", func(b *bkCloud) { b.existing = `[{"id":"s7","name":"vm"}]` }, func(m *manifest) { m.Volumes = []manifestVolume{} }, `a server named "vm" already exists`},
		{"servers unreadable", func(b *bkCloud) { b.serversFail = true }, nil, `look for a server already named "vm"`},
		{"volume in use", func(b *bkCloud) { b.volStatus = "in-use" }, nil, `volume v2 is "in-use", not available`},
		{"volume missing", func(b *bkCloud) { b.volMissing = true }, nil, "volume v2 is gone (404); pass --without-volume v2 to restore without it"},
		{"volume unreadable", func(b *bkCloud) { b.volFail = true }, nil, "volume v2: "},
		{"authentication refused", func(b *bkCloud) { b.f.denyAuth = true }, nil, "authenticate"},
		{"no block storage", func(b *bkCloud) { b.f.services = []string{"compute", "network", "image", "identity"} }, nil, "no block storage service"},
		{"ports unreadable", func(b *bkCloud) { b.f.fail["GET /network/v2.0/ports"] = 0 }, nil, "look for a port holding 192.168.1.94"},
		{"boot refused by quota", func(b *bkCloud) { b.f.fail["POST /compute/v2.1/servers"] = 0 }, nil, "boot vm"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := rsReady(t)
			if tc.setup != nil {
				tc.setup(b)
			}
			out, err := run(rsArgs(rsManifest(t, tc.mut), "--confirm")...)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q\n%s", err, tc.want, out)
			}
			if b.attached {
				t.Fatal("a volume was attached after a refusal")
			}
			if tc.name != "boot refused by quota" && strings.Contains(b.created(), "POST /compute/v2.1/servers") {
				t.Fatalf("a server was booted despite the refusal: %v", b.f.created)
			}
		})
	}
}

func TestRestoreAttachFailureKeepsTheServer(t *testing.T) {
	b := rsReady(t)
	b.attachFail = true
	out, err := run(rsArgs(rsManifest(t, nil), "--confirm")...)
	if err == nil || !strings.Contains(err.Error(), "attach volume v2 to vm") || !strings.Contains(err.Error(), "the server s1 is kept") {
		t.Fatalf("err = %v\n%s", err, out)
	}
}

func TestRestoreVolumeNeverInUse(t *testing.T) {
	b := rsReady(t)
	b.volStatusAfter = "attaching"
	out, err := run(rsArgs(rsManifest(t, nil), "--confirm", "--timeout=1500ms")...)
	if err == nil || !strings.Contains(err.Error(), "volume v2 did not become in-use") {
		t.Fatalf("err = %v\n%s", err, out)
	}
}

func TestRestoreQuotaNotMeasured(t *testing.T) {
	b := rsReady(t)
	b.f.fail[getQuota] = 0
	out, err := run(rsArgs(rsManifest(t, nil), "--confirm")...)
	if err != nil {
		t.Fatal(err, out)
	}
	for _, when := range []string{"before", "after"} {
		if !strings.Contains(out, "quota "+when+": project cores and ram in use not measured (a read failed)") {
			t.Errorf("no %q verdict in\n%s", when, out)
		}
	}
}

func TestRestoreServerNeverActive(t *testing.T) {
	b := rsReady(t)
	b.buildReads = 1000
	out, err := run(rsArgs(rsManifest(t, nil), "--confirm", "--wait", "--timeout=100ms")...)
	if err == nil {
		t.Fatalf("no timeout:\n%s", out)
	}
	if b.attached {
		t.Fatal("a volume was attached to a server that never became ACTIVE")
	}
}

// A server that goes to ERROR is reported at once, not after --timeout.
func TestRestoreServerInErrorStopsAtOnce(t *testing.T) {
	b := rsReady(t)
	b.status = "ERROR"
	start := time.Now()
	out, err := run(rsArgs(rsManifest(t, nil), "--confirm", "--wait", "--timeout=1m")...)
	if err == nil || !strings.Contains(err.Error(), "is in status ERROR") {
		t.Fatalf("err = %v\n%s", err, out)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("took %s: it waited for the timeout", d)
	}
	if b.attached {
		t.Fatal("a volume was attached to a server in ERROR")
	}
}

// Backup must refuse whatever restore would refuse: what backup wrote and the
// image it kept are exactly what restore accepts.
func TestRestoreAcceptsWhatBackupWrote(t *testing.T) {
	b := newBk(t)
	dir := realDir(t)
	if out, err := run(b.bkArgs(dir, "--confirm")...); err != nil {
		t.Fatal(err, out)
	}
	if b.deletes != 1 {
		t.Fatalf("deletes = %d, want 1", b.deletes)
	}
	// the server is gone; restore boots it again from the image backup kept
	b.mu.Lock()
	b.deleted, b.status = false, "ACTIVE"
	b.f.portsBody = `{"ports":[]}`
	b.mu.Unlock()
	out, err := run(rsArgs(filepath.Join(dir, "vm.json"), "--confirm", "--wait")...)
	if err != nil {
		t.Fatal(err, out)
	}
	if !strings.Contains(out, "restored: vm id=s1") || !b.attached {
		t.Fatalf("attached=%v\n%s", b.attached, out)
	}
	if !strings.Contains(b.created(), `"imageRef":"img1"`) {
		t.Fatalf("the boot did not use the backup image:\n%s", b.created())
	}
}

func TestRestoreFlagsAndManifestErrors(t *testing.T) {
	rsReady(t)
	good := rsManifest(t, nil)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"server", "restore", "--manifest=" + good}, "--cloud is required"},
		{[]string{cloudArg, "server", "restore"}, "--manifest is required"},
		{[]string{cloudArg, "server", "restore", "--manifest=" + good, "--timeout=0s"}, shelveWaitBound},
		{[]string{cloudArg, "server", "restore", "--manifest=" + filepath.Join(filepath.Dir(good), "absent.json")}, "no such file"},
	} {
		_, err := run(tc.args...)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v: err = %v, want %q", tc.args, err, tc.want)
		}
	}
}

func TestRestoreWithoutVolumeRefusals(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(b *bkCloud)
		extra []string
		want  string
	}{
		{"id not in the manifest", nil, []string{"--without-volume=v9"}, "--without-volume v9: not a volume of the manifest"},
		{"second id not in the manifest", func(b *bkCloud) { b.volMissing = true }, []string{"--without-volume=v2", "--without-volume=v9"}, "--without-volume v9: not a volume of the manifest"},
		{"volume still exists", nil, []string{"--without-volume=v2"}, `volume v2 still exists (status "available")`},
		{"volume in use still exists", func(b *bkCloud) { b.volStatus = "in-use" }, []string{"--without-volume=v2"}, `volume v2 still exists (status "in-use")`},
		{"volume unreadable", func(b *bkCloud) { b.volFail = true }, []string{"--without-volume=v2"}, "volume v2: "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := rsReady(t)
			if tc.setup != nil {
				tc.setup(b)
			}
			out, err := run(rsArgs(rsManifest(t, nil), append([]string{"--confirm"}, tc.extra...)...)...)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q\n%s", err, tc.want, out)
			}
			if b.attached || strings.Contains(b.created(), "POST /compute/v2.1/servers") {
				t.Fatalf("something was written after a refusal: %v attached=%v", b.f.created, b.attached)
			}
		})
	}
}

func TestRestoreWithoutVolumeDryRun(t *testing.T) {
	b := rsReady(t)
	b.volMissing = true
	out, err := run(rsArgs(rsManifest(t, nil), "--without-volume=v2")...)
	if err != nil {
		t.Fatal(err, out)
	}
	for _, want := range []string{"plan: volume v2 (/dev/vdb) is gone and will NOT be reattached (--without-volume)", "dry run: nothing created"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, "plan: reattach") || len(b.f.created) != 0 {
		t.Fatalf("dry run:\n%s\n%v", out, b.f.created)
	}
}

func TestRestoreWithoutVolumeNamesAutoDevice(t *testing.T) {
	b := rsReady(t)
	b.volMissing = true
	out, err := run(rsArgs(rsManifest(t, func(m *manifest) { m.Volumes[0].Device = "" }), "--without-volume=v2")...)
	if err != nil || !strings.Contains(out, "plan: volume v2 (auto) is gone") {
		t.Fatal(err, out)
	}
}

func TestRestoreWithoutVolumeBootsAndSkipsTheAttach(t *testing.T) {
	b := rsReady(t)
	b.volMissing = true
	b.buildReads = 100
	out, err := run(rsArgs(rsManifest(t, nil), "--confirm", "--without-volume=v2")...)
	if err != nil {
		t.Fatal(err, out)
	}
	if b.attached || strings.Contains(out, "volume attached") || strings.Contains(b.created(), "volumeId") {
		t.Fatalf("the dropped volume was attached:\n%s\n%v", out, b.f.created)
	}
	// nothing was reattached, so restore has no reason to wait for ACTIVE
	if strings.Contains(out, "server ACTIVE") || b.buildReads != 100 {
		t.Fatalf("restore waited with no volume to attach:\n%s", out)
	}
	if !strings.Contains(out, "restored: vm id=s1") {
		t.Fatal(out)
	}
}

func TestRestoreWithoutVolumeWaitsWhenAsked(t *testing.T) {
	b := rsReady(t)
	b.volMissing = true
	out, err := run(rsArgs(rsManifest(t, nil), "--confirm", "--wait", "--without-volume=v2")...)
	if err != nil || !strings.Contains(out, "server ACTIVE: vm id=s1") {
		t.Fatal(err, out)
	}
}

// v3 is routed by no fake handler beyond "not found": a second manifest volume that is gone while v2 is present.
func TestRestoreWithoutVolumeKeepsTheOthers(t *testing.T) {
	b := rsReady(t)
	b.buildReads = 2
	mf := rsManifest(t, func(m *manifest) {
		m.Volumes = []manifestVolume{{ID: "v3", Device: "/dev/vdc"}, {ID: "v2", Device: "/dev/vdb"}}
	})
	out, err := run(rsArgs(mf, "--confirm", "--without-volume=v3")...)
	if err != nil {
		t.Fatal(err, out)
	}
	for _, want := range []string{"plan: volume v3 (/dev/vdc) is gone", "plan: reattach volume v2 as /dev/vdb", "server ACTIVE: vm id=s1", "volume attached: v2"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if c := b.created(); strings.Contains(c, `"volumeId":"v3"`) || !strings.Contains(c, `"volumeId":"v2"`) || b.buildReads != 0 {
		t.Fatalf("attach requests:\n%s buildReads=%d", c, b.buildReads)
	}
}

func TestRestoreUnlistedGoneVolumeNamesTheFlag(t *testing.T) {
	v2, v3 := manifestVolume{ID: "v2", Device: "/dev/vdb"}, manifestVolume{ID: "v3", Device: "/dev/vdc"}
	for name, vols := range map[string][]manifestVolume{"gone first": {v3, v2}, "gone last": {v2, v3}, "only the gone one": {v3}} {
		t.Run(name, func(t *testing.T) {
			b := rsReady(t)
			_, err := run(rsArgs(rsManifest(t, func(m *manifest) { m.Volumes = vols }), "--confirm")...)
			if err == nil || !strings.Contains(err.Error(), "volume v3 is gone (404); pass --without-volume v3 to restore without it") {
				t.Fatal(err)
			}
			if b.attached || strings.Contains(b.created(), "POST /compute/v2.1/servers") {
				t.Fatalf("something was written: %v", b.f.created)
			}
		})
	}
}

func TestRestoreWithoutVolumeNeedsCindersItemNotFound(t *testing.T) {
	b := rsReady(t)
	b.volBare404 = true // a 404 that is not Cinder's answer: a proxy, a wrong path
	out, err := run(rsArgs(rsManifest(t, nil), "--confirm", "--without-volume=v2")...)
	if err == nil || !strings.Contains(err.Error(), "without an itemNotFound body") || !strings.Contains(err.Error(), "{}") {
		t.Fatalf("err = %v\n%s", err, out)
	}
	if b.attached || strings.Contains(b.created(), "POST /compute/v2.1/servers") {
		t.Fatalf("something was written: %v", b.f.created)
	}
}

func TestRestoreBare404BodyIsClipped(t *testing.T) {
	b := rsReady(t)
	b.volBare404 = true
	b.volBareBody = "<html>" + strings.Repeat("x", 600) + "</html>" // 613 bytes: a proxy's error page
	_, err := run(rsArgs(rsManifest(t, nil), "--confirm", "--without-volume=v2")...)
	// 256 bytes kept: "<html>" (6) + 250 x, then the marker with the full length
	if err == nil || !strings.Contains(err.Error(), `("<html>`+strings.Repeat("x", 250)+`…(613 bytes)")`) {
		t.Fatal(err)
	}
}

func TestRestoreBodyIsClippedOnARuneBoundary(t *testing.T) {
	b := rsReady(t)
	b.volBare404 = true
	// the 3 bytes of the euro sign sit at offsets 255-257: byte 256 is a continuation byte
	b.volBareBody = strings.Repeat("a", 255) + "€tail" // 262 bytes
	_, err := run(rsArgs(rsManifest(t, nil), "--confirm", "--without-volume=v2")...)
	if err == nil || !strings.Contains(err.Error(), `("`+strings.Repeat("a", 255)+`…(262 bytes)")`) ||
		strings.Contains(err.Error(), "€") || strings.Contains(err.Error(), `\x`) {
		t.Fatal(err)
	}
}

func TestRestoreItemNotFoundValueMustBeAnObject(t *testing.T) {
	for _, body := range []string{`{"itemNotFound":null}`, `{"itemNotFound":"gone"}`, `{"itemNotFound":404}`, `{"itemNotFound":[{"code":404}]}`} {
		b := rsReady(t)
		b.volBare404 = true
		b.volBareBody = body
		_, err := run(rsArgs(rsManifest(t, nil), "--confirm", "--without-volume=v2")...)
		if err == nil || !strings.Contains(err.Error(), "without an itemNotFound body") || strings.Contains(err.Error(), "is gone") {
			t.Fatalf("%s: %v", body, err)
		}
	}
}

func TestRestoreBody256BytesIsNotClipped(t *testing.T) {
	b := rsReady(t)
	b.volBare404 = true
	b.volBareBody = strings.Repeat("y", 256)
	_, err := run(rsArgs(rsManifest(t, nil), "--confirm", "--without-volume=v2")...)
	if err == nil || !strings.Contains(err.Error(), strings.Repeat("y", 256)+`")`) || strings.Contains(err.Error(), "bytes)") {
		t.Fatal(err)
	}
}

func TestRestoreItemNotFoundKeyIsCaseSensitive(t *testing.T) {
	for _, body := range []string{`{"ItemNotFound":{"code":404}}`, `{"itemnotfound":{"code":404}}`} {
		b := rsReady(t)
		b.volBare404 = true
		b.volBareBody = body
		_, err := run(rsArgs(rsManifest(t, nil), "--confirm", "--without-volume=v2")...)
		if err == nil || !strings.Contains(err.Error(), "without an itemNotFound body") || strings.Contains(err.Error(), "is gone") {
			t.Fatalf("%s: %v", body, err)
		}
	}
}

func TestRestoreBare404OfAnUnlistedVolumeIsNotCalledGone(t *testing.T) {
	b := rsReady(t)
	b.volBare404 = true
	_, err := run(rsArgs(rsManifest(t, nil), "--confirm")...)
	if err == nil || !strings.Contains(err.Error(), "volume v2: ") || strings.Contains(err.Error(), "is gone") {
		t.Fatal(err)
	}
}

func TestRestoreWithoutVolumeStillExistingNamesTheStatus(t *testing.T) {
	b := rsReady(t)
	b.volStatus = "deleting"
	_, err := run(rsArgs(rsManifest(t, nil), "--without-volume=v2")...)
	if err == nil || !strings.Contains(err.Error(), `volume v2 still exists (status "deleting"): refusing to drop it`) {
		t.Fatal(err)
	}
}
