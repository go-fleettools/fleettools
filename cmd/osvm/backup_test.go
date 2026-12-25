package main

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gophercloud/gophercloud/v2/openstack/image/v2/images"
)

// bkCloud is the part of a cloud that backup and restore read: server s1 with
// everything the manifest holds, its volume attachments, the images, and a
// volume. It sits in front of the fake (override) and lets every other request
// through.
type bkCloud struct {
	f  *fakeCloud
	mu sync.Mutex

	status    string // status of s1
	image     string // JSON of the "image" field: {"id":"i0"} or "" for a volume boot
	meta      string // JSON of the metadata
	flavor    string
	vols      string // JSON of os-extended-volumes:volumes_attached
	attach    string // JSON body of the attachment listing
	attachVer string // microversion header the listing was asked with
	images    map[string]string
	named     string // JSON body of the image listing by name

	deletes        int
	manifestOnDel  bool   // the manifest existed when the DELETE arrived
	manifestPath   string // watched at DELETE time
	deleteStatus   int    // answer of the DELETE (default 204)
	lag            int    // reads of s1 that still answer after the DELETE
	getsAfterDel   int
	deleted        bool
	buildReads     int // reads of s1 that answer BUILD before ACTIVE
	attached       bool
	attachFail     bool
	volMissing     bool
	volBare404     bool   // a 404 for volume v2 whose body is not Cinder's itemNotFound
	volBareBody    string // the body of that 404 (default {})
	volFail        bool   // Cinder answers 500 for volume v2
	namedFail      bool   // the image listing answers 500
	noAddr         bool   // the server has no addresses
	imgGone        bool   // the snapshot image answers 404
	createFail     bool   // the createImage action answers 500
	listFail       bool   // the attachment listing answers 500
	volStatus      string // status of volume v2 before it is attached (default available)
	volStatusAfter string

	// Nova's _delete() removes the image named by the shelved_image_id of a
	// SHELVED server unless the image service protects it; shelfID is that image.
	shelfID        string
	protected      map[string]bool
	protectFail    bool   // the image update answers 500
	protectIgnored bool   // the image update answers 200 and protects nothing
	afterDelStatus string // status the shelve image answers once the server is deleted
	afterDelCode   int    // HTTP code the shelve image answers once the server is deleted
	ephemeral      int    // ephemeral disk of flavor f1, GB
	swap           string // JSON of the swap of flavor f1 ("" in Nova means none)
	flavorFail     bool   // the flavor read answers 500
	srvReads       int    // reads of s1
	serversFail    bool   // the server listing answers 500
	existing       string // JSON array answered by the server listing (default none)
	afterDelImage  string // body of img1 once the server is deleted ("" keeps the normal one)
	task           string // OS-EXT-STS:task_state of s1 ("" = none)
	changeAt       int    // the read of s1 (counted from 1) after which change is applied
	change         func(b *bkCloud)
}

const bkAttach = `{"volumeAttachments":[{"id":"v2","volumeId":"v2","serverId":"s1","device":"/dev/vdb","delete_on_termination":false}]}`

func newBk(t *testing.T) *bkCloud {
	t.Helper()
	f := newFake(t)
	b := &bkCloud{
		f: f, status: "SHUTOFF", image: `{"id":"i0"}`, meta: `{"owner":"me"}`, flavor: `{"id":"f1"}`,
		vols: `[{"id":"v2"}]`, attach: bkAttach, images: map[string]string{}, protected: map[string]bool{}, swap: `""`,
	}
	f.override = b.handle
	// the manifest guard knows only /tmp-like roots; the test directory is one
	old := volatileRoots
	volatileRoots = func() []string { return []string{"/nonexistent-volatile-root"} }
	t.Cleanup(func() { volatileRoots = old })
	oldPoll := deletePoll
	deletePoll = time.Millisecond
	t.Cleanup(func() { deletePoll = oldPoll })
	return b
}

func (b *bkCloud) serverJSON() string {
	meta := b.meta
	if meta == "" {
		meta = "{}"
	}
	addrs := `{"private-network":[{"addr":"192.168.1.94","OS-EXT-IPS:type":"fixed"}]}`
	if b.noAddr {
		addrs = `{}`
	}
	task := `null`
	if b.task != "" {
		task = strconv.Quote(b.task)
	}
	return `{"server":{"id":"s1","name":"vm","status":"` + b.status + `","OS-EXT-STS:task_state":` + task + `,"OS-EXT-AZ:availability_zone":"nova","key_name":"k","flavor":` + b.flavor + `,"image":` + b.image +
		`,"security_groups":[{"name":"sg-a"},{"name":"sg-b"}],"metadata":` + meta +
		`,"addresses":` + addrs + `,"os-extended-volumes:volumes_attached":` + b.vols + `}}`
}

func (b *bkCloud) handle(w http.ResponseWriter, r *http.Request) bool {
	key := r.Method + " " + r.URL.Path
	reply := func(code int, body string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		fmt.Fprint(w, body)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	switch key {
	case "GET /compute/v2.1/servers/s1":
		if b.deleted {
			b.getsAfterDel++
			if b.getsAfterDel > b.lag {
				reply(404, `{}`)
				return true
			}
		}
		b.srvReads++
		if b.change != nil && b.srvReads == b.changeAt {
			b.change(b)
		}
		body := b.serverJSON()
		if b.buildReads > 0 {
			b.buildReads--
			body = strings.Replace(body, `"ACTIVE"`, `"BUILD"`, 1)
		}
		reply(200, body)
		return true
	case "DELETE /compute/v2.1/servers/s1":
		b.deletes++
		if b.manifestPath != "" {
			_, err := os.Stat(b.manifestPath)
			b.manifestOnDel = err == nil
		}
		if b.deleteStatus != 0 {
			reply(b.deleteStatus, `{"conflictingRequest":{"message":"locked","code":409}}`)
			return true
		}
		b.deleted = true
		if strings.HasPrefix(b.status, "SHELVED") && b.shelfID != "" && !b.protected[b.shelfID] {
			delete(b.images, b.shelfID) // what Nova's _delete() does to the shelve image
		}
		reply(204, ``)
		return true
	case "GET /compute/v2.1/servers", "GET /compute/v2.1/servers/detail":
		if b.serversFail {
			reply(500, `{}`)
			return true
		}
		body := b.existing
		if body == "" {
			body = `[]`
		}
		reply(200, `{"servers":`+body+`}`)
		return true
	case "GET /compute/v2.1/flavors/f1", "GET /compute/v2.1/flavors/f2":
		if b.flavorFail {
			reply(500, `{}`)
			return true
		}
		reply(200, `{"flavor":{"id":"f1","name":"vd.1","ram":2048,"vcpus":1,"disk":10,"OS-FLV-EXT-DATA:ephemeral":`+fmt.Sprint(b.ephemeral)+`,"swap":`+b.swap+`}}`)
		return true
	case "GET /compute/v2.1/servers/s1/os-volume_attachments":
		b.attachVer = r.Header.Get("X-OpenStack-Nova-API-Version")
		if b.listFail {
			reply(500, `{}`)
			return true
		}
		reply(200, b.attach)
		return true
	case "POST /compute/v2.1/servers/s1/action":
		if b.createFail {
			reply(500, `{}`)
			return true
		}
	case "POST /compute/v2.1/servers/s1/os-volume_attachments":
		if b.attachFail {
			reply(500, `{}`)
			return true
		}
		b.f.record(r)
		b.attached = true
		reply(200, `{"volumeAttachment":{"id":"v2","volumeId":"v2"}}`)
		return true
	case "GET /volume/v3/p1/volumes/v3": // a volume that was deleted: Cinder's own answer
		reply(404, itemNotFound("v3"))
		return true
	case "GET /volume/v3/p1/volumes/v2":
		if b.volMissing {
			reply(404, itemNotFound("v2"))
			return true
		}
		if b.volBare404 {
			reply(404, orDefault(b.volBareBody, `{}`))
			return true
		}
		if b.volFail {
			reply(500, `{}`)
			return true
		}
		st := orDefault(b.volStatus, "available")
		if b.attached {
			st = orDefault(b.volStatusAfter, "in-use")
		}
		reply(200, `{"volume":{"id":"v2","name":"data","status":"`+st+`","size":8}}`)
		return true
	case "GET /image/v2/images":
		if b.namedFail {
			reply(500, `{}`)
			return true
		}
		if b.named != "" {
			reply(200, b.named)
			return true
		}
		// the listing is by name: the images a test registered under the shelve name
		var shelved []string
		for _, body := range b.images {
			if strings.Contains(body, `"name":"vm-shelved"`) {
				shelved = append(shelved, body)
			}
		}
		if len(shelved) > 0 {
			reply(200, `{"images":[`+strings.Join(shelved, ",")+`]}`)
			return true
		}
	}
	if id, ok := strings.CutPrefix(r.URL.Path, "/image/v2/images/"); ok && r.Method == "PATCH" {
		_, found := b.images[id]
		switch {
		case b.protectFail:
			reply(500, `{}`)
		case id == "img1": // the snapshot, which the shared fake serves
			body := b.f.imageStatus()
			if !b.protectIgnored {
				b.protected[id] = true
				body = strings.Replace(body, `"owner":"p1"`, `"owner":"p1","protected":true`, 1)
			}
			reply(200, body)
		case !found:
			reply(404, `{}`)
		default:
			if !b.protectIgnored {
				b.protected[id] = true
			}
			reply(200, b.imageJSON(id))
		}
		return true
	}
	if id, ok := strings.CutPrefix(r.URL.Path, "/image/v2/images/"); ok && r.Method == "GET" {
		if _, found := b.images[id]; found {
			if b.deleted && id == b.shelfID && b.afterDelCode != 0 {
				reply(b.afterDelCode, `{}`)
				return true
			}
			reply(200, b.imageJSON(id))
			return true
		}
		if id == "img1" && b.deleted && b.afterDelImage != "" && !b.imgGone {
			reply(200, b.afterDelImage)
			return true
		}
		if b.imgGone || id != "img1" {
			reply(404, `{}`)
			return true
		}
	}
	return false
}

// imageJSON is the image as the image service answers it now: protected once
// asked to be, and with the status the test wants after the server is deleted.
func (b *bkCloud) imageJSON(id string) string {
	body := b.images[id]
	if b.protected[id] {
		body = strings.Replace(body, `"visibility":"private"`, `"visibility":"private","protected":true`, 1)
	}
	if b.deleted && id == b.shelfID && b.afterDelStatus != "" {
		body = strings.Replace(body, `"status":"active"`, `"status":"`+b.afterDelStatus+`"`, 1)
	}
	return body
}

func imageBody(id, name, status, owner string) string {
	extra := ""
	if owner != "" {
		extra = `,"instance_uuid":"` + owner + `"`
	}
	return `{"id":"` + id + `","name":"` + name + `","status":"` + status + `","visibility":"private","size":1024,"checksum":"abc123"` + extra + `}`
}

func (b *bkCloud) bkArgs(dir string, extra ...string) []string {
	return with([]string{cloudArg, "server", "backup", "--server-id=s1", "--server-name=vm", "--manifest=" + filepath.Join(dir, "vm.json"), "--timeout=5s"}, extra...)
}

// nothingDeleted asserts that no delete reached the cloud, by the cloud's own
// count and by the fake's record of mutating requests.
func (b *bkCloud) nothingDeleted(t *testing.T) {
	t.Helper()
	b.mu.Lock()
	n := b.deletes
	b.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d DELETE reached the cloud, want none", n)
	}
	for _, c := range b.f.created {
		if strings.HasPrefix(c, "DELETE") {
			t.Fatalf("a delete was recorded: %s", c)
		}
	}
}

// realDir is a test directory with its symlinks resolved, the form backup
// prints (t.TempDir is under /var, a link to /private/var, on macOS).
func realDir(t *testing.T) string {
	t.Helper()
	d, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func fileExists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

func TestBackupDryRunTouchesNothing(t *testing.T) {
	b := newBk(t)
	dir := t.TempDir()
	out, err := run(b.bkArgs(dir)...)
	if err != nil {
		t.Fatal(err, out)
	}
	for _, want := range []string{"plan: back up server vm id=s1 status=SHUTOFF", "plan: flavor=f1 keypair=k security-groups=sg-a,sg-b volumes kept=1", "plan: snapshot the root disk", "plan: DELETE server vm", "dry run: nothing created or deleted"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	b.nothingDeleted(t)
	if len(b.f.created) != 0 {
		t.Fatalf("a dry run made mutating calls: %v", b.f.created)
	}
	if fileExists(filepath.Join(dir, "vm.json")) {
		t.Fatal("a dry run wrote the manifest")
	}
	if strings.Contains(out, "quota before") {
		t.Fatalf("a dry run read the quota:\n%s", out)
	}
}

func TestBackupSnapshotsWritesManifestThenDeletes(t *testing.T) {
	b := newBk(t)
	dir := realDir(t)
	path := filepath.Join(dir, "vm.json")
	b.manifestPath = path
	b.lag = 2
	b.f.coresSeq = []int{10, 4}
	out, err := run(b.bkArgs(dir, "--confirm", "--wait")...)
	if err != nil {
		t.Fatal(err, out)
	}
	for _, want := range []string{"quota before: project cores in use 10, ram in use 8192 MB", "snapshot started: image vm-backup-", "manifest written: " + path,
		"delete sent: vm id=s1", "server deleted: vm id=s1", "quota after: project cores in use 4, ram in use 8192 MB", "restore with: osvm server restore --manifest " + path} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if !b.manifestOnDel {
		t.Fatal("the manifest was not on disk when the server was deleted")
	}
	if b.deletes != 1 {
		t.Fatalf("deletes = %d, want 1", b.deletes)
	}
	if b.getsAfterDel < 3 {
		t.Fatalf("--wait read the server %d times after the delete, want it to wait for the 404", b.getsAfterDel)
	}
	if b.attachVer != "2.79" {
		t.Fatalf("attachments listed at microversion %q, want 2.79", b.attachVer)
	}
	var snap string
	for _, c := range b.f.created {
		if strings.Contains(c, "createImage") {
			snap = c
		}
	}
	if !strings.Contains(snap, `"name":"vm-backup-`) {
		t.Fatalf("no snapshot request: %v", b.f.created)
	}
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("manifest: %v %v", fi, err)
	}
	m, err := readManifest(path)
	if err != nil {
		t.Fatal(err)
	}
	want := &manifest{
		Version: 1, Created: m.Created, Project: "p1", Server: manifestServer{ID: "s1", Name: "vm"}, Zone: "nova", FlavorID: "f1", Keypair: "k",
		SecurityGroups: []string{"sg-a", "sg-b"}, Networks: []manifestNet{{Name: "private-network", ID: "n1", FixedIP: "192.168.1.94"}},
		Metadata: map[string]string{"owner": "me"}, Volumes: []manifestVolume{{ID: "v2", Device: "/dev/vdb"}}, ImageID: "img1", ImageName: m.ImageName, ImageSize: 1024, ImageChecksum: "abc123",
	}
	if !reflect.DeepEqual(m, want) {
		t.Fatalf("manifest = %+v\nwant     %+v", m, want)
	}
	if !strings.HasPrefix(m.ImageName, "vm-backup-") {
		t.Fatalf("image name %q", m.ImageName)
	}
	if !b.protected["img1"] || !strings.Contains(out, "backup image protected: img1") {
		t.Fatalf("the snapshot was not protected before the delete (%v):\n%s", b.protected, out)
	}
}

func TestBackupWithoutWaitSaysSo(t *testing.T) {
	b := newBk(t)
	out, err := run(b.bkArgs(t.TempDir(), "--confirm")...)
	if err != nil {
		t.Fatal(err, out)
	}
	if !strings.Contains(out, "deletion not awaited") || strings.Contains(out, "server deleted") {
		t.Fatalf("output:\n%s", out)
	}
	if b.getsAfterDel != 0 {
		t.Fatalf("the server was read %d times after the delete without --wait", b.getsAfterDel)
	}
}

func TestBackupQuotaNotMeasured(t *testing.T) {
	b := newBk(t)
	b.f.fail[getQuota] = 0
	out, err := run(b.bkArgs(t.TempDir(), "--confirm")...)
	if err != nil {
		t.Fatal(err, out)
	}
	for _, when := range []string{"before", "after"} {
		if !strings.Contains(out, "quota "+when+": project cores and ram in use not measured (a read failed)") {
			t.Errorf("no %q verdict in\n%s", when, out)
		}
	}
	if b.deletes != 1 {
		t.Fatalf("deletes = %d: an unreadable quota must not block the backup", b.deletes)
	}
}

func TestBackupReusesTheShelveImage(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(b *bkCloud)
	}{
		{"by metadata", func(b *bkCloud) {
			b.meta = `{"shelved_image_id":"shelf1"}`
			b.images["shelf1"] = imageBody("shelf1", "vm-shelved", "active", "s1")
			b.shelfID = "shelf1"
		}},
		{"by name", func(b *bkCloud) {
			b.named = `{"images":[` + imageBody("shelf2", "vm-shelved", "active", "s1") + `,` + imageBody("other", "vm-shelved", "active", "s9") + `]}`
			b.images["shelf2"] = imageBody("shelf2", "vm-shelved", "active", "s1")
			b.shelfID = "shelf2"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newBk(t)
			b.status = "SHELVED_OFFLOADED"
			tc.setup(b)
			dir := t.TempDir()
			out, err := run(b.bkArgs(dir, "--confirm")...)
			if err != nil {
				t.Fatal(err, out)
			}
			for _, c := range b.f.created {
				if strings.Contains(c, "createImage") {
					t.Fatalf("a shelved server was snapshotted: %s", c)
				}
			}
			if !strings.Contains(out, "plan: reuse the shelve image vm-shelved") {
				t.Fatalf("output:\n%s", out)
			}
			m, err := readManifest(filepath.Join(dir, "vm.json"))
			if err != nil {
				t.Fatal(err)
			}
			if m.ImageName != "vm-shelved" || !strings.HasPrefix(m.ImageID, "shelf") {
				t.Fatalf("image %q %q", m.ImageID, m.ImageName)
			}
			if b.deletes != 1 {
				t.Fatalf("deletes = %d", b.deletes)
			}
			// Nova's delete removes the shelve image of a shelved server unless it
			// is protected: the image the manifest names must have outlived it.
			if _, there := b.images[m.ImageID]; !there {
				t.Fatalf("the delete removed the image %s the manifest names", m.ImageID)
			}
			if !b.protected[m.ImageID] || !strings.Contains(out, "shelve image protected: "+m.ImageID) {
				t.Fatalf("image %s was not protected before the delete:\n%s", m.ImageID, out)
			}
		})
	}
}

// shelvedBk makes s1 a SHELVED_OFFLOADED server whose shelve image is shelf1.
func shelvedBk(b *bkCloud) {
	b.status = "SHELVED_OFFLOADED"
	b.meta = `{"shelved_image_id":"shelf1"}`
	b.images["shelf1"] = imageBody("shelf1", "vm-shelved", "active", "s1")
	b.shelfID = "shelf1"
}

func TestBackupRefusesBeforeAnyDelete(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(b *bkCloud)
		args  []string
		want  string
	}{
		{"delete_on_termination true", func(b *bkCloud) {
			b.attach = strings.Replace(bkAttach, `"delete_on_termination":false`, `"delete_on_termination":true`, 1)
		}, nil, "delete_on_termination=true"},
		{"delete_on_termination unknown", func(b *bkCloud) {
			b.attach = strings.Replace(bkAttach, `,"delete_on_termination":false`, ``, 1)
		}, nil, "does not say delete_on_termination"},
		{"attachment listing disagrees", func(b *bkCloud) { b.vols = `[{"id":"v2"},{"id":"v3"}]` }, nil, "differ"},
		{"volume the server does not list", func(b *bkCloud) { b.vols = `[]` }, nil, "differ"},
		{"boot from volume", func(b *bkCloud) { b.image = `""` }, nil, "boots from a volume"},
		{"plain SHELVED", func(b *bkCloud) { b.status = "SHELVED" }, nil, "is SHELVED"},
		{"ERROR", func(b *bkCloud) { b.status = "ERROR" }, nil, "is ERROR"},
		{"ACTIVE", func(b *bkCloud) { b.status = "ACTIVE" }, nil, "is ACTIVE: backup takes a SHUTOFF server (stop it first"},
		{"PAUSED", func(b *bkCloud) { b.status = "PAUSED" }, nil, "is PAUSED"},
		{"SUSPENDED", func(b *bkCloud) { b.status = "SUSPENDED" }, nil, "is SUSPENDED"},
		{"ephemeral disk", func(b *bkCloud) { b.ephemeral = 20 }, nil, "20 GB ephemeral disk"},
		{"swap disk", func(b *bkCloud) { b.swap = `512` }, nil, "512 MB swap disk"},
		{"flavor unreadable", func(b *bkCloud) { b.flavorFail = true }, nil, "flavor f1 of server vm"},
		{"id restore would refuse", func(b *bkCloud) {
			b.f.nets = `{"networks":[{"id":"n?","name":"private-network"}]}`
		}, nil, `"n?" is not an id`},
		// a dry run never reaches saveManifest: describeServer alone must refuse
		{"id restore would refuse, dry run", func(b *bkCloud) {
			b.f.nets = `{"networks":[{"id":"n?","name":"private-network"}]}`
		}, []string{"--timeout=1m"}, `"n?" is not an id`},
		{"shelve image protection fails", func(b *bkCloud) { shelvedBk(b); b.protectFail = true }, nil, "protect the shelve image shelf1"},
		{"shelve image not protected", func(b *bkCloud) { shelvedBk(b); b.protectIgnored = true }, nil, "is not protected after the request"},
		{"server gone before the delete", func(b *bkCloud) {
			b.changeAt = 1 // answers the first read, and the server is gone for the second
			b.change = func(b *bkCloud) { b.deleted = true }
		}, nil, "no server has id"},
		{"volumes unreadable before the delete", func(b *bkCloud) {
			b.changeAt = 2
			b.change = func(b *bkCloud) { b.listFail = true }
		}, nil, "read the server again before deleting it: list the volume attachments"},
		{"a volume went away", func(b *bkCloud) {
			b.changeAt = 2
			b.change = func(b *bkCloud) { b.attach, b.vols = `{"volumeAttachments":[]}`, `[]` }
		}, nil, "changed while it was being backed up"},
		{"flavor changed", func(b *bkCloud) {
			b.changeAt = 2
			b.change = func(b *bkCloud) { b.flavor = `{"id":"f2"}` }
		}, nil, "changed while it was being backed up"},
		{"started again", func(b *bkCloud) {
			b.changeAt = 2
			b.change = func(b *bkCloud) { b.status = "ACTIVE" }
		}, nil, "was SHUTOFF and is now ACTIVE: refusing"},
		{"task in progress at the start", func(b *bkCloud) { b.task = "powering-on" }, nil, `has a task in progress (OS-EXT-STS:task_state "powering-on", status SHUTOFF): wait`},
		{"unshelving at the start", func(b *bkCloud) { shelvedBk(b); b.task = "unshelving" }, nil, `task_state "unshelving", status SHELVED_OFFLOADED): wait`},
		{"task begins during the snapshot", func(b *bkCloud) {
			b.changeAt = 2
			b.change = func(b *bkCloud) { b.task = "powering-on" }
		}, nil, `since the backup began: refusing, nothing deleted`},
		{"task begins just before the delete", func(b *bkCloud) {
			b.changeAt = 3
			b.change = func(b *bkCloud) { b.task = "powering-on" }
		}, nil, `just before the delete: refusing, nothing deleted (image`},
		{"shelve image named differently", func(b *bkCloud) {
			b.status = "SHELVED_OFFLOADED"
			b.named = `{"images":[` + imageBody("old1", "vm-backup-20260101", "active", "s1") + `]}`
		}, nil, "found 0"},
		{"metadata names an older snapshot", func(b *bkCloud) {
			shelvedBk(b)
			b.meta = `{"shelved_image_id":"old1"}`
			b.images["old1"] = imageBody("old1", "vm-backup-20260101", "active", "s1")
		}, nil, `shelved_image_id of vm says old1 but the image named "vm-shelved" that belongs to it is shelf1: refusing`},
		{"started just before the delete", func(b *bkCloud) {
			b.changeAt = 3
			b.change = func(b *bkCloud) { b.status = "ACTIVE" }
		}, nil, "was SHUTOFF and is now ACTIVE just before the delete"},
		{"server unreadable just before the delete", func(b *bkCloud) {
			b.changeAt = 2 // the re-read is served, the next one answers 404
			b.change = func(b *bkCloud) { b.deleted = true }
		}, nil, "read the server just before deleting it"},
		{"volume attached just before the delete", func(b *bkCloud) {
			b.changeAt = 3
			b.change = func(b *bkCloud) {
				b.attach = `{"volumeAttachments":[{"id":"v2","volumeId":"v2","serverId":"s1","device":"/dev/vdb","delete_on_termination":false},{"id":"v9","volumeId":"v9","serverId":"s1","device":"/dev/vdc","delete_on_termination":false}]}`
				b.vols = `[{"id":"v2"},{"id":"v9"}]`
			}
		}, nil, "differs from the manifest (its description or its volumes) just before the delete"},
		{"volume to delete with the server attached just before the delete", func(b *bkCloud) {
			b.changeAt = 3
			b.change = func(b *bkCloud) {
				b.attach = `{"volumeAttachments":[{"id":"v2","volumeId":"v2","serverId":"s1","device":"/dev/vdb","delete_on_termination":false},{"id":"v9","volumeId":"v9","serverId":"s1","device":"/dev/vdc","delete_on_termination":true}]}`
				b.vols = `[{"id":"v2"},{"id":"v9"}]`
			}
		}, nil, "describe the server just before deleting it"},
		{"snapshot without instance_uuid", func(b *bkCloud) { b.f.imgNoOwner = true }, nil, "restore would refuse it"},
		{"snapshot of another server", func(b *bkCloud) { b.f.imgOwner = "s9" }, nil, "does not say it belongs to server s1"},
		{"snapshot protection fails", func(b *bkCloud) { b.protectFail = true }, nil, "protect the backup image img1"},
		{"snapshot not protected", func(b *bkCloud) { b.protectIgnored = true }, nil, "the backup image img1 is not protected after the request"},
		{"snapshot is empty", func(b *bkCloud) { b.f.imgEmpty = true }, nil, "is active but empty (size 0)"},
		{"snapshot has no checksum", func(b *bkCloud) { b.f.imgNoSum = true }, nil, "carries no checksum"},
		{"shelve image is empty", func(b *bkCloud) {
			shelvedBk(b)
			b.images["shelf1"] = strings.Replace(b.images["shelf1"], `"size":1024`, `"size":0`, 1)
		}, nil, "shelve image of vm: image shelf1 is active but empty"},
		{"shelve image has no checksum", func(b *bkCloud) {
			shelvedBk(b)
			b.images["shelf1"] = strings.Replace(b.images["shelf1"], `"checksum":"abc123"`, `"checksum":""`, 1)
		}, nil, "shelve image of vm: image shelf1 is active but carries no checksum"},
		{"no flavor id", func(b *bkCloud) { b.flavor = `{}` }, nil, "no flavor id"},
		{"snapshot ends killed", func(b *bkCloud) { b.f.imgStates = []string{"queued", "killed"} }, []string{"--confirm"}, "is killed, not active"},
		{"snapshot never active", func(b *bkCloud) { b.f.imgStates = []string{"queued"} }, []string{"--confirm", "--timeout=100ms"}, "timeout after 100ms"},
		{"shelve image queued", func(b *bkCloud) {
			b.status = "SHELVED_OFFLOADED"
			b.meta = `{"shelved_image_id":"shelf1"}`
			b.images["shelf1"] = imageBody("shelf1", "vm-shelved", "queued", "s1")
		}, nil, `shelve image shelf1 of vm is "queued", not active: refusing`},
		{"shelve image listing fails", func(b *bkCloud) {
			b.status = "SHELVED_OFFLOADED"
			b.namedFail = true
		}, nil, "but got 500"},
		{"server without addresses", func(b *bkCloud) { b.noAddr = true }, nil, "no network address"},
		{"snapshot image vanishes", func(b *bkCloud) { b.imgGone = true }, []string{"--confirm", "--timeout=2s"}, "does not exist (404)"},
		{"shelve image of another server", func(b *bkCloud) {
			b.status = "SHELVED_OFFLOADED"
			b.meta = `{"shelved_image_id":"shelf1"}`
			b.images["shelf1"] = imageBody("shelf1", "vm-shelved", "active", "s9")
		}, nil, "found 0"},
		{"shelve image without owner", func(b *bkCloud) {
			b.status = "SHELVED_OFFLOADED"
			b.meta = `{"shelved_image_id":"shelf1"}`
			b.images["shelf1"] = imageBody("shelf1", "vm-shelved", "active", "")
		}, nil, "found 0"},
		{"shelve image id not an id", func(b *bkCloud) {
			shelvedBk(b)
			b.meta = `{"shelved_image_id":"../x"}`
		}, nil, "is not an id"},
		{"shelve image missing", func(b *bkCloud) {
			shelvedBk(b)
			b.meta = `{"shelved_image_id":"gone1"}`
		}, nil, "shelved_image_id gone1 of vm cannot be read"},
		{"two shelve images", func(b *bkCloud) {
			b.status = "SHELVED_OFFLOADED"
			b.named = `{"images":[` + imageBody("a1", "vm-shelved", "active", "s1") + `,` + imageBody("a2", "vm-shelved", "active", "s1") + `]}`
		}, nil, "found 2"},
		{"no shelve image", func(b *bkCloud) {
			b.status = "SHELVED_OFFLOADED"
			b.named = `{"images":[` + imageBody("a1", "vm-shelved", "active", "s9") + `]}`
		}, nil, "found 0"},
		{"two networks of that name", func(b *bkCloud) {
			b.f.nets = `{"networks":[{"id":"n1","name":"private-network"},{"id":"n2","name":"private-network"}]}`
		}, nil, "want exactly one, got 2"},
		{"wrong name", func(b *bkCloud) {}, []string{"--server-name=other"}, `named "vm", not "other"`},
		{"timeout is not positive", func(b *bkCloud) {}, []string{"--timeout=0s"}, shelveWaitBound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newBk(t)
			tc.setup(b)
			dir := t.TempDir()
			args := b.bkArgs(dir, "--confirm")
			if tc.args != nil {
				args = b.bkArgs(dir, tc.args...)
			}
			out, err := run(args...)
			if err == nil {
				t.Fatalf("no refusal:\n%s", out)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q lacks %q", err, tc.want)
			}
			b.nothingDeleted(t)
			if fileExists(filepath.Join(dir, "vm.json")) {
				t.Fatal("a refused backup left a manifest")
			}
		})
	}
}

func TestBackupRefusesWhenTheManifestDoesNotReadBack(t *testing.T) {
	for _, tc := range []struct {
		name  string
		write func(path string, data []byte) error
		want  string
		left  bool
	}{
		{"other bytes", func(p string, d []byte) error { return os.WriteFile(p, append([]byte("x"), d...), 0o600) }, "does not read back identically", false},
		{"truncated", func(p string, d []byte) error { return os.WriteFile(p, d[:len(d)/2], 0o600) }, "does not read back identically", false},
		{"wrong mode", func(p string, d []byte) error { return os.WriteFile(p, d, 0o644) }, "does not read back identically (mode -rw-r--r--)", false},
		{"write fails", func(string, []byte) error { return errors.New("disk full") }, "write manifest", false},
		{"nothing written", func(string, []byte) error { return nil }, "read back manifest", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newBk(t)
			old := writeManifestFile
			writeManifestFile = tc.write
			t.Cleanup(func() { writeManifestFile = old })
			dir := t.TempDir()
			out, err := run(b.bkArgs(dir, "--confirm")...)
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "nothing deleted") {
				t.Fatalf("err = %v\n%s", err, out)
			}
			b.nothingDeleted(t)
			if fileExists(filepath.Join(dir, "vm.json")) {
				t.Fatal("a manifest that does not read back was left in place")
			}
		})
	}
}

func TestBackupDeleteRefusedKeepsEverything(t *testing.T) {
	b := newBk(t)
	b.deleteStatus = 409
	dir := realDir(t)
	out, err := run(b.bkArgs(dir, "--confirm")...)
	if err == nil || !strings.Contains(err.Error(), "the manifest "+filepath.Join(dir, "vm.json")+" and the image img1 are kept") {
		t.Fatalf("err = %v\n%s", err, out)
	}
	if !fileExists(filepath.Join(dir, "vm.json")) {
		t.Fatal("the manifest was removed after a failed delete")
	}
}

// TestBackupFailsLoudlyWhenTheImageDoesNotSurviveTheDelete: the image is read
// again after the delete, and a server deleted beside a lost image is an error.
func TestBackupFailsLoudlyWhenTheImageDoesNotSurviveTheDelete(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(b *bkCloud)
		want  string
	}{
		{"image unreadable", func(b *bkCloud) { b.afterDelCode = 500 }, "THE SERVER IS DELETED and image shelf1 cannot be read"},
		{"image no longer active", func(b *bkCloud) { b.afterDelStatus = "deactivated" }, `THE SERVER IS DELETED and image shelf1 is "deactivated", not active`},
		{"image removed", func(b *bkCloud) { b.protectIgnored = false; b.afterDelCode = 404 }, "THE SERVER IS DELETED and image shelf1 cannot be read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newBk(t)
			shelvedBk(b)
			tc.setup(b)
			out, err := run(b.bkArgs(realDir(t), "--confirm")...)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q\n%s", err, tc.want, out)
			}
			if b.deletes != 1 {
				t.Fatalf("deletes = %d", b.deletes)
			}
		})
	}
}

// TestBackupSnapshotMustBeTheSameAfterTheDelete: size and checksum recorded in
// the manifest are compared with the image read after the delete.
func TestBackupSnapshotMustBeTheSameAfterTheDelete(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"smaller", `{"id":"img1","name":"new","status":"active","size":10,"checksum":"abc123"}`, "is no longer what the manifest says (size 10"},
		{"other checksum", `{"id":"img1","name":"new","status":"active","size":1024,"checksum":"ffff"}`, `checksum "ffff"`},
		{"checksum gone", `{"id":"img1","name":"new","status":"active","size":1024}`, "is no longer what the manifest says"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newBk(t)
			b.afterDelImage = tc.body
			out, err := run(b.bkArgs(realDir(t), "--confirm")...)
			if err == nil || !strings.Contains(err.Error(), "THE SERVER IS DELETED") || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q\n%s", err, tc.want, out)
			}
		})
	}
}

// TestBackupRecordsTheImageInTheManifest: the size and checksum Glance reports
// are what restore compares.
func TestBackupRecordsTheImageInTheManifest(t *testing.T) {
	b := newBk(t)
	dir := realDir(t)
	if out, err := run(b.bkArgs(dir, "--confirm")...); err != nil {
		t.Fatal(err, out)
	}
	m, err := readManifest(filepath.Join(dir, "vm.json"))
	if err != nil {
		t.Fatal(err)
	}
	if m.ImageSize != 1024 || m.ImageChecksum != "abc123" || m.Project != "p1" {
		t.Fatalf("manifest = %+v", m)
	}
}

func TestDiscardManifestSaysWhatHappened(t *testing.T) {
	dir := realDir(t)
	p := filepath.Join(dir, "m.json")
	if err := os.WriteFile(p, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := discardManifest(p); got != "; manifest removed" {
		t.Errorf("got %q", got)
	}
	if _, err := os.Stat(p); err == nil {
		t.Error("the manifest is still there")
	}
	rm := removeFile
	t.Cleanup(func() { removeFile = rm })
	removeFile = func(string) error { return errors.New("busy") }
	if got := discardManifest(p); !strings.Contains(got, "could not be removed: busy") {
		t.Errorf("got %q", got)
	}
}

// TestImageSoundRefusals: each refusal of imageSound is asserted on its own,
// not through a caller that checks the same thing first.
func TestImageSoundRefusals(t *testing.T) {
	ok := images.Image{ID: "i", Status: images.ImageStatusActive, SizeBytes: 1, Checksum: "c"}
	if err := imageSound(&ok); err != nil {
		t.Fatalf("sound image refused: %v", err)
	}
	for _, tc := range []struct {
		name string
		edit func(*images.Image)
		want string
	}{
		{"queued", func(i *images.Image) { i.Status = images.ImageStatusQueued }, `image i is "queued", not active`},
		{"empty", func(i *images.Image) { i.SizeBytes = 0 }, "is active but empty"},
		{"no checksum", func(i *images.Image) { i.Checksum = "" }, "carries no checksum"},
	} {
		img := ok
		tc.edit(&img)
		if err := imageSound(&img); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", tc.name, err, tc.want)
		}
	}
}

func TestImageHashFallsBackToTheMultihash(t *testing.T) {
	if got := imageHash(&images.Image{Checksum: "md5v", Properties: map[string]any{"os_hash_value": "sha"}}); got != "md5v" {
		t.Errorf("hash = %q", got)
	}
	if got := imageHash(&images.Image{Properties: map[string]any{"os_hash_value": "sha"}}); got != "sha" {
		t.Errorf("hash = %q", got)
	}
	if got := imageHash(&images.Image{}); got != "" {
		t.Errorf("hash = %q", got)
	}
}

func TestBackupManifestPathGuards(t *testing.T) {
	b := newBk(t)
	good := realDir(t)
	// t.TempDir is itself under /tmp on Linux, so the default roots would refuse
	// every path below: the roots are replaced by directories of this fixture.
	// The default list is asserted in TestVolatileRootsFollowTMPDIR.
	fakeTmp := filepath.Join(good, "faketmp")
	for _, d := range []string{"vol", "faketmp"} {
		if err := os.Mkdir(filepath.Join(good, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// the default macOS volume does not tell Vol from vol: the guard must not either
	if err := os.MkdirAll(filepath.Join(good, "Vol"), 0o700); err != nil {
		t.Fatal(err)
	}
	old := volatileRoots
	t.Cleanup(func() { volatileRoots = old })
	volatileRoots = func() []string {
		return []string{fakeTmp, "/vol-env", filepath.Join(good, "vol")}
	}
	if err := os.WriteFile(filepath.Join(good, "old.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(good, "link")
	if err := os.Symlink(fakeTmp, link); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ path, want string }{
		{filepath.Join(fakeTmp, "x.json"), "does not survive"},
		{filepath.Join(good, "vol", "x.json"), "does not survive"},
		{filepath.Join(link, "x.json"), "does not survive"},
		{filepath.Join(good, "Vol", "x.json"), "does not survive"},
		{"/VOL-ENV", "does not survive"},
		{"/vol-env", "does not survive"},
		{filepath.Join(good, "old.json"), "already exists"},
		{filepath.Join(good, "missing", "x.json"), "manifest directory"},
	} {
		got, err := manifestTarget(tc.path)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("manifestTarget(%s) = %q, %v; want error with %q", tc.path, got, err, tc.want)
		}
	}
	if _, err := manifestTarget(""); err == nil {
		t.Error("an empty path was accepted")
	}
	if _, err := manifestTarget(filepath.Join(good, "new.json")); err != nil {
		t.Errorf("a durable path was refused: %v", err)
	}
	// a sibling whose name merely starts like a root is not under it
	if under("/tmpfoo/x", "/tmp") || !under("/tmp/a/b", "/tmp") || !under("/tmp", "/tmp") || under("/tmp/../x", "/tmp") {
		t.Error("under() is wrong")
	}
	// through the verb: refused before the cloud is asked anything
	before := len(b.f.callsSnapshot())
	out, err := run(cloudArg, "server", "backup", "--server-id=s1", "--server-name=vm", "--manifest="+filepath.Join(fakeTmp, "osvm-x.json"), "--confirm")
	if err == nil || !strings.Contains(err.Error(), "does not survive") {
		t.Fatalf("err = %v\n%s", err, out)
	}
	if calls := b.f.callsSnapshot(); len(calls) != before {
		t.Fatalf("the cloud was called before the path was refused: %v", calls)
	}
	b.nothingDeleted(t)
}

func TestVolatileRootsFollowTMPDIR(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	got := volatileRoots()
	for _, want := range []string{"/tmp", "/var/folders", "/dev/shm", "/run", filepath.Clean(dir)} {
		found := false
		for _, g := range got {
			if g == want {
				found = true
			}
		}
		if !found {
			t.Errorf("%s missing from %v", want, got)
		}
	}
	if _, err := manifestTarget(filepath.Join(dir, "x.json")); err == nil {
		t.Error("a manifest under $TMPDIR was accepted")
	}
}

func TestManifestRoundTrip(t *testing.T) {
	m := &manifest{
		Version: 1, Created: "2026-12-15T10:00:00Z", Project: "p1", Server: manifestServer{ID: "s1", Name: "vm"}, FlavorID: "f1", Keypair: "k",
		SecurityGroups: []string{"a"}, Networks: []manifestNet{{Name: "n", ID: "n1", FixedIP: "10.0.0.4"}, {Name: "n", ID: "n1"}},
		Metadata: map[string]string{"k": "v"}, Volumes: []manifestVolume{{ID: "v1", Device: "/dev/vdb"}, {ID: "v2"}}, ImageID: "i1", ImageName: "img",
		ImageSize: 4096, ImageChecksum: "d41d8cd98f00b204e9800998ecf8427e",
	}
	path := filepath.Join(t.TempDir(), "m.json")
	if err := saveManifest(path, m); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("%v %v", fi, err)
	}
	got, err := readManifest(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, m) {
		t.Fatalf("got %+v\nwant %+v", got, m)
	}
	ents, _ := os.ReadDir(filepath.Dir(path))
	if len(ents) != 1 {
		t.Fatalf("a temporary file was left: %v", ents)
	}
	a, err := m.encode()
	if err != nil {
		t.Fatal(err)
	}
	b2, err := got.encode()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b2) || a[len(a)-1] != '\n' {
		t.Fatal("encoding is not stable")
	}
}

func okManifest() manifest {
	return manifest{Version: 1, Project: "p1", Server: manifestServer{ID: "s1", Name: "vm"}, FlavorID: "f1", ImageID: "i1", ImageSize: 1, ImageChecksum: "abc",
		Networks: []manifestNet{{Name: "n", ID: "n1", FixedIP: "10.0.0.4"}}, Volumes: []manifestVolume{{ID: "v1", Device: "/dev/vdb"}}}
}

func TestManifestCheckRefusals(t *testing.T) {
	if m := okManifest(); m.check() != nil {
		t.Fatal(m.check())
	}
	for name, tc := range map[string]struct {
		mut  func(m *manifest)
		want string
	}{
		"version":        {func(m *manifest) { m.Version = 2 }, "manifest version 2"},
		"server id":      {func(m *manifest) { m.Server.ID = "a/b" }, "is not an id"},
		"empty id":       {func(m *manifest) { m.ImageID = "" }, "is not an id"},
		"flavor":         {func(m *manifest) { m.FlavorID = "f 1" }, "is not an id"},
		"network id":     {func(m *manifest) { m.Networks[0].ID = "n?" }, "is not an id"},
		"volume id":      {func(m *manifest) { m.Volumes[0].ID = "../v" }, "is not an id"},
		"fixed ip":       {func(m *manifest) { m.Networks[0].FixedIP = "fe80::1" }, "not an IPv4"},
		"fixed ip junk":  {func(m *manifest) { m.Networks[0].FixedIP = "10.0.0.4; drop" }, "not an IPv4"},
		"device":         {func(m *manifest) { m.Volumes[0].Device = "/etc/passwd" }, "not a device path"},
		"no name":        {func(m *manifest) { m.Server.Name = "" }, "server name and at least one network"},
		"no network":     {func(m *manifest) { m.Networks = nil }, "server name and at least one network"},
		"empty image":    {func(m *manifest) { m.ImageSize = 0 }, "an empty image cannot hold a root disk"},
		"negative image": {func(m *manifest) { m.ImageSize = -5 }, "an empty image cannot hold a root disk"},
		"no checksum":    {func(m *manifest) { m.ImageChecksum = "" }, "no image checksum"},
		"odd checksum":   {func(m *manifest) { m.ImageChecksum = "a/b" }, "is not an id"},
		"no project":     {func(m *manifest) { m.Project = "" }, "no project"},
		"keep empty dev": {func(m *manifest) { m.Volumes[0].Device = "" }, ""},
	} {
		m := okManifest()
		tc.mut(&m)
		err := m.check()
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%s: %v", name, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%s: err = %v, want %q", name, err, tc.want)
		}
	}
}

func TestReadManifestRefusals(t *testing.T) {
	dir := t.TempDir()
	good := okManifest()
	enc, err := good.encode()
	if err != nil {
		t.Fatal(err)
	}
	write := func(name string, data []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	if _, err := readManifest(write("ok.json", enc)); err != nil {
		t.Fatal(err)
	}
	huge := append(append([]byte{}, enc...), bytes.Repeat([]byte(" "), manifestMax)...)
	exact := append(append([]byte{}, enc...), bytes.Repeat([]byte(" "), manifestMax-len(enc))...)
	if _, err := readManifest(write("exact.json", exact)); err != nil {
		t.Errorf("a manifest of exactly the cap was refused: %v", err)
	}
	for name, tc := range map[string]struct {
		data []byte
		want string
	}{
		"huge":    {huge, "larger than"},
		"unknown": {[]byte(strings.Replace(string(enc), `"version": 1,`, `"version": 1, "extra": 1,`, 1)), "unknown field"},
		"junk":    {[]byte("not json"), "invalid character"},
		"version": {[]byte(strings.Replace(string(enc), `"version": 1`, `"version": 7`, 1)), "version 7"},
	} {
		_, err := readManifest(write(name+".json", tc.data))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", name, err, tc.want)
		}
	}
	if _, err := readManifest(filepath.Join(dir, "absent.json")); err == nil {
		t.Error("a missing manifest was read")
	}
	if _, err := readManifest(dir); err == nil || !strings.Contains(err.Error(), "is a directory") {
		t.Errorf("a directory was read as a manifest: %v", err)
	}
}

func TestManifestTargetRequiresAPath(t *testing.T) {
	if _, err := manifestTarget(""); err == nil || !strings.Contains(err.Error(), "--manifest is required") {
		t.Fatalf("err = %v", err)
	}
}

func TestManifestTargetLstatFailure(t *testing.T) {
	old := volatileRoots
	volatileRoots = func() []string { return nil }
	defer func() { volatileRoots = old }()
	dir := realDir(t)
	f := filepath.Join(dir, "plain")
	if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	// a file used as a directory: Lstat answers ENOTDIR, not "does not exist"
	if _, err := manifestTarget(filepath.Join(f, "m.json")); err == nil {
		t.Error("a path below a file was accepted")
	}
}

func TestManifestTargetNoWorkingDirectory(t *testing.T) {
	old := absPath
	defer func() { absPath = old }()
	absPath = func(string) (string, error) { return "", errors.New("no working directory") }
	if _, err := manifestTarget("m.json"); err == nil || !strings.Contains(err.Error(), "no working directory") {
		t.Error("a relative path was resolved without a working directory")
	}
}

var errSeam = errors.New("seam failure")

// seamsRestored puts every file-operation variable back when the test ends.
func seamsRestored(t *testing.T) {
	t.Helper()
	m, c, ch, w, s, cl, ln, rm, od, rf, st := marshalManifest, createTemp, chmodFile, writeFile, syncFile, closeFile, linkFile, removeFile, openDir, readFile, statFile
	t.Cleanup(func() {
		marshalManifest, createTemp, chmodFile, writeFile, syncFile, closeFile, linkFile, removeFile, openDir, readFile, statFile = m, c, ch, w, s, cl, ln, rm, od, rf, st
	})
}

// TestWriteManifestFileEachStepFails makes every step of the durable write
// fail on its own: the error comes back unchanged and no temporary file stays.
func TestWriteManifestFileEachStepFails(t *testing.T) {
	for _, tc := range []struct {
		name    string
		break_  func()
		renamed bool // the manifest is already in place when the step fails
	}{
		// a real file comes back with the error: ignoring the error must not crash
		{"create", func() {
			createTemp = func(d, p string) (*os.File, error) {
				f, _ := os.Open(os.DevNull) // a non-nil file, never removable by the code
				return f, errSeam
			}
		}, false},
		{"chmod", func() { chmodFile = func(*os.File, os.FileMode) error { return errSeam } }, false},
		{"write", func() { writeFile = func(*os.File, []byte) error { return errSeam } }, false},
		{"sync", func() {
			n := 0
			syncFile = func(f *os.File) error {
				if n++; n == 1 {
					return errSeam
				}
				return f.Sync()
			}
		}, false},
		{"close", func() { closeFile = func(f *os.File) error { f.Close(); return errSeam } }, false},
		{"link", func() { linkFile = func(string, string) error { return errSeam } }, false},
		{"open directory", func() { openDir = func(string) (*os.File, error) { return nil, errSeam } }, true},
		{"sync directory", func() {
			n := 0
			syncFile = func(f *os.File) error {
				if n++; n == 2 {
					return errSeam
				}
				return f.Sync()
			}
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seamsRestored(t)
			tc.break_()
			dir := realDir(t)
			path := filepath.Join(dir, "m.json")
			if err := writeManifestFile(path, []byte("x")); !errors.Is(err, errSeam) {
				t.Fatalf("err = %v", err)
			}
			ents, _ := os.ReadDir(dir)
			want := 0
			if tc.renamed {
				want = 1
			}
			if len(ents) != want {
				t.Fatalf("directory holds %v, want %d entries", ents, want)
			}
		})
	}
}

// TestSaveManifestFailures: every failure of the save returns its own error and
// the manifest is not left behind when its content cannot be trusted.
func TestSaveManifestFailures(t *testing.T) {
	for _, tc := range []struct {
		name   string
		break_ func()
		want   string
		left   bool
	}{
		{"encode", func() {
			marshalManifest = func(any, string, string) ([]byte, error) { return nil, errSeam }
		}, "encode manifest", false},
		{"read back", func() { readFile = func(string) ([]byte, error) { return nil, errSeam } }, "read back manifest", true},
		{"stat", func() {
			statFile = func(p string) (os.FileInfo, error) { fi, _ := os.Stat(p); return fi, errSeam }
		}, "read back manifest", true},
		{"remove of a bad copy", func() {
			readFile = func(string) ([]byte, error) { return []byte("other"), nil }
		}, "does not read back identically", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seamsRestored(t)
			tc.break_()
			dir := realDir(t)
			path := filepath.Join(dir, "m.json")
			m := okManifest()
			err := saveManifest(path, &m)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if tc.name != "remove of a bad copy" && !errors.Is(err, errSeam) {
				t.Fatalf("err = %v does not wrap the cause", err)
			}
			if fileExists(path) != tc.left {
				t.Fatalf("manifest present = %v, want %v", fileExists(path), tc.left)
			}
		})
	}
}

// TestWriteManifestFileNeverReplaces: a manifest that appeared since the plan
// (another backup of the same name) is refused with EEXIST and left untouched;
// rename(2) would have replaced it.
func TestWriteManifestFileNeverReplaces(t *testing.T) {
	dir := realDir(t)
	path := filepath.Join(dir, "m.json")
	if err := os.WriteFile(path, []byte("earlier"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeManifestFile(path, []byte("later")); !errors.Is(err, os.ErrExist) {
		t.Fatalf("err = %v, want EEXIST", err)
	}
	if b, _ := os.ReadFile(path); string(b) != "earlier" {
		t.Fatalf("the existing manifest now holds %q", b)
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 1 {
		t.Fatalf("a temporary file was left: %v", ents)
	}
	// published: the temporary name is gone and the data is under the final one
	fresh := filepath.Join(dir, "n.json")
	if err := writeManifestFile(fresh, []byte("data")); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(fresh); string(b) != "data" {
		t.Fatalf("published file holds %q", b)
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 2 {
		t.Fatalf("the temporary name stayed: %v", ents)
	}
}

// TestSaveManifestRefusesWhatRestoreWouldRefuse: the bytes are read back through
// restore's own decoding, and a manifest it would refuse is removed.
func TestSaveManifestRefusesWhatRestoreWouldRefuse(t *testing.T) {
	path := filepath.Join(realDir(t), "m.json")
	m := okManifest()
	m.Server.Name = ""
	err := saveManifest(path, &m)
	if err == nil || !strings.Contains(err.Error(), "would be refused by restore") {
		t.Fatalf("err = %v", err)
	}
	if fileExists(path) {
		t.Fatal("a manifest restore would refuse was left in place")
	}
}

func TestBackupDeletesNothingWhenTheManifestCannotBeEncoded(t *testing.T) {
	seamsRestored(t)
	marshalManifest = func(any, string, string) ([]byte, error) { return nil, errSeam }
	b := newBk(t)
	dir := t.TempDir()
	out, err := run(b.bkArgs(dir, "--confirm")...)
	if err == nil || !strings.Contains(err.Error(), "encode manifest") || !strings.Contains(err.Error(), "nothing deleted") {
		t.Fatalf("err = %v\n%s", err, out)
	}
	b.nothingDeleted(t)
}

func TestWriteManifestFileFailures(t *testing.T) {
	dir := realDir(t)
	if err := writeManifestFile(filepath.Join(dir, "no", "such", "m.json"), []byte("x")); err == nil {
		t.Error("a missing directory was written to")
	}
	// renaming a file over a non-empty directory fails; the temporary file must not stay
	target := filepath.Join(dir, "m.json")
	if err := os.MkdirAll(filepath.Join(target, "inside"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeManifestFile(target, []byte("x")); err == nil {
		t.Error("a file replaced a directory")
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 1 {
		t.Errorf("a temporary file was left: %v", ents)
	}
}

func TestBackupCloudAndApiFailures(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(b *bkCloud)
		args  []string
		want  string
	}{
		{"authentication refused", func(b *bkCloud) { b.f.denyAuth = true }, nil, "authenticate"},
		{"snapshot refused", func(b *bkCloud) { b.createFail = true }, nil, "snapshot vm: "},
		{"attachments unreadable", func(b *bkCloud) { b.listFail = true }, nil, "list the volume attachments"},
		{"server never gone", func(b *bkCloud) { b.lag = 1 << 20 }, []string{"--wait", "--timeout=300ms"}, "server vm"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newBk(t)
			tc.setup(b)
			out, err := run(b.bkArgs(realDir(t), append([]string{"--confirm"}, tc.args...)...)...)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q\n%s", err, tc.want, out)
			}
		})
	}
}

func TestBackupFlagsRequired(t *testing.T) {
	newBk(t)
	if _, err := run("server", "backup", "--server-id=s1", "--server-name=vm", "--manifest=/x"); err == nil || !strings.Contains(err.Error(), "--cloud is required") {
		t.Errorf("err = %v", err)
	}
	for _, args := range [][]string{
		{cloudArg, "server", "backup", "--server-name=vm", "--manifest=/x"},
		{cloudArg, "server", "backup", "--server-id=s1", "--manifest=/x"},
		{cloudArg, "server", "backup", "--server-id=s1", "--server-name=vm"},
	} {
		if _, err := run(args...); err == nil {
			t.Errorf("%v: no refusal", args)
		}
	}
}

// The --help names every directory the guard refuses, and the task check.
func TestBackupHelpListsTheVolatileRoots(t *testing.T) {
	out, err := run("server", "backup", "--help")
	if err != nil {
		t.Fatal(err, out)
	}
	for _, r := range volatileBase {
		if !strings.Contains(out, r) {
			t.Errorf("the help does not name %s", r)
		}
	}
	for _, want := range []string{"/dev/shm", "/run", "OS-EXT-STS:task_state"} {
		if !strings.Contains(out, want) {
			t.Errorf("the help lacks %q", want)
		}
	}
}

// itemNotFound is the body Cinder answers with when a volume does not exist.
func itemNotFound(id string) string {
	return `{"itemNotFound": {"code": 404, "message": "Volume ` + id + ` could not be found."}}`
}
