package main

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

// svFake answers the two GETs of server-volumes over newFake and records
// every request, so a test can assert nothing but GETs was sent.
func svFake(t *testing.T, attached string) (*fakeCloud, *[]string) {
	t.Helper()
	f := newFake(t)
	var seen []string
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Method + " " + r.URL.Path
		reply := func(code int, body string) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(code)
			io.WriteString(w, body)
		}
		switch key {
		case "GET /compute/v2.1/servers/sv1":
			seen = append(seen, key)
			reply(200, `{"server":{"id":"sv1","status":"ACTIVE","os-extended-volumes:volumes_attached":`+attached+`}}`)
		case "GET /compute/v2.1/servers/nope":
			seen = append(seen, key)
			reply(404, `{"itemNotFound":{"message":"Instance nope could not be found.","code":404}}`)
		case "GET /volume/v3/p1/volumes/root":
			seen = append(seen, key)
			reply(200, `{"volume":{"id":"root","size":100,"bootable":"true","snapshot_id":"50df464e-2786-496f-8aed-9a5a6a568e7e","volume_image_metadata":{"image_id":"img9","image_name":"win"}}}`)
		case "GET /volume/v3/p1/volumes/data":
			seen = append(seen, key)
			reply(200, `{"volume":{"id":"data","size":10,"bootable":"false","snapshot_id":null}}`)
		default:
			if r.Method != http.MethodGet && r.URL.Path != "/v3/auth/tokens" {
				seen = append(seen, key)
			}
			f.handle(w, r)
		}
	})
	return f, &seen
}

func TestServerVolumesListsEachVolume(t *testing.T) {
	_, seen := svFake(t, `[{"id":"root"},{"id":"data"}]`)
	out, err := run(cloudArg, "server", "volumes", "--server=sv1")
	if err != nil {
		t.Fatal(err, out)
	}
	for _, want := range []string{
		`volume=root size=100GiB bootable="true" snapshot_id="50df464e-2786-496f-8aed-9a5a6a568e7e" image_id="img9" image_name="win"` + "\n",
		`volume=data size=10GiB bootable="false" snapshot_id="" image_id="" image_name=""` + "\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	for _, k := range *seen {
		if !strings.HasPrefix(k, "GET ") {
			t.Errorf("non-GET request %s", k)
		}
	}
	if len(*seen) != 3 {
		t.Errorf("requests %v, want the server and its two volumes", *seen)
	}
}

func TestServerVolumesNoVolumeIsExplicit(t *testing.T) {
	svFake(t, `[]`)
	out, err := run(cloudArg, "server", "volumes", "--server=sv1")
	if err != nil || !strings.Contains(out, "server sv1 has no attached volume") {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestServerVolumesUnknownServerIsNamed(t *testing.T) {
	svFake(t, `[]`)
	_, err := run(cloudArg, "server", "volumes", "--server=nope")
	if err == nil || !strings.Contains(err.Error(), "server nope not found") {
		t.Fatalf("err = %v", err)
	}
}

func TestServerVolumesArgsAndFailures(t *testing.T) {
	svFake(t, `[]`)
	if _, err := run(cloudArg, "server", "volumes"); err == nil || !strings.Contains(err.Error(), "--server is required") {
		t.Fatalf("args: %v", err)
	}
	f, _ := svFake(t, `[{"id":"root"}]`)
	f.srv.Config.Handler = failing(f.srv.Config.Handler, "GET /volume/v3/p1/volumes/root")
	if _, err := run(cloudArg, "server", "volumes", "--server=sv1"); err == nil || !strings.Contains(err.Error(), "volume root of server sv1") {
		t.Fatalf("volume failure: %v", err)
	}
}

func TestServerVolumesBoundsTheAnswer(t *testing.T) {
	f, _ := svFake(t, `[]`)
	inner := f.srv.Config.Handler
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/compute/v2.1/servers/sv1" {
			io.WriteString(w, `{"server":{"id":"sv1","name":"`+strings.Repeat("a", 5<<20)+`"}}`)
			return
		}
		inner.ServeHTTP(w, r)
	})
	_, err := run(cloudArg, "server", "volumes", "--server=sv1")
	if err == nil || !strings.Contains(err.Error(), errBodyTooLarge.Error()) {
		t.Fatalf("err = %v", err)
	}
}

func TestServerVolumesNeedsACloudAndAuth(t *testing.T) {
	if _, err := run("server", "volumes", "--server=sv1"); err == nil || !strings.Contains(err.Error(), "--cloud is required") {
		t.Fatalf("no cloud: %v", err)
	}
	f, _ := svFake(t, `[]`)
	f.denyAuth = true
	if _, err := run(cloudArg, "server", "volumes", "--server=sv1"); err == nil || !strings.Contains(err.Error(), "authenticate") {
		t.Fatalf("denied auth: %v", err)
	}
}

func TestServerVolumesRefusesNonIDs(t *testing.T) {
	for _, id := range []string{"a/b", "a?b", "a#b", "a*b", "a[b", "a]b", "a b", "a\tb", "a\x01b", "a%2fb", `a\b`} {
		svFake(t, `[]`)
		if _, err := run(cloudArg, "server", "volumes", "--server="+id); err == nil || !strings.Contains(err.Error(), "is not an id") {
			t.Errorf("--server %q: %v", id, err)
		}
	}
	// a volume id returned by Nova gets the same check, and no volume is read
	_, seen := svFake(t, `[{"id":"../x"}]`)
	if _, err := run(cloudArg, "server", "volumes", "--server=sv1"); err == nil || !strings.Contains(err.Error(), "is not an id") {
		t.Fatalf("volume id: %v", err)
	}
	if len(*seen) != 1 {
		t.Fatalf("requests %v", *seen)
	}
}

func TestServerVolumesRefusesAnAnswerForAnotherServer(t *testing.T) {
	f, _ := svFake(t, `[]`)
	inner := f.srv.Config.Handler
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/compute/v2.1/servers/sv1" {
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"server":{"id":"other","os-extended-volumes:volumes_attached":[]}}`)
			return
		}
		inner.ServeHTTP(w, r)
	})
	out, err := run(cloudArg, "server", "volumes", "--server=sv1")
	if err == nil || !strings.Contains(err.Error(), "the answer is for server") || strings.Contains(out, "no attached") {
		t.Fatalf("%v\n%s", err, out)
	}
}
