package main

import (
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func TestImageListPrintsRowsAndIsReadOnly(t *testing.T) {
	f := newFake(t)
	f.images = `{"images":[{"id":"i2","name":"b \"quoted\"","status":"active","visibility":"private","owner":"p","size":7},{"id":"i1","name":"a","status":"active","visibility":"public"}]}`
	out, err := run(cloudArg, "image", "list")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "image=i1 status=active visibility=public") || !strings.Contains(out, `name="b \"quoted\""`) || !strings.HasSuffix(out, "2 images\n") {
		t.Errorf("out = %q", out)
	}
	if strings.Index(out, "image=i1") > strings.Index(out, "image=i2") {
		t.Errorf("rows are not sorted by name: %q", out)
	}
	out, err = run(cloudArg, "image", "list", "--json")
	if err != nil || !strings.HasPrefix(out, "{") || !strings.Contains(out, `"count": 2`) && !strings.Contains(out, `"count":2`) {
		t.Errorf("json = %q, %v", out, err)
	}
}

func TestImageListEmptyAndUnread(t *testing.T) {
	f := newFake(t)
	f.images = `{"images":[]}`
	if out, err := run(cloudArg, "image", "list"); err != nil || out != "0 images\n" {
		t.Errorf("empty: %q, %v", out, err)
	}
	f = newFake(t)
	f.fail["GET /image/v2/images"] = 0
	_, err := run(cloudArg, "image", "list")
	if err == nil || !strings.HasPrefix(err.Error(), "UNREAD: ") || exitCodeOf(err) != 4 {
		t.Errorf("unread: %v (%d)", err, exitCodeOf(err))
	}
	f = newFake(t)
	f.denyAuth = true
	if out, err := run(cloudArg, "image", "list"); err == nil || !strings.HasPrefix(err.Error(), "UNREAD: ") || !strings.Contains(err.Error(), "images of") || exitCodeOf(err) != 4 || out != "" {
		t.Errorf("denied auth: %q %v", out, err)
	}
	if _, err := run("image", "list"); err == nil || !strings.Contains(err.Error(), "--cloud is required") {
		t.Errorf("no cloud: %v", err)
	}
}

// A repeated image id means the pages loop: UNREAD, no rows, never a listing.
func TestImageListRepeatedIDIsUnread(t *testing.T) {
	f := newFake(t)
	f.images = `{"images":[{"id":"i1","name":"a"},{"id":"i1","name":"b"}]}`
	out, err := run(cloudArg, "image", "list")
	if err == nil || !strings.HasPrefix(err.Error(), "UNREAD: ") || !strings.Contains(err.Error(), "listed twice") || exitCodeOf(err) != 4 || out != "" {
		t.Errorf("repeated id: %q %v", out, err)
	}
}

// Rows with the same name keep a fixed order, by id, whatever the service's order.
func TestImageListSortsEqualNamesByID(t *testing.T) {
	f := newFake(t)
	f.images = `{"images":[{"id":"i2","name":"same"},{"id":"i1","name":"same"},{"id":"i0","name":"zzz"},{"id":"i9","name":"aaa"}]}`
	out, err := run(cloudArg, "image", "list")
	if err != nil {
		t.Fatal(err)
	}
	last := -1
	for _, id := range []string{"image=i9 ", "image=i1 ", "image=i2 ", "image=i0 "} {
		at := strings.Index(out, id)
		if at <= last {
			t.Fatalf("order wrong at %q:\n%s", id, out)
		}
		last = at
	}
}

// TestCommandTreeIsNounVerb pins the shape: every command below the root is a
// noun group whose children are verbs, no Use word has a hyphen, and none of the
// old flat names exists any more (no deprecated alias is kept).
func TestCommandTreeIsNounVerb(t *testing.T) {
	root := RootCmd()
	var walk func(c *cobra.Command, path string)
	walk = func(c *cobra.Command, path string) {
		for _, ch := range c.Commands() {
			name := ch.Name()
			if strings.Contains(name, "-") {
				t.Errorf("%s %s: hyphenated command word", path, name)
			}
			if len(ch.Aliases) != 0 {
				t.Errorf("%s %s: aliases %v", path, name, ch.Aliases)
			}
			walk(ch, path+" "+name)
		}
	}
	walk(root, "osvm")
	tops := map[string]bool{}
	for _, c := range root.Commands() {
		tops[c.Name()] = true
	}
	for _, old := range []string{"create", "delete", "reboot", "resize", "shelve", "unshelve", "backup", "restore", "hostkeys",
		"allow", "revoke", "rules", "attach", "group", "image-build", "image-upload", "image-delete", "image-download",
		"image-build-windows", "image-build-windows-kvm", "server-volumes", "screen-timeline"} {
		if tops[old] {
			t.Errorf("flat command %q still registered at the top level", old)
		}
	}
	for _, want := range []string{"inventory", "clouds", "quota", "server", "secgroup", "image", "floating", "volume", "snapshot"} {
		if !tops[want] {
			t.Errorf("top-level %q missing", want)
		}
	}
}
