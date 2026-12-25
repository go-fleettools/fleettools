package main

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

// rzFake is Cinder/Nova for volume extend and detach: one volume "v1" on server
// s1. Every mutation is recorded with its microversion header and body.
type rzFake struct {
	size, gbInUse, gbLimit int
	status, bootable       string
	attached               bool
	after                  string // status a mutation leads to; "" is success
	seen                   []string
	broken                 string // "METHOD path-fragment" that answers 500
	answerID, serverID     string // ids the fake puts in its answers
	srvAnswer              string
	atts                   int  // attachments reported; 0 is one
	lost                   bool // volume reads answer 500 once a mutation was sent
}

func newRZFake(t *testing.T) *rzFake {
	t.Helper()
	fakeClock(t)
	f := newFake(t)
	v := &rzFake{size: 100, gbInUse: 500, gbLimit: 1000, status: "in-use", bootable: "false", attached: true, answerID: "v1", serverID: "s1", srvAnswer: "s1"}
	const vp = "/volume/v3/p1/volumes/v1"
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reply := func(code int, x any) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(code)
			json.NewEncoder(w).Encode(x)
		}
		type m = map[string]any
		if method, part, ok := strings.Cut(v.broken, " "); ok && r.Method == method && strings.Contains(r.URL.Path, part) {
			w.WriteHeader(500)
			return
		}
		switch {
		case r.Method == "GET" && r.URL.Path == vp:
			if v.lost && len(v.seen) > 0 {
				w.WriteHeader(500)
				return
			}
			atts := []any{}
			if v.attached {
				atts = append(atts, m{"server_id": v.serverID, "device": "/dev/vdb"})
				for range v.atts - 1 {
					atts = append(atts, atts[0])
				}
			}
			reply(200, m{"volume": m{"id": v.answerID, "name": "data", "size": v.size, "status": v.status, "bootable": v.bootable, "attachments": atts}})
		case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/volume/v3/p1/os-quota-sets/"):
			reply(200, m{"quota_set": m{"id": "p1", "gigabytes": m{"in_use": v.gbInUse, "reserved": 0, "limit": v.gbLimit}}})
		case r.Method == "GET" && r.URL.Path == "/compute/v2.1/servers/s1":
			reply(200, m{"server": m{"id": v.srvAnswer, "name": "vm-4", "status": "ACTIVE"}})
		case r.Method == "POST" && r.URL.Path == vp+"/action":
			b, _ := io.ReadAll(r.Body)
			v.seen = append(v.seen, "extend "+r.Header.Get("OpenStack-API-Version")+" "+strings.TrimSpace(string(b)))
			if v.after != "" {
				v.status = v.after
			} else {
				var req struct {
					E struct {
						N int `json:"new_size"`
					} `json:"os-extend"`
				}
				json.Unmarshal(b, &req)
				v.size = req.E.N
			}
			w.WriteHeader(202)
		case r.Method == "DELETE" && r.URL.Path == "/compute/v2.1/servers/s1/os-volume_attachments/v1":
			v.seen = append(v.seen, "detach")
			if v.after != "" {
				v.status = v.after
			} else {
				v.status, v.attached = "available", false
			}
			w.WriteHeader(202)
		default:
			f.handle(w, r)
		}
	})
	return v
}

var (
	extendArgs = []string{cloudArg, "volume", "extend", "v1", "--size=200"}
	detachArgs = []string{cloudArg, "volume", "detach", "--id=v1", "--name=data", "--server=vm-4"}
)

func rzArgs(a []string, more ...string) []string { return append(append([]string{}, a...), more...) }

func TestVolumeExtendAndDetach(t *testing.T) {
	const sentExtend = `extend volume 3.42 {"os-extend":{"new_size":200}}`
	with := rzArgs
	for _, tc := range []struct {
		name string
		args []string
		set  func(*rzFake)
		out  string // in the output, or in the error when fail
		fail bool
		sent string // the one mutation, "" for none
	}{
		{name: "extend dry run", args: extendArgs, out: `plan: extend volume v1 name="data" from 100GiB to 200GiB status=in-use server=s1 device=/dev/vdb`},
		{name: "extend attached", args: with(extendArgs, "--confirm"), out: "size=200GiB (was 100GiB)", sent: sentExtend},
		{name: "extend detached", args: with(extendArgs, "--confirm"), set: func(v *rzFake) { v.status, v.attached = "available", false }, out: "size=200GiB", sent: `extend  {"os-extend":{"new_size":200}}`},
		{name: "extend same size", args: with(extendArgs, "--confirm"), set: func(v *rzFake) { v.size = 200 }, out: "already 200GiB"},
		{name: "shrink", args: with(extendArgs, "--confirm"), set: func(v *rzFake) { v.size = 300 }, out: "cannot shrink", fail: true},
		{name: "extend bad status", args: with(extendArgs, "--confirm"), set: func(v *rzFake) { v.status = "creating" }, out: "only an available or in-use", fail: true},
		{name: "quota", args: with(extendArgs, "--confirm"), set: func(v *rzFake) { v.gbInUse = 901 }, out: "99 GB free", fail: true},
		{name: "quota exactly fits", args: extendArgs, set: func(v *rzFake) { v.gbInUse = 900 }, out: "dry run"},
		{name: "quota unlimited", args: extendArgs, set: func(v *rzFake) { v.gbLimit = -1 }, out: "dry run"},
		{name: "quota nonsense", args: extendArgs, set: func(v *rzFake) { v.gbInUse = -1 }, out: "cannot be true", fail: true},
		{name: "extend fails", args: with(extendArgs, "--confirm"), set: func(v *rzFake) { v.after = "error_extending" }, out: "ended in status error_extending (", fail: true, sent: sentExtend},
		{name: "extend wait read fails", args: with(extendArgs, "--confirm"), set: func(v *rzFake) { v.lost = true }, out: "but got 500", fail: true, sent: sentExtend},
		{name: "detach wait read fails", args: with(detachArgs, "--confirm"), set: func(v *rzFake) { v.lost = true }, out: "but got 500", fail: true, sent: "detach"},
		{name: "extend cannot connect", args: with(extendArgs, "--cloud=nope"), out: "nope", fail: true},
		{name: "detach cannot connect", args: with(detachArgs, "--cloud=nope"), out: "nope", fail: true},
		{name: "extend never ends", args: with(extendArgs, "--confirm", "--timeout=5s"), set: func(v *rzFake) { v.after = "extending" }, out: "extending at 100GiB", fail: true, sent: sentExtend},
		{name: "answer for another volume", args: with(extendArgs, "--confirm"), set: func(v *rzFake) { v.answerID = "v2" }, out: `the answer is for volume "v2"`, fail: true},
		{name: "extend read fails", args: with(extendArgs, "--confirm"), set: func(v *rzFake) { v.broken = "GET /volumes/v1" }, out: "but got 500", fail: true},
		{name: "quota read fails", args: with(extendArgs, "--confirm"), set: func(v *rzFake) { v.broken = "GET os-quota-sets" }, out: "but got 500", fail: true},
		{name: "extend refused by the API", args: with(extendArgs, "--confirm"), set: func(v *rzFake) { v.broken = "POST /action" }, out: "extend volume v1:", fail: true},
		{name: "detach read fails", args: with(detachArgs, "--confirm"), set: func(v *rzFake) { v.broken = "GET /volumes/v1" }, out: "but got 500", fail: true},
		{name: "bad server id", args: with(detachArgs, "--confirm"), set: func(v *rzFake) { v.serverID = "a/b" }, out: "is not an id", fail: true},
		{name: "server read fails", args: with(detachArgs, "--confirm"), set: func(v *rzFake) { v.broken = "GET /servers/s1" }, out: "but got 500", fail: true},
		{name: "detach refused by the API", args: with(detachArgs, "--confirm"), set: func(v *rzFake) { v.broken = "DELETE os-volume_attachments" }, out: "detach volume v1 from server vm-4", fail: true},

		{name: "size missing", args: []string{cloudArg, "volume", "extend", "v1"}, out: "--size must be between", fail: true},
		{name: "size too big", args: []string{cloudArg, "volume", "extend", "v1", "--size=2001"}, out: "--size must be between", fail: true},
		{name: "extend bad timeout", args: with(extendArgs, "--timeout=0"), out: "--timeout must be positive", fail: true},
		{name: "extend bad id", args: []string{cloudArg, "volume", "extend", "a/b", "--size=200"}, out: "is not an id", fail: true},
		{name: "extend no cloud", args: extendArgs[1:], out: "--cloud is required", fail: true},

		{name: "detach dry run", args: detachArgs, out: `plan: detach volume v1 name="data" size=100GiB device=/dev/vdb from server vm-4 id=s1`},
		{name: "detach", args: with(detachArgs, "--confirm"), out: "detached: volume=v1", sent: "detach"},
		{name: "detach again", args: with(detachArgs, "--confirm"), set: func(v *rzFake) { v.status, v.attached = "available", false }, out: "not attached: nothing to do"},
		{name: "wrong name", args: []string{cloudArg, "volume", "detach", "--id=v1", "--name=other", "--server=vm-4", "--confirm"}, out: `is named "data", not "other"`, fail: true},
		{name: "bootable", args: with(detachArgs, "--confirm"), set: func(v *rzFake) { v.bootable = "true" }, out: "bootable", fail: true},
		{name: "bootable unknown", args: with(detachArgs, "--confirm"), set: func(v *rzFake) { v.bootable = "" }, out: "bootable", fail: true},
		{name: "several attachments", args: with(detachArgs, "--confirm"), set: func(v *rzFake) { v.atts = 2 }, out: "with 2 attachments", fail: true},
		{name: "answer for another server", args: with(detachArgs, "--confirm"), set: func(v *rzFake) { v.srvAnswer = "s2" }, out: `the answer is for server "s2"`, fail: true},
		{name: "wrong server", args: with(detachArgs, "--confirm", "--server=vm-9"), out: `is on the server named "vm-4", not "vm-9"`, fail: true},
		{name: "detach bad status", args: with(detachArgs, "--confirm"), set: func(v *rzFake) { v.status = "detaching" }, out: "only an in-use volume", fail: true},
		{name: "detach fails", args: with(detachArgs, "--confirm"), set: func(v *rzFake) { v.after = "error_detaching" }, out: "error_detaching", fail: true, sent: "detach"},
		{name: "detach never ends", args: with(detachArgs, "--confirm", "--timeout=5s"), set: func(v *rzFake) { v.after = "detaching" }, out: "may still complete", fail: true, sent: "detach"},
		{name: "no name", args: []string{cloudArg, "volume", "detach", "--id=v1", "--server=vm-4"}, out: "are required", fail: true},
		{name: "no server", args: []string{cloudArg, "volume", "detach", "--id=v1", "--name=data"}, out: "are required", fail: true},
		{name: "no volume id", args: []string{cloudArg, "volume", "detach", "--name=data", "--server=vm-4"}, out: "are required", fail: true},
		{name: "detach bad timeout", args: with(detachArgs, "--timeout=0"), out: "--timeout must be positive", fail: true},
		{name: "detach bad id", args: []string{cloudArg, "volume", "detach", "--id=a/b", "--name=x", "--server=vm-4"}, out: "is not an id", fail: true},
		{name: "detach no cloud", args: detachArgs[1:], out: "--cloud is required", fail: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := newRZFake(t)
			if tc.set != nil {
				tc.set(v)
			}
			out, err := run(tc.args...)
			switch {
			case tc.fail && (err == nil || !strings.Contains(err.Error(), tc.out)):
				t.Fatalf("want an error with %q, got %v\n%s", tc.out, err, out)
			case !tc.fail && (err != nil || !strings.Contains(out, tc.out)):
				t.Fatalf("want %q, got %v\n%s", tc.out, err, out)
			}
			if got := strings.Join(v.seen, "|"); got != tc.sent {
				t.Fatalf("sent %q, want %q", got, tc.sent)
			}
		})
	}
}
