package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
)

// vaFake is a stateful Cinder/Nova for volume create over newFake: two ACTIVE
// servers (s1 "vm-4", s2 "vm-7", s3 "vm-off" SHUTOFF), a volume quota and the
// volumes created so far. Every non-GET request is recorded.
type vaFake struct {
	mu       sync.Mutex
	vols     map[string]map[string]any // id -> volume
	order    []string
	seen     []string
	gbLimit  int
	gbInUse  int
	volLimit int
	getsLeft int // GETs of a new volume that still answer "creating"
	attached map[string]string
	bodies   []string
	answerID string // when set, a server GET answers with this id
	f        *fakeCloud
}

func newVAFake(t *testing.T) *vaFake {
	t.Helper()
	fakeClock(t)
	f := newFake(t)
	v := &vaFake{vols: map[string]map[string]any{}, gbLimit: 5000, volLimit: 100, attached: map[string]string{}, f: f}
	servers := map[string][2]string{"s1": {"vm-4", "ACTIVE"}, "s2": {"vm-7", "ACTIVE"}, "s3": {"vm-off", "SHUTOFF"}}
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Method + " " + r.URL.Path
		reply := func(code int, body string) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(code)
			io.WriteString(w, body)
		}
		js := func(x any) string { b, _ := json.Marshal(x); return string(b) }
		v.mu.Lock()
		defer v.mu.Unlock()
		const cv = "/compute/v2.1/servers/"
		const bv = "/volume/v3/p1/"
		if r.Method != http.MethodGet && r.URL.Path != "/v3/auth/tokens" {
			v.seen = append(v.seen, key)
		}
		switch {
		case r.Method == "GET" && strings.HasPrefix(r.URL.Path, cv) && !strings.Contains(r.URL.Path[len(cv):], "/"):
			id := r.URL.Path[len(cv):]
			s, ok := servers[id]
			if !ok {
				reply(404, `{"itemNotFound":{"message":"no","code":404}}`)
				return
			}
			if v.answerID != "" {
				id = v.answerID
			}
			reply(200, `{"server":{"id":"`+id+`","name":"`+s[0]+`","status":"`+s[1]+`"}}`)
		case r.Method == "GET" && strings.HasPrefix(r.URL.Path, bv+"os-quota-sets/"):
			reply(200, fmt.Sprintf(`{"quota_set":{"id":"p1","gigabytes":{"in_use":%d,"reserved":0,"limit":%d},"volumes":{"in_use":%d,"reserved":0,"limit":%d}}}`, v.gbInUse, v.gbLimit, len(v.order), v.volLimit))
		case key == "GET "+bv+"volumes/detail" || key == "GET "+bv+"volumes":
			all := []map[string]any{}
			for _, id := range v.order {
				if n := r.URL.Query().Get("name"); n == "" || v.vols[id]["name"] == n {
					all = append(all, v.vols[id])
				}
			}
			reply(200, `{"volumes":`+js(all)+`}`)
		case key == "POST "+bv+"volumes":
			b, _ := io.ReadAll(r.Body)
			v.bodies = append(v.bodies, string(b))
			var req struct {
				Volume struct {
					Size       int               `json:"size"`
					Name       string            `json:"name"`
					VolumeType string            `json:"volume_type"`
					Metadata   map[string]string `json:"metadata"`
				} `json:"volume"`
			}
			json.Unmarshal(b, &req)
			id := fmt.Sprintf("vol%d", len(v.order)+1)
			v.vols[id] = map[string]any{"id": id, "name": req.Volume.Name, "size": req.Volume.Size, "status": "creating", "attachments": []any{}, "metadata": req.Volume.Metadata}
			v.order = append(v.order, id)
			v.getsLeft = 1
			reply(202, `{"volume":`+js(v.vols[id])+`}`)
		case r.Method == "GET" && strings.HasPrefix(r.URL.Path, bv+"volumes/"):
			vol, ok := v.vols[r.URL.Path[len(bv+"volumes/"):]]
			if !ok {
				reply(404, `{}`)
				return
			}
			if vol["status"] == "creating" {
				if v.getsLeft > 0 {
					v.getsLeft--
				} else {
					vol["status"] = "available"
				}
			}
			reply(200, `{"volume":`+js(vol)+`}`)
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/os-volume_attachments"):
			b, _ := io.ReadAll(r.Body)
			var req struct {
				A struct {
					VolumeID string `json:"volumeId"`
				} `json:"volumeAttachment"`
			}
			json.Unmarshal(b, &req)
			srv := strings.TrimSuffix(r.URL.Path[len(cv):], "/os-volume_attachments")
			v.attached[req.A.VolumeID] = srv
			v.vols[req.A.VolumeID]["status"] = "in-use"
			v.vols[req.A.VolumeID]["attachments"] = []any{map[string]any{"server_id": srv, "device": "/dev/vdb"}}
			reply(200, `{"volumeAttachment":{"volumeId":"`+req.A.VolumeID+`","device":"/dev/vdb"}}`)
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/os-volume_attachments"):
			as := []map[string]any{}
			for vid, s := range v.attached {
				if s == strings.TrimSuffix(r.URL.Path[len(cv):], "/os-volume_attachments") {
					as = append(as, map[string]any{"volumeId": vid, "device": "/dev/vdb", "serverId": s})
				}
			}
			reply(200, `{"volumeAttachments":`+js(as)+`}`)
		default:
			f.handle(w, r)
		}
	})
	return v
}

func (v *vaFake) mutations() []string {
	v.mu.Lock()
	defer v.mu.Unlock()
	return append([]string(nil), v.seen...)
}

func TestVolumeAttachDryRunPrintsThePlanAndSendsNothing(t *testing.T) {
	v := newVAFake(t)
	out, err := run(cloudArg, "volume", "create", "--id=s1", "--server=vm-4", "--name=data-4", "--size-gb=200", "--type=ceph")
	if err != nil {
		t.Fatal(err, out)
	}
	want := `plan: create empty volume "data-4" size=200GiB type=ceph, then attach it to server vm-4 id=s1 status=ACTIVE`
	if !strings.Contains(out, want) || !strings.Contains(out, "dry run: nothing sent") {
		t.Fatalf("output:\n%s", out)
	}
	if m := v.mutations(); len(m) != 0 {
		t.Fatalf("a dry run sent %v", m)
	}
}

func TestVolumeAttachCreatesAttachesAndPrintsTheDevice(t *testing.T) {
	v := newVAFake(t)
	out, err := run(cloudArg, "volume", "create", "--id=s1", "--server=vm-4", "--name=data-4", "--size-gb=200", "--type=ceph", "--confirm")
	if err != nil {
		t.Fatal(err, out)
	}
	if !strings.Contains(out, `attached: volume=vol1 name="data-4" size=200GiB server=vm-4 id=s1 device=/dev/vdb`) {
		t.Fatalf("output:\n%s", out)
	}
	m := v.mutations()
	if len(m) != 2 || m[0] != "POST /volume/v3/p1/volumes" || m[1] != "POST /compute/v2.1/servers/s1/os-volume_attachments" {
		t.Fatalf("mutations %v", m)
	}
	if b := v.bodies[0]; !strings.Contains(b, `"volume_type":"ceph"`) || strings.Contains(b, "imageRef") {
		t.Fatalf("create body %s", b)
	}
}

// One run per server with distinct names: each volume goes to its own server.
func TestVolumeAttachOncePerServerWithDistinctNames(t *testing.T) {
	v := newVAFake(t)
	for _, c := range [][3]string{{"s1", "vm-4", "data-4"}, {"s2", "vm-7", "data-7"}} {
		out, err := run(cloudArg, "volume", "create", "--id="+c[0], "--server="+c[1], "--name="+c[2], "--size-gb=100", "--confirm")
		if err != nil || !strings.Contains(out, "server="+c[1]+" id="+c[0]+" device=/dev/vdb") {
			t.Fatalf("%v\n%s", err, out)
		}
	}
	if v.attached["vol1"] != "s1" || v.attached["vol2"] != "s2" {
		t.Fatalf("attached %v", v.attached)
	}
}

func TestVolumeAttachIsIdempotentByName(t *testing.T) {
	v := newVAFake(t)
	args := []string{cloudArg, "volume", "create", "--id=s1", "--server=vm-4", "--name=data-4", "--size-gb=100", "--confirm"}
	if _, err := run(args...); err != nil {
		t.Fatal(err)
	}
	before := len(v.mutations())
	out, err := run(args...)
	if err != nil || !strings.Contains(out, `volume "data-4" already exists: id=vol1`) || !strings.Contains(out, "already attached to server vm-4 id=s1 device=/dev/vdb") {
		t.Fatalf("%v\n%s", err, out)
	}
	if len(v.mutations()) != before {
		t.Fatalf("a repeat sent %v", v.mutations()[before:])
	}
}

func TestVolumeAttachRefusals(t *testing.T) {
	cases := []struct {
		name string
		args []string
		pre  func(*vaFake)
		want string
	}{
		{"not active", []string{"--id=s3", "--server=vm-off", "--size-gb=10"}, nil, "SHUTOFF: a volume is attached to an ACTIVE server only"},
		{"name mismatch", []string{"--id=s1", "--server=vm-7", "--size-gb=10"}, nil, `is named "vm-4", not "vm-7"`},
		{"unknown id", []string{"--id=zz", "--server=vm-4", "--size-gb=10"}, nil, "server zz"},
		{"too big", []string{"--id=s1", "--server=vm-4", "--size-gb=2001"}, nil, "between 1 and 2000"},
		{"zero", []string{"--id=s1", "--server=vm-4", "--size-gb=0"}, nil, "between 1 and 2000"},
		{"no id", []string{"--server=vm-4", "--size-gb=10"}, nil, "--id and --server are required"},
		{"wildcard", []string{"--id=s*", "--server=vm-4", "--size-gb=10"}, nil, "no wildcard"},
		{"over quota", []string{"--id=s1", "--server=vm-4", "--size-gb=600"}, func(v *vaFake) { v.gbLimit, v.gbInUse = 1000, 500 }, "exceeds the free volume quota: 500 GB free"},
		{"volume count", []string{"--id=s1", "--server=vm-4", "--size-gb=1"}, func(v *vaFake) { v.volLimit = 0 }, "volume quota is full"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			v := newVAFake(t)
			if c.pre != nil {
				c.pre(v)
			}
			args := append([]string{cloudArg, "volume", "create", "--name=data", "--confirm"}, c.args...)
			_, err := run(args...)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
			if m := v.mutations(); len(m) != 0 {
				t.Fatalf("a refusal sent %v", m)
			}
		})
	}
}

func TestVolumeAttachNeedsANameAndACloud(t *testing.T) {
	newVAFake(t)
	if _, err := run(cloudArg, "volume", "create", "--id=s1", "--server=vm-4", "--size-gb=1"); err == nil || !strings.Contains(err.Error(), "--name is required") {
		t.Fatalf("name: %v", err)
	}
	if _, err := run("volume", "create", "--id=s1", "--server=vm-4", "--name=x", "--size-gb=1"); err == nil || !strings.Contains(err.Error(), "--cloud is required") {
		t.Fatalf("cloud: %v", err)
	}
}

func TestVolumeAttachRefusesSeveralVolumesOfTheName(t *testing.T) {
	v := newVAFake(t)
	for _, id := range []string{"vol1", "vol2"} {
		v.vols[id] = map[string]any{"id": id, "name": "data-4", "size": 1, "status": "available"}
		v.order = append(v.order, id)
	}
	_, err := run(cloudArg, "volume", "create", "--id=s1", "--server=vm-4", "--name=data-4", "--size-gb=1", "--confirm")
	if err == nil || !strings.Contains(err.Error(), "2 volumes are named") || len(v.mutations()) != 0 {
		t.Fatalf("%v %v", err, v.mutations())
	}
}

func TestVolumeAttachKeepsTheVolumeWhenTheAttachFails(t *testing.T) {
	v := newVAFake(t)
	v.f.srv.Config.Handler = failing(v.f.srv.Config.Handler, "POST /compute/v2.1/servers/s1/os-volume_attachments")
	out, err := run(cloudArg, "volume", "create", "--id=s1", "--server=vm-4", "--name=data-4", "--size-gb=5", "--confirm")
	if err == nil || !strings.Contains(err.Error(), "attach volume vol1 to server vm-4") {
		t.Fatalf("%v\n%s", err, out)
	}
	if m := v.mutations(); len(m) != 1 || m[0] != "POST /volume/v3/p1/volumes" {
		t.Fatalf("mutations %v (nothing may be deleted)", m)
	}
}

// failWhen answers 500 to every request the predicate selects.
func (v *vaFake) failWhen(pred func(r *http.Request) bool) {
	next := v.f.srv.Config.Handler
	v.f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if pred(r) {
			http.Error(w, `{"error":"boom"}`, 500)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (v *vaFake) created() bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	return len(v.order) > 0
}

func (v *vaFake) isAttached() bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	return len(v.attached) > 0
}

func TestVolumeAttachRefusesBadFlagsBeforeAnyCall(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"id with a slash", []string{"--id=s1/x", "--server=vm-4", "--name=d", "--size-gb=1"}, `is not an id`},
		{"wildcard in the name", []string{"--id=s1", "--server=vm-4", "--name=d*", "--size-gb=1"}, "--name is exact"},
		{"line break in the name", []string{"--id=s1", "--server=vm-4", "--name=d\nx", "--size-gb=1"}, "--name is exact"},
		{"line break in the type", []string{"--id=s1", "--server=vm-4", "--name=d", "--size-gb=1", "--type=a\nb"}, "--type has a line break"},
		{"zero timeout", []string{"--id=s1", "--server=vm-4", "--name=d", "--size-gb=1", "--timeout=0s"}, "--timeout must be positive"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			v := newVAFake(t)
			_, err := run(append([]string{cloudArg, "volume", "create", "--confirm"}, c.args...)...)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
			if m := v.mutations(); len(m) != 0 {
				t.Fatalf("a refusal sent %v", m)
			}
		})
	}
}

func TestVolumeAttachFailures(t *testing.T) {
	const bv = "/volume/v3/p1/"
	args := []string{cloudArg, "volume", "create", "--id=s1", "--server=vm-4", "--name=data-4", "--size-gb=5", "--confirm"}
	cases := []struct {
		name  string
		setup func(v *vaFake)
		want  string
		muts  int // mutations that may have happened
	}{
		{"sign-in fails", func(v *vaFake) {
			v.failWhen(func(r *http.Request) bool { return r.URL.Path == "/v3/auth/tokens" })
		}, "", 0},
		{"server read fails", func(v *vaFake) {
			v.failWhen(func(r *http.Request) bool { return r.Method == "GET" && r.URL.Path == "/compute/v2.1/servers/s1" })
		}, "server s1: Expected HTTP response code", 0},
		{"server answers another id", func(v *vaFake) { v.answerID = "s2" }, `the answer is for server "s2"`, 0},
		{"quota read fails", func(v *vaFake) {
			v.failWhen(func(r *http.Request) bool {
				return r.Method == "GET" && strings.HasPrefix(r.URL.Path, bv+"os-quota-sets/")
			})
		}, "volume quota: Expected HTTP response code", 0},
		{"create fails", func(v *vaFake) {
			v.failWhen(func(r *http.Request) bool { return r.Method == "POST" && r.URL.Path == bv+"volumes" })
		}, `create volume "data-4"`, 0},
		{"duplicate check fails after the create", func(v *vaFake) {
			v.failWhen(func(r *http.Request) bool {
				return r.Method == "GET" && (r.URL.Path == bv+"volumes/detail" || r.URL.Path == bv+"volumes") && v.created()
			})
		}, "created volume vol1", 1},
		{"wait for available fails", func(v *vaFake) {
			v.failWhen(func(r *http.Request) bool { return r.Method == "GET" && r.URL.Path == bv+"volumes/vol1" })
		}, "volume vol1: Expected HTTP response code", 1},
		{"wait for in-use fails", func(v *vaFake) {
			v.failWhen(func(r *http.Request) bool {
				return r.Method == "GET" && r.URL.Path == bv+"volumes/vol1" && v.isAttached()
			})
		}, "volume vol1: Expected HTTP response code", 2},
		{"device read fails", func(v *vaFake) {
			v.failWhen(func(r *http.Request) bool {
				return r.Method == "GET" && r.URL.Path == "/compute/v2.1/servers/s1/os-volume_attachments"
			})
		}, "list the volume attachments of server s1", 2},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			v := newVAFake(t)
			c.setup(v)
			out, err := run(args...)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q\n%s", err, c.want, out)
			}
			if strings.Contains(out, "attached: volume=") {
				t.Fatalf("a failure reported success:\n%s", out)
			}
			if m := v.mutations(); len(m) != c.muts {
				t.Fatalf("mutations %v, want %d (nothing may be deleted)", m, c.muts)
			}
		})
	}
}
