package main

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestMonitorArgs(t *testing.T) {
	if got := monitorArgs(kvmPaths{}); !slices.Equal(got, []string{"-monitor", "none"}) {
		t.Errorf("no socket: %q", got)
	}
	if got := monitorArgs(kvmPaths{monitor: "/m.sock"}); !slices.Equal(got, []string{"-monitor", "unix:/m.sock,server,nowait"}) {
		t.Errorf("socket: %q", got)
	}
}

// TestVirtioBuild runs the whole build with stand-ins for 7z, qemu-img and
// QEMU: an image comes out only when the finished disk ran on virtio.
func TestVirtioBuild(t *testing.T) {
	defer func(tick time.Duration) { tickEvery = tick }(tickEvery)
	tickEvery = 5 * time.Millisecond
	const create = "create -f qcow2 "
	for name, c := range map[string]struct {
		virtioISO string
		failOn    string // qemu-img fails when its arguments hold this
		boot      string // how the trial boot ends
		want      string // "" = success
		convert   bool   // the image is written
		boots     int    // QEMU runs
	}{
		"runs on virtio":      {"v.iso", "-", "exec sleep 60", "", true, 2},
		"no probe disk":       {"v.iso", "probe.qcow2", "exec sleep 60", "qemu-img create (virtio probe): exit status 1: no space", false, 0},
		"no boot from virtio": {"v.iso", "-", "exit 3", "the finished disk does not run on virtio, no image taken", false, 2},
		"no virtio wanted":    {"", "probe.qcow2", "exit 3", "", true, 1},
	} {
		t.Run(name, func(t *testing.T) {
			wim := fakeWIM(`<WIM><IMAGE INDEX="1"><NAME>Windows 11 Pro</NAME></IMAGE></WIM>`, 0)
			sevenZip := fakeSevenZip(t, wim, false) // skips where there is no shell
			d := t.TempDir()
			at := func(n string) string { return filepath.Join(d, n) }
			write := func(n, body string) {
				t.Helper()
				if err := os.WriteFile(at(n), []byte(body), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			write("code.fd", "x")
			write("vars.fd", "x")
			write("qemu-img", `#!/bin/sh
echo "$*" >> '`+at("img.log")+`'
case "$*" in *"$IMG_FAIL_ON"*) [ "$IMG_FAIL_ON" = - ] || { echo no space; exit 1; };; esac
if [ "$1" = convert ]; then for a; do :; done; echo image > "$a"; fi
`)
			// the trial boot is the one with a network dump
			write("qemu", `#!/bin/sh
echo run >> '`+at("qemu.log")+`'
for a; do case "$a" in
  file:*) console=${a#file:};;
  filter-dump,*) dump=${a##*file=};;
esac; done
if [ -z "$dump" ]; then printf '%s' "$INSTALL_CONSOLE" >> "$console"; exit 0; fi
echo 'INFO Cloudbase-Init version: 1.1.8' >> "$console"
printf '..MSFT 5.0..' >> "$dump"
`+c.boot+"\n")
			t.Setenv("IMG_FAIL_ON", c.failOn)
			t.Setenv("INSTALL_CONSOLE", "OSVM: "+buildMarker+"\n")
			o := kvmOpts{
				ISO: "w.iso", VirtioISO: c.virtioISO, Out: at("o.qcow2"), Edition: "Windows 11 Pro", Specialized: true,
				NoKVM: true, Timeout: time.Minute, OVMFCode: at("code.fd"), OVMFVars: at("vars.fd"), WorkDir: d,
				SevenZip: sevenZip, QemuImg: at("qemu-img"), Qemu: at("qemu"), CPUs: 1, MemoryMB: 4096, DiskGB: 40,
			}
			var w bytes.Buffer
			err := imageBuildWindowsKVM(t.Context(), "", o, &w)
			if c.want == "" && err != nil {
				t.Fatalf("%v\n%s", err, w.String())
			}
			if c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
				t.Errorf("err = %v, want %q", err, c.want)
			}
			if _, err := os.Stat(o.Out); (err == nil) != c.convert {
				t.Errorf("image written: %v, want %v", err == nil, c.convert)
			}
			img, _ := os.ReadFile(at("img.log"))
			if !strings.Contains(string(img), create) || strings.Contains(string(img), "convert ") != c.convert {
				t.Errorf("qemu-img ran:\n%s", img)
			}
			if probe := strings.Contains(string(img), "probe.qcow2 64M"); probe != (c.virtioISO != "") {
				t.Errorf("probe disk made: %v\n%s", probe, img)
			}
			runs, _ := os.ReadFile(at("qemu.log"))
			if n := strings.Count(string(runs), "run\n"); n != c.boots {
				t.Errorf("QEMU ran %d times, want %d", n, c.boots)
			}
		})
	}
}
