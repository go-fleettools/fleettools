package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/gophercloud/gophercloud/v2/openstack/blockstorage/v3/volumes"
	"github.com/gophercloud/gophercloud/v2/pagination"
)

const (
	volPage1 = `{"volumes":[
 {"id":"v-orphan","name":"win \"boot\"\nforged=1","status":"available","size":80,"bootable":"true","created_at":"2026-12-01T10:00:00.000000","attachments":[],"metadata":{"garm-boot-volume":"untagged:abc"}},
 {"id":"v-att","name":"data","status":"in-use","size":10,"bootable":"false","created_at":"2026-12-02T10:00:00.000000","attachments":[{"server_id":"s2"},{"server_id":"s1"}],"metadata":null}
 ],"volumes_links":[{"rel":"next","href":"%s/volume/v3/p1/volumes/detail?marker=v-att"}]}`
	volPage2 = `{"volumes":[{"id":"v-last","name":"","status":"error","size":1,"bootable":"false","created_at":"2026-12-03T10:00:00.000000","attachments":[],"metadata":{}}]}`
)

// volsFake serves GET /volumes/detail in two pages and GET /volumes/{id}.
func volsFake(t *testing.T, page1, page2 string, page2Code int) (*fakeCloud, *[]string) {
	t.Helper()
	f := newFake(t)
	var seen []string
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v3/auth/tokens" {
			seen = append(seen, r.Method+" "+r.URL.RequestURI())
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/volume/v3/p1/volumes/detail":
			if r.URL.Query().Get("marker") == "" {
				p := page1
				if strings.Contains(p, "%s") {
					p = fmt.Sprintf(p, f.srv.URL)
				}
				io.WriteString(w, p)
				return
			}
			w.WriteHeader(page2Code)
			io.WriteString(w, page2)
		case r.Method == http.MethodGet && r.URL.Path == "/volume/v3/p1/volumes/v-att":
			io.WriteString(w, `{"volume":{"id":"v-att","name":"data","status":"in-use","size":10,"bootable":"false","created_at":"2026-12-02T10:00:00.000000","attachments":[{"server_id":"s1"}],"metadata":{"garm-x":"y"}}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/volume/v3/p1/volumes/gone":
			w.WriteHeader(404)
			io.WriteString(w, `{"itemNotFound":{"message":"gone","code":404}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/volume/v3/p1/volumes/other":
			io.WriteString(w, `{"volume":{"id":"not-other"}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/volume/v3/p1/volumes/noid":
			io.WriteString(w, `{"volume":{"name":"x"}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/volume/v3/p1/volumes/boom":
			http.Error(w, `{"error":"boom"}`, 500)
		default:
			f.handle(w, r)
		}
	})
	return f, &seen
}

func TestVolumeListEveryPage(t *testing.T) {
	_, seen := volsFake(t, volPage1, volPage2, 200)
	out, err := run(cloudArg, "volume", "list")
	if err != nil {
		t.Fatal(err, out)
	}
	for _, want := range []string{
		`volume=v-orphan status=available size=80GiB bootable="true" created_at=2026-12-01T10:00:00Z unattached=true attachments=[] name="win \"boot\"\nforged=1" metadata={"garm-boot-volume":"untagged:abc"}` + "\n",
		`volume=v-att status=in-use size=10GiB bootable="false" created_at=2026-12-02T10:00:00Z unattached=false attachments=["s1","s2"] name="data" metadata={}` + "\n",
		`volume=v-last status=error size=1GiB`,
		"3 volumes (1 unattached)\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, "\nforged=1") {
		t.Errorf("a name forged a line:\n%s", out)
	}
	for _, k := range *seen {
		if !strings.HasPrefix(k, "GET ") {
			t.Errorf("non-GET request %s", k)
		}
	}
}

func TestVolumeListUnattachedFilter(t *testing.T) {
	volsFake(t, volPage1, volPage2, 200)
	out, err := run(cloudArg, "volume", "list", "--unattached")
	if err != nil {
		t.Fatal(err, out)
	}
	if strings.Contains(out, "v-att ") || strings.Contains(out, "v-last") || !strings.Contains(out, "v-orphan") || !strings.Contains(out, "1 volumes (1 unattached)") {
		t.Errorf("filter:\n%s", out)
	}
}

// A volume with no attachment is an orphan only when its status is available:
// reserved (attach in progress or shelved), attaching, detaching, error and
// maintenance are not (Cinder v3 api-ref, volume status table).
func TestVolumeListUnattachedNeedsStatusAvailable(t *testing.T) {
	page := `{"volumes":[`
	for i, st := range []string{"available", "reserved", "attaching", "detaching", "maintenance", "error"} {
		if i > 0 {
			page += ","
		}
		page += fmt.Sprintf(`{"id":"v-%s","name":"n","status":%q,"size":1,"bootable":"false","created_at":"2026-12-03T10:00:00.000000","attachments":[],"metadata":{}}`, st, st)
	}
	page += `]}`
	volsFake(t, page, "", 200)
	out, err := run(cloudArg, "volume", "list", "--unattached")
	if err != nil {
		t.Fatal(err, out)
	}
	if !strings.Contains(out, "v-available") || !strings.Contains(out, "1 volumes (1 unattached)") {
		t.Errorf("only the available volume is an orphan:\n%s", out)
	}
	for _, st := range []string{"reserved", "attaching", "detaching", "maintenance", "error"} {
		if strings.Contains(out, "v-"+st+" ") {
			t.Errorf("%s volume reported as an orphan:\n%s", st, out)
		}
	}
	out, err = run(cloudArg, "volume", "list")
	if err != nil || !strings.Contains(out, "volume=v-reserved status=reserved size=1GiB bootable=\"false\" created_at=2026-12-03T10:00:00Z unattached=false") || !strings.Contains(out, "6 volumes (1 unattached)") {
		t.Errorf("%v\n%s", err, out)
	}
}

// A service that serves a next link for ever, with a fresh id on each page,
// ends in UNREAD and no rows, not in an endless run.
func TestVolumeListPageCapIsUnread(t *testing.T) {
	f := newFake(t)
	pages := 0
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/volume/v3/p1/volumes/detail" {
			pages++
			w.Header().Set("Content-Type", "application/json")
			if pages > maxListPages+5 {
				// bounded: without the cap the listing ENDS here and succeeds,
				// so the assertion below fails instead of the test hanging
				fmt.Fprint(w, `{"volumes":[]}`)
				return
			}
			fmt.Fprintf(w, `{"volumes":[{"id":"v-%d","name":"n","status":"available","size":1,"bootable":"false","created_at":"2026-12-03T10:00:00.000000","attachments":[],"metadata":{}}],"volumes_links":[{"rel":"next","href":"%s/volume/v3/p1/volumes/detail?marker=v-%d"}]}`, pages, f.srv.URL, pages)
			return
		}
		f.handle(w, r)
	})
	out, err := run(cloudArg, "volume", "list")
	if err == nil || exitCodeOf(err) != exitUnread || !strings.Contains(err.Error(), "UNREAD:") || !strings.Contains(err.Error(), "more than") || strings.Contains(out, "volume=") {
		t.Fatalf("%v %q", err, out)
	}
	if pages > maxListPages+1 {
		t.Errorf("followed %d pages, cap is %d", pages, maxListPages)
	}
}

// An id or a status with a space, a line break or an escape sequence is
// quoted in the text output, so it cannot forge a field or a line.
func TestVolumeListHostileIDAndStatusAreQuoted(t *testing.T) {
	f := newFake(t)
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/volume/v3/p1/volumes/detail" {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"volumes":[{"id":"v-1\nvolume=forged","name":"n","status":"available unattached=true\u001b[2J","size":1,"bootable":"false","created_at":"2026-12-03T10:00:00.000000","attachments":[],"metadata":{}},{"id":"v-2","name":"n","status":"","size":1,"bootable":"false","created_at":"2026-12-03T10:00:00.000000","attachments":[],"metadata":{}}]}`)
			return
		}
		f.handle(w, r)
	})
	out, err := run(cloudArg, "volume", "list")
	if err != nil {
		t.Fatal(err, out)
	}
	if !strings.Contains(out, `volume=v-2 status="" `) {
		t.Errorf("empty status not shown as \"\": %q", out)
	}
	if strings.Contains(out, "\x1b") || strings.Count(out, "\n") != 3 || !strings.Contains(out, `volume="v-1\nvolume=forged" status="available unattached=true\x1b[2J"`) {
		t.Errorf("%q", out)
	}
}

func TestVolumeListJSON(t *testing.T) {
	volsFake(t, volPage1, volPage2, 200)
	out, err := run(cloudArg, "volume", "list", "--json")
	if err != nil {
		t.Fatal(err, out)
	}
	var got struct {
		Count   int         `json:"count"`
		Volumes []volumeRow `json:"volumes"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err, out)
	}
	if got.Count != 3 || len(got.Volumes) != 3 || got.Volumes[0].Metadata["garm-boot-volume"] != "untagged:abc" || got.Volumes[1].Attachments[0] != "s1" || !got.Volumes[0].Unattached || got.Volumes[2].Unattached {
		t.Errorf("%+v", got)
	}
}

func TestVolumeListEmptyProjectIsExplicit(t *testing.T) {
	volsFake(t, `{"volumes":[]}`, "", 200)
	out, err := run(cloudArg, "volume", "list")
	if err != nil || out != "0 volumes\n" {
		t.Fatalf("%v %q", err, out)
	}
	out, err = run(cloudArg, "volume", "list", "--json")
	if err != nil || !strings.Contains(out, `"count": 0`) || !strings.Contains(out, `"volumes": []`) {
		t.Fatalf("%v %q", err, out)
	}
}

func TestVolumeListPageDecodeFailureIsUnread(t *testing.T) {
	volsFake(t, volPage1, volPage2, 200)
	old := extractVolumes
	extractVolumes = func(pagination.Page) ([]volumes.Volume, error) { return nil, errors.New("bad page") }
	defer func() { extractVolumes = old }()
	_, err := run(cloudArg, "volume", "list")
	if err == nil || !strings.HasPrefix(err.Error(), "UNREAD: ") || exitCodeOf(err) != 4 {
		t.Fatalf("err = %v", err)
	}
}

func TestVolumeListIncompleteIsUnreadNotEmpty(t *testing.T) {
	cases := map[string]struct {
		p1, p2 string
		code   int
		want   string
	}{
		"500 on page 2":     {volPage1, `{"error":"boom"}`, 500, "could not be listed completely"},
		"garbled page 2":    {volPage1, `{"volumes":[{"id":`, 200, "could not be listed completely"},
		"looping pages":     {volPage1, `{"volumes":[{"id":"v-orphan"}]}`, 200, "listed twice"},
		"volume without id": {volPage1, `{"volumes":[{"name":"x"}]}`, 200, "without an id"},
		"garbled page 1":    {`{"x":`, "", 200, "UNREAD"}}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			volsFake(t, c.p1, c.p2, c.code)
			out, err := run(cloudArg, "volume", "list")
			if err == nil || !strings.HasPrefix(err.Error(), "UNREAD: ") || !strings.Contains(err.Error(), c.want) || exitCodeOf(err) != 4 {
				t.Fatalf("err = %v (code %d)", err, exitCodeOf(err))
			}
			if strings.Contains(out, "volume=") || strings.Contains(out, "0 volumes") {
				t.Errorf("a partial listing was printed:\n%s", out)
			}
		})
	}
}

func TestVolumeNeedsACloudAuthAndBlockStorage(t *testing.T) {
	for _, args := range [][]string{{"volume", "list"}, {"volume", "show", "v-att"}} {
		if _, err := run(args...); err == nil || !strings.Contains(err.Error(), "--cloud is required") {
			t.Fatalf("%v no cloud: %v", args, err)
		}
		f, _ := volsFake(t, `{"volumes":[]}`, "", 200)
		f.denyAuth = true
		if _, err := run(append([]string{cloudArg}, args...)...); exitCodeOf(err) != 4 || !strings.HasPrefix(err.Error(), "UNREAD: ") {
			t.Fatalf("%v denied auth: %v", args, err)
		}
		f, _ = volsFake(t, `{"volumes":[]}`, "", 200)
		f.services = []string{"compute", "network", "image", "identity"}
		if _, err := run(append([]string{cloudArg}, args...)...); exitCodeOf(err) != 4 || !strings.Contains(err.Error(), "no block storage service") {
			t.Fatalf("%v no cinder: %v", args, err)
		}
	}
}

func TestVolumeShow(t *testing.T) {
	volsFake(t, "", "", 200)
	out, err := run(cloudArg, "volume", "show", "v-att")
	if err != nil || !strings.Contains(out, `volume=v-att status=in-use size=10GiB`) || !strings.Contains(out, `metadata={"garm-x":"y"}`) {
		t.Fatalf("%v\n%s", err, out)
	}
	out, err = run(cloudArg, "volume", "show", "v-att", "--json")
	if err != nil || !strings.Contains(out, `"garm-x": "y"`) {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestVolumeShowExitCodes(t *testing.T) {
	volsFake(t, "", "", 200)
	_, err := run(cloudArg, "volume", "show", "gone")
	if exitCodeOf(err) != 3 || !strings.Contains(err.Error(), "volume gone not found") {
		t.Errorf("not found: %v (%d)", err, exitCodeOf(err))
	}
	for id, want := range map[string]string{"boom": "could not be read", "other": "the answer is for volume", "noid": "without an id"} {
		_, err := run(cloudArg, "volume", "show", id)
		if exitCodeOf(err) != 4 || err == nil || !strings.HasPrefix(err.Error(), "UNREAD: ") || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v (%d)", id, err, exitCodeOf(err))
		}
	}
	for _, id := range []string{"a/b", "a?b", ".."} {
		if _, err := run(cloudArg, "volume", "show", id); err == nil || !strings.Contains(err.Error(), "is not an id") || exitCodeOf(err) != 1 {
			t.Errorf("%q: %v", id, err)
		}
	}
	if _, err := run(cloudArg, "volume", "show"); err == nil {
		t.Error("no id accepted")
	}
}

func TestExitCodeOfPlainError(t *testing.T) {
	if exitCodeOf(errors.New("x")) != 1 || exitCodeOf(&exitError{7, errors.New("x")}) != 7 {
		t.Error("exit codes")
	}
	if e := (&exitError{3, io.EOF}); !errors.Is(e, io.EOF) {
		t.Error("Unwrap")
	}
}

func TestVolumeGroupAndRemovedFlatCommands(t *testing.T) {
	volsFake(t, "", "", 200)
	out, err := run("volume")
	if err != nil || !strings.Contains(out, "list") || !strings.Contains(out, "show") || !strings.Contains(out, "delete") || !strings.Contains(out, "snapshot") {
		t.Fatalf("group help: %v\n%s", err, out)
	}
	if !strings.Contains(out, "create") {
		t.Errorf("no create verb:\n%s", out)
	}
	// the flat spellings are gone
	for _, old := range []string{"volume-attach", "volume-delete", "volume-from-image", "volume-snapshot"} {
		if _, err := run(cloudArg, old); err == nil || !strings.Contains(err.Error(), "unknown command") {
			t.Errorf("%s still exists: %v", old, err)
		}
	}
}

func TestVolumeCreateModes(t *testing.T) {
	volsFake(t, "", "", 200)
	for name, c := range map[string]struct {
		args []string
		want string
	}{
		"image with attach flags": {[]string{"--image=i1", "--name=g", "--size-gb=1", "--id=s1"}, "--image cannot be combined"},
		"image with confirm":      {[]string{"--image=i1", "--name=g", "--size-gb=1", "--confirm"}, "--image cannot be combined"},
		"image with type":         {[]string{"--image=i1", "--name=g", "--size-gb=1", "--type=x"}, "--image cannot be combined"},
		"image no name":           {[]string{"--image=i1", "--size-gb=1"}, "required"},
		"image no size":           {[]string{"--image=i1", "--name=g"}, "required"},
		"image zero timeout":      {[]string{"--image=i1", "--name=g", "--size-gb=1", "--timeout=0s"}, "--timeout must be positive"},
		"attach mode no server":   {[]string{"--name=g", "--size-gb=1"}, "required"},
	} {
		out, err := run(append([]string{cloudArg, "volume", "create"}, c.args...)...)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v\n%s", name, err, out)
		}
	}
	if _, err := run("volume", "create", "--image=i1", "--name=g", "--size-gb=1"); err == nil || !strings.Contains(err.Error(), "--cloud is required") {
		t.Errorf("no cloud: %v", err)
	}
}
