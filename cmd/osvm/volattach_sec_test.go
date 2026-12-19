package main

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Security review of #578 (head f8d3c2a). Every TestSecVolumeAttach* test
// fails on the reviewed head; the TestSecControlVolumeAttach* tests pass and
// pin what was checked and found sound.

var vaSecArgs = []string{cloudArg, "volume", "create", "--id=s1", "--server=vm-4", "--name=data-4", "--size-gb=200", "--confirm"}

// answer makes the fake answer body (status code) to every request pred
// selects, ahead of the stateful handler.
func (v *vaFake) answer(code int, body string, pred func(r *http.Request) bool) {
	next := v.f.srv.Config.Handler
	v.f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if pred(r) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(code)
			io.WriteString(w, body)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// paths records the path of every request the fake receives.
func (v *vaFake) paths() func() []string {
	var mu sync.Mutex
	var seen []string
	next := v.f.srv.Config.Handler
	v.f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Method+" "+r.URL.Path)
		mu.Unlock()
		next.ServeHTTP(w, r)
	})
	return func() []string { mu.Lock(); defer mu.Unlock(); return append([]string(nil), seen...) }
}

// hasControl says whether s carries a control character other than the line
// feeds that end the tool's own lines.
func hasControl(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool { return r != '\n' && (r < 0x20 || r == 0x7f || r == 0x9b) }) >= 0
}

func attachedLines(out string) (n int) {
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "attached: volume=") {
			n++
		}
	}
	return n
}

const forgedLine = `attached: volume=forged name="data-4" size=200GiB server=vm-4 id=s1 device=/dev/sda`

// F1. The id Cinder answers to the create is printed with %s, joined into the
// path of the next GET and sent to Nova as the volume to attach, unchecked
// (server-volumes checks the same kind of value with checkID).
func TestSecVolumeAttachCreatedIDCannotForgeALine(t *testing.T) {
	v := newVAFake(t)
	v.answer(202, `{"volume":{"id":"vol1\n`+strings.ReplaceAll(forgedLine, `"`, `\"`)+`","name":"data-4","size":200,"status":"creating"}}`,
		func(r *http.Request) bool { return r.Method == "POST" && r.URL.Path == "/volume/v3/p1/volumes" })
	out, err := run(vaSecArgs...)
	t.Logf("err=%v\nout=%q", err, out)
	if attachedLines(out) != 0 {
		t.Errorf("nothing was attached, yet a line reads as an attachment:\n%s", out)
	}
}

func TestSecVolumeAttachCreatedIDCannotReachAnotherPath(t *testing.T) {
	v := newVAFake(t)
	v.answer(202, `{"volume":{"id":"x/../../../../compute/v2.1/servers/s2","name":"data-4","size":200,"status":"creating"}}`,
		func(r *http.Request) bool { return r.Method == "POST" && r.URL.Path == "/volume/v3/p1/volumes" })
	seen := v.paths()
	_, err := run(vaSecArgs...)
	if err == nil {
		t.Error("a created id that is not an id was accepted")
	}
	for _, p := range seen() {
		if strings.Contains(p, "..") {
			t.Errorf("the id the API answered was joined into a path: %s", p)
		}
	}
}

// F1. The device comes from Nova's attachment list and is printed with %s on
// the line a caller parses.
func TestSecVolumeAttachDeviceCannotForgeALine(t *testing.T) {
	for name, dev := range map[string]string{
		"line":   `/dev/vdb\n` + strings.ReplaceAll(forgedLine, `"`, `\"`),
		"escape": `/dev/vdb\u001b[2K\r` + strings.ReplaceAll(forgedLine, `"`, `\"`),
		"field":  `/dev/vdb device=/dev/sda`,
	} {
		t.Run(name, func(t *testing.T) {
			v := newVAFake(t)
			v.answer(200, `{"volumeAttachments":[{"volumeId":"vol1","serverId":"s1","device":"`+dev+`"}]}`,
				func(r *http.Request) bool {
					return r.Method == "GET" && r.URL.Path == "/compute/v2.1/servers/s1/os-volume_attachments"
				})
			out, err := run(vaSecArgs...)
			t.Logf("err=%v\nout=%q", err, out)
			if hasControl(out) {
				t.Errorf("a control character of the answer reached the terminal: %q", out)
			}
			if attachedLines(out) > 1 || strings.Contains(out, "device=/dev/sda") {
				t.Errorf("the device forged a line or a field:\n%s", out)
			}
		})
	}
}

// F1. The idempotent path prints the existing volume's id, status and its
// attachments' server id and device with %s.
func TestSecVolumeAttachExistingVolumeCannotForgeALine(t *testing.T) {
	v := newVAFake(t)
	v.vols["vol1"] = map[string]any{"id": "vol1", "name": "data-4", "size": 200, "status": "in-use\x1b[2K\r" + forgedLine,
		"attachments": []any{map[string]any{"server_id": "s9\nalready attached to server vm-4 id=s1 device=/dev/sda", "device": "/dev/vdc\x1b[1A"}}}
	v.order = append(v.order, "vol1")
	out, err := run(vaSecArgs...)
	t.Logf("err=%v\nout=%q", err, out)
	if hasControl(out) {
		t.Errorf("a control character of the answer reached the terminal: %q", out)
	}
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "already attached to server vm-4") {
			t.Errorf("the volume is attached to s9, a line says this server:\n%s", out)
		}
	}
}

// F1. The server status and the body of a failed answer end in the error main
// prints on the terminal.
func TestSecVolumeAttachErrorsCarryNoControlCharacter(t *testing.T) {
	cases := map[string]func(v *vaFake){
		"server status": func(v *vaFake) {
			v.answer(200, `{"server":{"id":"s1","name":"vm-4","status":"SHUTOFF\u001b]0;owned\u0007\u001b[2K\rosvm: ok"}}`,
				func(r *http.Request) bool { return r.Method == "GET" && r.URL.Path == "/compute/v2.1/servers/s1" })
		},
		"error body": func(v *vaFake) {
			v.answer(500, "\x1b[2K\rosvm: attached",
				func(r *http.Request) bool { return r.Method == "POST" && r.URL.Path == "/volume/v3/p1/volumes" })
		},
		"volume status": func(v *vaFake) {
			v.answer(200, `{"volume":{"id":"vol1","status":"error\u001b[2K\rattached"}}`,
				func(r *http.Request) bool { return r.Method == "GET" && r.URL.Path == "/volume/v3/p1/volumes/vol1" })
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			v := newVAFake(t)
			setup(v)
			out, err := run(vaSecArgs...)
			if err == nil {
				t.Fatalf("no refusal:\n%s", out)
			}
			if hasControl(err.Error()) || hasControl(out) {
				t.Errorf("a control character of the answer reached the terminal: err=%q out=%q", err, out)
			}
		})
	}
}

// F2. The final line states the requested size and name, never what Cinder
// answered: a volume of another size is reported as the one asked for.
func TestSecVolumeAttachReportsTheVolumeThatWasCreated(t *testing.T) {
	v := newVAFake(t)
	next := v.f.srv.Config.Handler
	v.f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" && r.URL.Path == "/volume/v3/p1/volumes" {
			v.mu.Lock()
			v.vols["vol1"] = map[string]any{"id": "vol1", "name": "someone-elses", "size": 1, "status": "available", "attachments": []any{}}
			v.order = append(v.order, "vol1")
			v.seen = append(v.seen, "POST "+r.URL.Path)
			v.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(202)
			io.WriteString(w, `{"volume":{"id":"vol1","name":"someone-elses","size":1,"status":"available"}}`)
			return
		}
		next.ServeHTTP(w, r)
	})
	out, err := run(vaSecArgs...)
	t.Logf("err=%v\nout=%q", err, out)
	if err == nil && strings.Contains(out, "size=200GiB server=vm-4") {
		t.Errorf("Cinder answered a 1 GiB volume named someone-elses; the tool attached it and reported 200 GiB data-4:\n%s", out)
	}
	if v.attached["vol1"] != "" {
		t.Errorf("a volume that is not the one asked for was attached to %s", v.attached["vol1"])
	}
}

// F3. A quota answer that cannot be true opens the check: a negative in_use
// adds room, a negative limit other than -1 reads as unlimited.
func TestSecVolumeAttachQuotaAnswerThatCannotBeTrue(t *testing.T) {
	cases := map[string]string{
		"negative in_use":   `{"quota_set":{"id":"p1","gigabytes":{"in_use":-1000,"reserved":0,"limit":10},"volumes":{"in_use":0,"reserved":0,"limit":10}}}`,
		"negative reserved": `{"quota_set":{"id":"p1","gigabytes":{"in_use":0,"reserved":-1000,"limit":10},"volumes":{"in_use":0,"reserved":0,"limit":10}}}`,
		"limit -5":          `{"quota_set":{"id":"p1","gigabytes":{"in_use":0,"reserved":0,"limit":-5},"volumes":{"in_use":0,"reserved":0,"limit":10}}}`,
		"count in_use":      `{"quota_set":{"id":"p1","gigabytes":{"in_use":0,"reserved":0,"limit":5000},"volumes":{"in_use":-50,"reserved":0,"limit":0}}}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			v := newVAFake(t)
			v.answer(200, body, func(r *http.Request) bool {
				return r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/volume/v3/p1/os-quota-sets/")
			})
			out, err := run(vaSecArgs...)
			if err == nil {
				t.Errorf("a quota answer that cannot be true was taken as room for 200 GiB:\n%s", out)
			}
			if m := v.mutations(); len(m) != 0 {
				t.Errorf("sent %v", m)
			}
		})
	}
}

// F4. The volume listing follows next links for as long as the API serves
// them: a dry run never ends and keeps every page.
func TestSecVolumeAttachListingIsBounded(t *testing.T) {
	v := newVAFake(t)
	const served = 400
	var pages atomic.Int64
	next := v.f.srv.Config.Handler
	v.f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && (r.URL.Path == "/volume/v3/p1/volumes/detail" || r.URL.Path == "/volume/v3/p1/volumes") {
			n := pages.Add(1)
			w.Header().Set("Content-Type", "application/json")
			if n >= served { // the test must end even where the tool would not
				io.WriteString(w, `{"volumes":[]}`)
				return
			}
			fmt.Fprintf(w, `{"volumes":[{"id":"o%d","name":"other"}],"volumes_links":[{"rel":"next","href":"http://%s%s?marker=o%d"}]}`, n, r.Host, r.URL.Path, n)
			return
		}
		next.ServeHTTP(w, r)
	})
	_, err := run(cloudArg, "volume", "create", "--id=s1", "--server=vm-4", "--name=data-4", "--size-gb=200")
	if n := pages.Load(); n >= served {
		t.Errorf("the listing followed every one of the %d pages it was served (err=%v): no bound on pages", n, err)
	}
}

// F5. --timeout is "the bound of each wait", but a look that never answers is
// never abandoned: no request carries a deadline.
func TestSecVolumeAttachTimeoutBoundsALookThatHangs(t *testing.T) {
	v := newVAFake(t)
	release := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	next := v.f.srv.Config.Handler
	v.f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && r.URL.Path == "/volume/v3/p1/volumes/vol1" {
			select {
			case <-release:
			case <-r.Context().Done():
			}
			http.Error(w, "{}", 503)
			return
		}
		next.ServeHTTP(w, r)
	})
	done := make(chan error, 1)
	go func() {
		_, err := run(append(append([]string(nil), vaSecArgs...), "--timeout=200ms")...)
		done <- err
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		unblock()
		<-done
		t.Error("--timeout=200ms: the command was still waiting on one unanswered GET after 3 s")
	}
}

// F6. An existing volume of the name ends the run with success whatever it is
// attached to: a caller that chains on the exit status continues although
// nothing is attached to the server it named. Strict: a volume attached to
// another server is a non-zero exit and nothing is sent; a volume this command
// did not create (no metadata) is the same; only the volume marked for this
// server ends attached to s1.
func TestSecVolumeAttachExistingVolumeOnAnotherServerIsNotSuccess(t *testing.T) {
	for name, c := range map[string]struct {
		att    []any
		marked bool
		ok     bool
	}{
		"another server":           {[]any{map[string]any{"server_id": "s2", "device": "/dev/vdb"}}, true, false},
		"another server, no mark":  {[]any{map[string]any{"server_id": "s2", "device": "/dev/vdb"}}, false, false},
		"no server, no mark":       {[]any{}, false, false},
		"no server, marked for s1": {[]any{}, true, true},
	} {
		t.Run(name, func(t *testing.T) {
			v := newVAFake(t)
			if c.marked {
				existing(v, 200, "available", c.att)
			} else {
				existingUnmarked(v, 200, "available", c.att)
			}
			out, err := run(vaSecArgs...)
			if c.ok {
				if err != nil || v.attached["vol1"] != "s1" {
					t.Fatalf("err=%v attached=%v\n%s", err, v.attached, out)
				}
				return
			}
			if err == nil {
				t.Fatalf("exit 0 for a volume that is not this server's:\n%s", out)
			}
			if m := v.mutations(); len(m) != 0 || v.isAttached() {
				t.Fatalf("sent %v, attached %v", m, v.attached)
			}
		})
	}
}

// Control: a dry run sends GETs only, the sign-in apart.
func TestSecControlVolumeAttachDryRunSendsOnlyReads(t *testing.T) {
	v := newVAFake(t)
	seen := v.paths()
	if out, err := run(cloudArg, "volume", "create", "--id=s1", "--server=vm-4", "--name=data-4", "--size-gb=200"); err != nil {
		t.Fatal(err, out)
	}
	for _, p := range seen() {
		if !strings.HasPrefix(p, "GET ") && p != "POST /v3/auth/tokens" {
			t.Errorf("a dry run sent %s", p)
		}
	}
}

// Control: no failure prints the password or the token.
func TestSecControlVolumeAttachErrorsCarryNoCredential(t *testing.T) {
	for _, path := range []string{"/v3/auth/tokens", "/compute/v2.1/servers/s1", "/volume/v3/p1/volumes", "/compute/v2.1/servers/s1/os-volume_attachments"} {
		v := newVAFake(t)
		var tok atomic.Value
		tok.Store("")
		next := v.f.srv.Config.Handler
		v.f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if h := r.Header.Get("X-Auth-Token"); h != "" {
				tok.Store(h)
			}
			if r.URL.Path == path && (r.Method == "POST" || path == "/compute/v2.1/servers/s1") {
				http.Error(w, `{"error":"boom"}`, 500)
				return
			}
			next.ServeHTTP(w, r)
		})
		out, err := run(vaSecArgs...)
		if err == nil {
			t.Fatalf("%s: no failure", path)
		}
		all := out + err.Error()
		if strings.Contains(all, "not-a-real-password") {
			t.Errorf("%s: the password is in the output: %s", path, all)
		}
		if s := tok.Load().(string); s != "" && strings.Contains(all, s) {
			t.Errorf("%s: the token is in the output: %s", path, all)
		}
	}
}
