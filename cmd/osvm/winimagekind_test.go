package main

import (
	"strings"
	"testing"
	"time"
)

// A specialized image must never answer a search for the generalized prefix,
// and its properties must say which kind it is (fleettools#634 review).
func TestDefaultWindowsImageName(t *testing.T) {
	at := time.Date(2026, 12, 24, 11, 5, 0, 0, time.FixedZone("CET", 3600))
	if got := defaultWindowsImageName(false, at); got != "garm-runner-windows-20261224-1005" {
		t.Errorf("generalized: %q", got)
	}
	spec := defaultWindowsImageName(true, at)
	if spec != "garm-specialized-windows-20261224-1005" {
		t.Errorf("specialized: %q", spec)
	}
	if strings.HasPrefix(spec, generalizedImagePrefix) {
		t.Errorf("%q shares the generalized prefix %q", spec, generalizedImagePrefix)
	}
}

func TestFinishedImageProps(t *testing.T) {
	before := len(windowsImageProps)
	for _, c := range []struct {
		specialized, virtio bool
		want                string
		disk, nic           string
	}{
		{false, false, "generalized", "sata", "e1000e"},
		{true, false, "specialized", "sata", "e1000e"},
		{true, true, "specialized", "virtio", "virtio"},
	} {
		m := finishedImageProps(c.specialized, c.virtio)
		if m[imageKindProp] != c.want {
			t.Errorf("specialized=%v: %s=%q, want %q", c.specialized, imageKindProp, m[imageKindProp], c.want)
		}
		if m["hw_disk_bus"] != c.disk || m["hw_vif_model"] != c.nic || m["hw_cdrom_bus"] != "sata" {
			t.Errorf("virtio=%v: disk %q, network %q, cdrom %q", c.virtio, m["hw_disk_bus"], m["hw_vif_model"], m["hw_cdrom_bus"])
		}
		for k, v := range windowsImageProps {
			if k == "hw_disk_bus" || k == "hw_vif_model" {
				continue // above
			}
			if m[k] != v {
				t.Errorf("specialized=%v: %s=%q, want %q", c.specialized, k, m[k], v)
			}
		}
		// Written out, not read from the map: Windows 11 Pro uses two sockets
		// at most, and without this cap Nova makes every vCPU a socket.
		if got := m["hw_cpu_max_sockets"]; got != "2" {
			t.Errorf("specialized=%v: hw_cpu_max_sockets=%q, want \"2\"", c.specialized, got)
		}
		if len(m) != before+1 {
			t.Errorf("specialized=%v: %d props, want %d", c.specialized, len(m), before+1)
		}
	}
	if _, ok := windowsImageProps[imageKindProp]; ok || len(windowsImageProps) != before {
		t.Error("finishedImageProps modified windowsImageProps")
	}
}

// A --name carrying the other kind's prefix is refused on both commands, so
// the prefix stays a true statement of the kind of an image osvm built.
func TestImageNameRefusesTheOtherKindsPrefix(t *testing.T) {
	if err := checkImageName(true, "garm-specialized-windows-x"); err != nil {
		t.Error(err)
	}
	if err := checkImageName(false, "garm-runner-windows-x"); err != nil {
		t.Error(err)
	}
	if err := checkImageName(false, "pick"); err != nil {
		t.Error(err)
	}
	for _, args := range [][]string{
		{"image", "build", "windows", "kvm", "--iso=w.iso", "--out=o.qcow2", "--dry-run", "--specialized", "--name=garm-runner-windows-x"},
		{"image", "build", "windows", "kvm", "--iso=w.iso", "--out=o.qcow2", "--dry-run", "--name=garm-specialized-windows-x"},
		{cloudArg, "image", "build", "windows", "--network=n", "--security-group=g", "--iso=w.iso", "--dry-run", "--specialized", "--name=garm-runner-windows-x"},
		{cloudArg, "image", "build", "windows", "--network=n", "--security-group=g", "--iso=w.iso", "--dry-run", "--name=garm-specialized-windows-x"},
	} {
		_, err := run(args...)
		if err == nil || !strings.Contains(err.Error(), "the prefix of a") {
			t.Errorf("%v: err = %v", args, err)
		}
	}
}

// --resume-builder reads the kind from the builder's metadata and puts it on
// the Nova snapshot, in its default name and as imageKindProp; a builder
// without that metadata, or a --name of the other kind, is not snapshotted.
func TestResumeReadsTheBuilderKind(t *testing.T) {
	resume := []string{cloudArg, "image", "build", "windows", "--network=n", "--security-group=g", "--iso=w.iso", "--resume-builder=s1"}
	for _, c := range []struct {
		meta, name string
		want       []string // in the createImage body; nil = refused
		err        string
	}{
		{`{"osvm_windows_image":"specialized"}`, "", []string{`"name":"garm-specialized-windows-`, `"osvm_windows_image":"specialized"`, `"hw_cpu_max_sockets":"2"`}, ""},
		{`{"osvm_windows_image":"generalized"}`, "", []string{`"name":"garm-runner-windows-`, `"osvm_windows_image":"generalized"`, `"hw_cpu_max_sockets":"2"`}, ""},
		{`{"osvm_windows_image":"specialized"}`, "pick", []string{`"name":"pick"`, `"osvm_windows_image":"specialized"`, `"hw_cpu_max_sockets":"2"`}, ""},
		{`{"osvm_windows_image":"specialized"}`, "garm-runner-windows-x", nil, "the prefix of a"},
		{`{"osvm_windows_image":"generalized"}`, "garm-specialized-windows-x", nil, "the prefix of a"},
		{"", "", nil, "not specialized or generalized"},
		{`{"osvm_windows_image":"other"}`, "", nil, "not specialized or generalized"},
	} {
		fastPolls(t)
		f := newFake(t)
		curT = t
		f.srvStatus = "SHUTOFF"
		f.console = "OSVM: " + buildMarker + "\n"
		f.srvMeta = c.meta
		args := resume
		if c.name != "" {
			args = append(append([]string{}, resume...), "--name="+c.name)
		}
		_, err := run(args...)
		var snap string
		for _, s := range f.created {
			if strings.Contains(s, "createImage") {
				snap = s
			}
		}
		if c.want == nil {
			if err == nil || !strings.Contains(err.Error(), c.err) || snap != "" {
				t.Errorf("meta=%s name=%q: err = %v, snapshot = %q", c.meta, c.name, err, snap)
			}
			continue
		}
		if err != nil {
			t.Errorf("meta=%s name=%q: %v", c.meta, c.name, err)
			continue
		}
		for _, w := range c.want {
			if !strings.Contains(snap, w) {
				t.Errorf("meta=%s name=%q: snapshot lacks %s: %q", c.meta, c.name, w, snap)
			}
		}
	}
}

// A builder whose metadata cannot be read is not snapshotted: the read error
// is returned, never taken for a kind.
func TestResumeRefusesAnUnreadBuilder(t *testing.T) {
	fastPolls(t)
	f := newFake(t)
	curT = t
	f.srvStatus = "SHUTOFF"
	f.console = "OSVM: " + buildMarker + "\n"
	f.srvMeta = `{"osvm_windows_image":"specialized"}`
	f.failNth["GET /compute/v2.1/servers/s1"] = 1
	_, err := run(cloudArg, "image", "build", "windows", "--network=n", "--security-group=g", "--iso=w.iso", "--resume-builder=s1")
	if err == nil || !strings.Contains(err.Error(), "builder s1:") {
		t.Fatalf("err = %v", err)
	}
	for _, s := range f.created {
		if strings.Contains(s, "createImage") {
			t.Fatalf("snapshot sent after an unread builder: %q", s)
		}
	}
}

// A builder this run created is deleted when its build fails, and the failure
// is returned; --keep-builder keeps it; a finished build deletes it once.
func TestFollowNewBuilderDeletesOnFailure(t *testing.T) {
	for _, c := range []struct {
		status string
		keep   bool
		fails  bool
		del    int
		say    string
	}{
		{"ERROR", false, true, 1, "builder deleted: s1"},
		{"ERROR", true, true, 0, "builder s1 kept (--keep-builder)"},
		{"SHUTOFF", false, false, 1, "builder deleted: s1"},
		// The delete itself fails: said, never reported as done.
		{"ERROR-undeletable", false, true, 1, "WARNING: builder s1 was NOT deleted"},
	} {
		fastPolls(t)
		f := newFake(t)
		curT = t
		f.srvStatus = c.status
		if c.status == "ERROR-undeletable" {
			f.srvStatus = "ERROR"
			f.failNth["DELETE /compute/v2.1/servers/s1"] = 1
		}
		f.console = "OSVM: " + buildMarker + "\n"
		cl, err := connect(t.Context(), "test")
		if err != nil {
			t.Fatal(err)
		}
		var b strings.Builder
		err = followNewBuilder(t.Context(), t.Context(), cl, "s1", winOpts{Name: "n", KeepBuilder: c.keep}, &b)
		if (err != nil) != c.fails {
			t.Errorf("%s keep=%v: err = %v\n%s", c.status, c.keep, err, b.String())
		}
		if n := f.callCount("DELETE /compute/v2.1/servers/s1"); n != c.del || !strings.Contains(b.String(), c.say) ||
			c.status == "ERROR-undeletable" && strings.Contains(b.String(), "builder deleted") {
			t.Errorf("%s keep=%v: %d deletes\n%s", c.status, c.keep, n, b.String())
		}
	}
}

func TestKVMDryRunNamesTheImageKind(t *testing.T) {
	for _, c := range []struct {
		args []string
		want string
	}{
		{nil, "would upload as: garm-runner-windows-"},
		{nil, "(osvm_windows_image=generalized)"},
		{[]string{"--specialized"}, "would upload as: garm-specialized-windows-"},
		{[]string{"--specialized"}, "(osvm_windows_image=specialized)"},
		{[]string{"--specialized", "--name=pick"}, "would upload as: pick (osvm_windows_image=specialized)"},
		{[]string{"--specialized"}, "its VMs get: hw_disk_bus=sata hw_vif_model=e1000e\n"},
		{[]string{"--virtio-iso=v.iso"}, "its VMs get: hw_disk_bus=sata hw_vif_model=e1000e\n"},
		{[]string{"--specialized", "--virtio-iso=v.iso"}, "its VMs get: hw_disk_bus=virtio hw_vif_model=virtio\n"},
	} {
		args := append([]string{"--cloud=test", "image", "build", "windows", "kvm", "--iso=w.iso", "--out=o.qcow2", "--dry-run", "--upload"}, c.args...)
		out, err := run(args...)
		if err != nil {
			t.Fatalf("%v: %v", c.args, err)
		}
		if !strings.Contains(out, c.want) {
			t.Errorf("%v: dry run lacks %q:\n%s", c.args, c.want, out)
		}
	}
	out, err := run("image", "build", "windows", "kvm", "--iso=w.iso", "--out=o.qcow2", "--dry-run")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "would upload") {
		t.Errorf("a dry run without --upload announces an upload:\n%s", out)
	}
}
