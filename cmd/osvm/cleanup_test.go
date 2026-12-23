package main

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestVolumeDeleteDryRunThenConfirm(t *testing.T) {
	fastDelete(t)
	f := newFake(t)
	f.track = true
	out, err := run(cloudArg, "volume", "delete", "--id=v1", "--name=vm-data")
	if err != nil || !strings.Contains(out, "plan: delete volume vm-data id=v1") || !strings.Contains(out, "dry run") {
		t.Fatalf("dry run: %v\n%s", err, out)
	}
	if d := f.deletes(); len(d) != 0 {
		t.Fatalf("a dry run deleted %v", d)
	}
	out, err = run(cloudArg, "volume", "delete", "--id=v1", "--name=vm-data", "--confirm")
	if err != nil || !strings.Contains(out, "volume deleted: vm-data id=v1") {
		t.Fatalf("confirm: %v\n%s", err, out)
	}
	if d := f.deletes(); len(d) != 1 || !strings.HasSuffix(d[0], "/volumes/v1") {
		t.Fatalf("deletes %v", d)
	}
}

func TestVolumeDeleteRefusals(t *testing.T) {
	cases := map[string]struct {
		args []string
		want string
	}{
		"no cloud":   {[]string{"volume", "delete", "--id=v1", "--name=vm-data", "--confirm"}, "--cloud is required"},
		"no name":    {[]string{cloudArg, "volume", "delete", "--id=v1", "--confirm"}, "--id and --name are required"},
		"wildcard":   {[]string{cloudArg, "volume", "delete", "--id=v1", "--name=*", "--confirm"}, "no wildcard"},
		"wrong name": {[]string{cloudArg, "volume", "delete", "--id=v1", "--name=other", "--confirm"}, `is named "vm-data", not "other"`},
		"unknown":    {[]string{cloudArg, "volume", "delete", "--id=nope", "--name=x", "--confirm"}, "nope"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			_, err := run(c.args...)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
			if d := f.deletes(); len(d) != 0 {
				t.Fatalf("a refusal deleted %v", d)
			}
		})
	}
}

// --id is joined into the URL path: a value that is not a plain id is refused
// before any request is sent.
func TestVolumeDeleteRefusesAnIDThatIsNotAnID(t *testing.T) {
	for _, id := range []string{"../v1", "v1/x", "v1#x", "v 1", "v1\n", ".", "%2e"} {
		f := newFake(t)
		_, err := run(cloudArg, "volume", "delete", "--id="+id, "--name=vm-data", "--confirm")
		if err == nil || !strings.Contains(err.Error(), "is not an id") {
			t.Errorf("id %q: err = %v", id, err)
		}
		if d := f.deletes(); len(d) != 0 {
			t.Errorf("id %q deleted %v", id, d)
		}
	}
}

// A volume that does not exist is exit 3 (not found), as for `volume show`;
// any other read failure stays exit 1.
func TestVolumeDeleteMissingVolumeExitsNotFound(t *testing.T) {
	f := newFake(t)
	_, err := run(cloudArg, "volume", "delete", "--id=nope", "--name=x", "--confirm")
	if err == nil || exitCodeOf(err) != exitNotFound || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("err = %v, exit %d", err, exitCodeOf(err))
	}
	if d := f.deletes(); len(d) != 0 {
		t.Fatalf("deleted %v", d)
	}
	g := newFake(t)
	g.fail["GET /volume/v3/p1/volumes/v1"] = 0
	_, err = run(cloudArg, "volume", "delete", "--id=v1", "--name=vm-data", "--confirm")
	if err == nil || exitCodeOf(err) != 1 {
		t.Fatalf("a read failure: err = %v, exit %d", err, exitCodeOf(err))
	}
}

// The volume returned must be the one asked for: an answer for another id
// (a proxy, a broken endpoint) deletes nothing.
func TestVolumeDeleteRefusesAnAnswerForAnotherVolume(t *testing.T) {
	f := newFake(t)
	f.track = true
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/volume/v3/p1/volumes/v9" {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"volume":{"id":"v1","name":"vm-data","status":"available","size":1,"attachments":[]}}`)
			return
		}
		f.handle(w, r)
	})
	_, err := run(cloudArg, "volume", "delete", "--id=v9", "--name=vm-data", "--confirm")
	if err == nil || !strings.Contains(err.Error(), "the answer is for volume") {
		t.Fatalf("err = %v", err)
	}
	if d := f.deletes(); len(d) != 0 {
		t.Fatalf("deleted %v", d)
	}
}

func TestVolumeDeleteUnnamed(t *testing.T) {
	fastDelete(t)
	f := newFake(t)
	f.track = true
	f.unnamedVolume = true
	out, err := run(cloudArg, "volume", "delete", "--id=v1", "--unnamed", "--confirm")
	if err != nil || !strings.Contains(out, "volume deleted:  id=v1") {
		t.Fatalf("%v\n%s", err, out)
	}
	if d := f.deletes(); len(d) != 1 {
		t.Fatalf("deletes %v", d)
	}
	for _, args := range [][]string{{"--id=v1", "--name=x", "--unnamed"}, {"--unnamed"}, {"--id=v*", "--unnamed"}} {
		if _, err := run(append([]string{cloudArg, "volume", "delete"}, args...)...); err == nil || !strings.Contains(err.Error(), "--unnamed takes one exact --id and no --name") {
			t.Errorf("%v: err = %v", args, err)
		}
	}
	// a named volume is refused: --unnamed is not a way around the name
	g := newFake(t)
	if _, err := run(cloudArg, "volume", "delete", "--id=v1", "--unnamed", "--confirm"); err == nil || !strings.Contains(err.Error(), `is named "vm-data", not ""`) {
		t.Fatalf("err = %v", err)
	}
	if d := g.deletes(); len(d) != 0 {
		t.Fatalf("deleted %v", d)
	}
}

func TestVolumeDeleteRefusesAnAttachedVolume(t *testing.T) {
	f := newFake(t)
	f.attachedVolume = true
	_, err := run(cloudArg, "volume", "delete", "--id=v1", "--name=vm-data", "--confirm")
	if err == nil || !strings.Contains(err.Error(), "only an unattached volume is deleted") {
		t.Fatalf("err = %v", err)
	}
	if d := f.deletes(); len(d) != 0 {
		t.Fatalf("deleted %v", d)
	}
}

func TestImageDeleteDryRunThenConfirm(t *testing.T) {
	f := newFake(t)
	out, err := run(cloudArg, "image", "delete", "--id=img1", "--name=new")
	if err != nil || !strings.Contains(out, "plan: delete image new id=img1") || !strings.Contains(out, "dry run") {
		t.Fatalf("dry run: %v\n%s", err, out)
	}
	if d := f.deletes(); len(d) != 0 {
		t.Fatalf("a dry run deleted %v", d)
	}
	out, err = run(cloudArg, "image", "delete", "--id=img1", "--name=new", "--confirm")
	if err != nil || !strings.Contains(out, "image deleted: new id=img1") {
		t.Fatalf("confirm: %v\n%s", err, out)
	}
	if d := f.deletes(); len(d) != 1 || !strings.HasSuffix(d[0], "/images/img1") {
		t.Fatalf("deletes %v", d)
	}
}

func TestImageDeleteRefusals(t *testing.T) {
	cases := map[string]struct {
		args       []string
		visibility string
		want       string
	}{
		"no cloud":   {[]string{"image", "delete", "--id=img1", "--name=new", "--confirm"}, "private", "--cloud is required"},
		"no id":      {[]string{cloudArg, "image", "delete", "--name=new", "--confirm"}, "private", "--id and --name are required"},
		"wildcard":   {[]string{cloudArg, "image", "delete", "--id=img?", "--name=new", "--confirm"}, "private", "no wildcard"},
		"wrong name": {[]string{cloudArg, "image", "delete", "--id=img1", "--name=old", "--confirm"}, "private", `is named "new", not "old"`},
		"public":     {[]string{cloudArg, "image", "delete", "--id=img1", "--name=new", "--confirm"}, "public", "not private"},
		"unknown":    {[]string{cloudArg, "image", "delete", "--id=nope", "--name=new", "--confirm"}, "private", "nope"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.imgVisibility = c.visibility
			_, err := run(c.args...)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
			if d := f.deletes(); len(d) != 0 {
				t.Fatalf("a refusal deleted %v", d)
			}
		})
	}
}
