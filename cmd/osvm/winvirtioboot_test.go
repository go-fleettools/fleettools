package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func virtioKVM() kvmOpts {
	o := goodKVM()
	o.Specialized, o.VirtioISO = true, "v.iso"
	return o
}

func TestVirtioBootNeedsBothFlags(t *testing.T) {
	for _, c := range []struct {
		specialized bool
		iso         string
		want        bool
	}{{false, "", false}, {true, "", false}, {false, "v.iso", false}, {true, "v.iso", true}} {
		o := kvmOpts{Specialized: c.specialized, VirtioISO: c.iso}
		if got := o.virtioBoot(); got != c.want {
			t.Errorf("specialized=%v iso=%q: %v, want %v", c.specialized, c.iso, got, c.want)
		}
	}
}

func TestInstallCarriesTheVirtioProbe(t *testing.T) {
	o := virtioKVM()
	got := strings.Join(qemuArgs(o, dryRunPaths(o)), " ")
	if !strings.Contains(got, "id=probe,format=qcow2,file=PROBE.qcow2 -device virtio-blk-pci,drive=probe,bus=rp1") {
		t.Errorf("no virtio disk for Windows to bind its driver to:\n%s", got)
	}
	if strings.Count(got, "ide-hd,") != 1 || !strings.Contains(got, "ide-hd,drive=root,bus=ahci.0,bootindex=1") {
		t.Errorf("the install disk is not the one SATA disk:\n%s", got)
	}
	o.Specialized = false
	if got := strings.Join(qemuArgs(o, dryRunPaths(o)), " "); strings.Contains(got, "virtio-blk") {
		t.Errorf("a generalized build got the virtio disk:\n%s", got)
	}
}

func TestVirtioBootArgs(t *testing.T) {
	o := virtioKVM()
	p := dryRunPaths(o)
	p.netdump = "NET.pcap"
	got := strings.Join(virtioBootArgs(o, p), " ")
	for _, want := range []string{
		"virtio-blk-pci,drive=root,bus=rp1,bootindex=1",
		"virtio-net-pci,netdev=n0,bus=rp2",
		"filter-dump,id=d0,netdev=n0,file=NET.pcap",
		// the guest must not reach the metadata service of the build machine
		"user,id=n0,restrict=on",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in:\n%s", want, got)
		}
	}
	for _, not := range []string{"ahci", "ide-", "e1000e", "cdrom", "probe"} {
		if strings.Contains(got, not) {
			t.Errorf("%q in a boot that is to prove virtio:\n%s", not, got)
		}
	}
}

func TestVirtioDryRunPrintsBothBoots(t *testing.T) {
	out, err := run("image", "build", "windows", "kvm", "--specialized", "--iso=w.iso", "--out=o.qcow2", "--dry-run", "--virtio-iso=v.iso")
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(out, "\nqemu-system-x86_64 "); n != 2 || !strings.Contains(out, "file=OVERLAY.qcow2") {
		t.Errorf("%d QEMU command lines, want the install and the virtio boot", n)
	}
}

// fakeBoot stands in for a QEMU that stays up: it writes console and network
// where the command line says, then sleeps, or exits with code if it is >= 0.
func fakeBoot(t *testing.T, console, network, end string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell stand-in for qemu")
	}
	p := filepath.Join(t.TempDir(), "qemu")
	body := `#!/bin/sh
while [ $# -gt 0 ]; do
  case "$1" in
    file:*) printf '%s' "$BOOT_CONSOLE" >> "${1#file:}";;
    filter-dump,*) printf '%s' "$BOOT_NET" >> "${1##*file=}";;
  esac
  shift
done
` + end + "\n"
	if err := os.WriteFile(p, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BOOT_CONSOLE", console)
	t.Setenv("BOOT_NET", network)
	return p
}

func TestCheckVirtioBoot(t *testing.T) {
	defer func(tick, limit time.Duration) { tickEvery, virtioBootLimit = tick, limit }(tickEvery, virtioBootLimit)
	tickEvery = 5 * time.Millisecond
	const up = "2027 INFO cloudbaseinit.init [-] Cloudbase-Init version: 1.1.8\n"
	for name, c := range map[string]struct {
		console, network, end string
		limit                 time.Duration
		want                  []string // nil = success
	}{
		"disk and network": {up, "..MSFT 5.0..", "exec sleep 60", 30 * time.Second, nil},
		"never boots":      {"", "", "exec sleep 60", 500 * time.Millisecond, []string{"no image taken", "cloudbase-init started: false, network used: false", "deadline"}},
		"no network":       {up, "..PXEClient..", "exec sleep 60", time.Second, []string{"no image taken", "network used: false", "deadline"}},
		"network only":     {"", "..MSFT 5.0..", "exec sleep 60", time.Second, []string{"cloudbase-init started: false", "deadline"}},
		"powers off":       {"", "", "exit 0", 30 * time.Second, []string{"no image taken", "the guest powered off"}},
		"qemu fails":       {"", "", "exit 3", 30 * time.Second, []string{"no image taken", "exit status 3"}},
	} {
		t.Run(name, func(t *testing.T) {
			virtioBootLimit = c.limit
			o := virtioKVM()
			o.Qemu = fakeBoot(t, c.console, c.network, c.end)
			dir := t.TempDir()
			log := filepath.Join(dir, "qemu-img.log")
			o.QemuImg = filepath.Join(t.TempDir(), "qemu-img")
			if err := os.WriteFile(o.QemuImg, []byte("#!/bin/sh\necho \"$@\" > '"+log+"'\nfor a; do :; done\n: > \"$a\"\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			root := filepath.Join(dir, "root.qcow2")
			if err := os.WriteFile(root, []byte("the build"), 0o600); err != nil {
				t.Fatal(err)
			}
			var w bytes.Buffer
			err := checkVirtioBoot(context.Background(), o, kvmPaths{root: root, code: "CODE.fd"}, []byte("blank"), &w)
			if c.want == nil && err != nil {
				t.Fatalf("%v\n%s", err, w.String())
			}
			for _, want := range c.want {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("err = %v, want %q", err, want)
				}
			}
			overlay := filepath.Join(dir, "virtio-boot.qcow2")
			if b, _ := os.ReadFile(log); strings.TrimSpace(string(b)) != "create -f qcow2 -b root.qcow2 -F qcow2 "+overlay {
				t.Errorf("qemu-img %s", b)
			}
			if _, err := os.Stat(overlay); !os.IsNotExist(err) {
				t.Errorf("the overlay is still there: %v", err)
			}
			if b, _ := os.ReadFile(root); string(b) != "the build" {
				t.Errorf("the finished disk changed: %q", b)
			}
			if b, _ := os.ReadFile(filepath.Join(dir, "virtio-vars.fd")); string(b) != "blank" {
				t.Errorf("firmware state %q, want the blank one", b)
			}
		})
	}
}

func TestDumpHasIsBounded(t *testing.T) {
	p := filepath.Join(t.TempDir(), "net.pcap")
	if _, err := dumpHas(p, windowsDHCP); err == nil {
		t.Error("a missing dump read as an answer")
	}
	if err := os.WriteFile(p, []byte(windowsDHCP), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(p, maxDumpBytes); err != nil {
		t.Fatal(err)
	}
	if ok, err := dumpHas(p, windowsDHCP); !ok || err != nil {
		t.Errorf("at the bound: %v, %v", ok, err)
	}
	if err := os.Truncate(p, maxDumpBytes+1); err != nil {
		t.Fatal(err)
	}
	if _, err := dumpHas(p, windowsDHCP); err == nil || !strings.Contains(err.Error(), "more than 16 MiB") {
		t.Errorf("over the bound: %v", err)
	}
}
