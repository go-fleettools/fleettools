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
		specialized bool
		want        string
	}{{false, "generalized"}, {true, "specialized"}} {
		m := finishedImageProps(c.specialized)
		if m[imageKindProp] != c.want {
			t.Errorf("specialized=%v: %s=%q, want %q", c.specialized, imageKindProp, m[imageKindProp], c.want)
		}
		for k, v := range windowsImageProps {
			if m[k] != v {
				t.Errorf("specialized=%v: %s=%q, want %q", c.specialized, k, m[k], v)
			}
		}
		if len(m) != before+1 {
			t.Errorf("specialized=%v: %d props, want %d", c.specialized, len(m), before+1)
		}
	}
	if _, ok := windowsImageProps[imageKindProp]; ok || len(windowsImageProps) != before {
		t.Error("finishedImageProps modified windowsImageProps")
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
	} {
		args := append([]string{"--cloud=test", "image-build-windows-kvm", "--iso=w.iso", "--out=o.qcow2", "--dry-run", "--upload"}, c.args...)
		out, err := run(args...)
		if err != nil {
			t.Fatalf("%v: %v", c.args, err)
		}
		if !strings.Contains(out, c.want) {
			t.Errorf("%v: dry run lacks %q:\n%s", c.args, c.want, out)
		}
	}
	out, err := run("image-build-windows-kvm", "--iso=w.iso", "--out=o.qcow2", "--dry-run")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "would upload") {
		t.Errorf("a dry run without --upload announces an upload:\n%s", out)
	}
}
