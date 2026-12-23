package main

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

// Security review of #558. Each test fails on the reviewed head.

// An image name is chosen by whoever registered the image (another tenant, for
// a public or shared image) and Cinder copies it into volume_image_metadata.
// It must not be able to add a line that reads as another volume.
func TestSecServerVolumesImageNameCannotForgeALine(t *testing.T) {
	f, _ := svFake(t, `[{"id":"root"}]`)
	inner := f.srv.Config.Handler
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/volume/v3/p1/volumes/root" {
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"volume":{"id":"root","size":100,"bootable":"true","volume_image_metadata":{"image_id":"img9","image_name":"win\nvolume=forged size=1GiB bootable=false snapshot_id= image_id= image_name=x"}}}`)
			return
		}
		inner.ServeHTTP(w, r)
	})
	out, err := run(cloudArg, "server", "volumes", "--server=sv1")
	if err != nil {
		t.Fatal(err, out)
	}
	n := 0
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "volume=") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("one volume is attached, %d lines read as a volume:\n%s", n, out)
	}
}

// A --server value that is not an id reaches another endpoint (the value is
// joined into the path as typed). A reply that is not that server must not be
// reported as "has no attached volume".
func TestSecServerVolumesReplyThatIsNotTheServer(t *testing.T) {
	f, _ := svFake(t, `[]`)
	inner := f.srv.Config.Handler
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/compute/v2.1/servers/detail" {
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"servers":[{"id":"sv1","os-extended-volumes:volumes_attached":[{"id":"root"}]}]}`)
			return
		}
		inner.ServeHTTP(w, r)
	})
	out, err := run(cloudArg, "server", "volumes", "--server=detail")
	t.Logf("out=%q err=%v", out, err)
	if err == nil {
		t.Errorf("a reply that is not server %q was accepted:\n%s", "detail", out)
	}
	if strings.Contains(out, "has no attached volume") {
		t.Errorf("a negative was printed about a server that was never read:\n%s", out)
	}
}
