package main

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

// TestReviewServerVolumesRefusesPathCharsInID: --server is pasted verbatim into
// /servers/{id} by gophercloud (no escaping). "sv1?x=1" reaches GET
// /servers/sv1 and the command reports sv1's volumes under another name;
// "sv1/../../x" walks the compute endpoint. reboot.go:39 refuses "*?[]" and
// PathEscapes its request id; server-volumes refuses nothing.
func TestReviewServerVolumesRefusesPathCharsInID(t *testing.T) {
	for _, id := range []string{"sv1?x=1", "sv1#frag", "../servers/sv1"} {
		t.Run(id, func(t *testing.T) {
			_, seen := svFake(t, `[{"id":"root"}]`)
			out, err := run(cloudArg, "server", "volumes", "--server="+id)
			if err == nil {
				t.Fatalf("--server %q accepted; requests %v\n%s", id, *seen, out)
			}
		})
	}
}

// TestReviewServerVolumesOutputInjection: image_name is copied from a Glance
// image name, which any image owner (a shared or public image) chooses. A
// newline in it forges a whole "volume=" line in the line-oriented output.
func TestReviewServerVolumesOutputInjection(t *testing.T) {
	f, _ := svFake(t, `[{"id":"root"}]`)
	inner := f.srv.Config.Handler
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/volume/v3/p1/volumes/root" {
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"volume":{"id":"root","size":100,"bootable":"true","volume_image_metadata":{"image_id":"img9","image_name":"win\nvolume=forged size=1GiB bootable=false snapshot_id= image_id= image_name="}}}`)
			return
		}
		inner.ServeHTTP(w, r)
	})
	out, err := run(cloudArg, "server", "volumes", "--server=sv1")
	if err != nil {
		t.Fatal(err, out)
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "volume=forged") {
			t.Fatalf("a field from the cloud forged an output line:\n%s", out)
		}
	}
}
