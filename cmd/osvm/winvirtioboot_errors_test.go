package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestCheckVirtioBootReportsWhatBroke: every step that fails ends the check
// with its own error, and never with a disk reported as working.
func TestCheckVirtioBootReportsWhatBroke(t *testing.T) {
	defer func(tick, limit time.Duration) { tickEvery, virtioBootLimit = tick, limit }(tickEvery, virtioBootLimit)
	tickEvery, virtioBootLimit = 5*time.Millisecond, 20*time.Second
	const (
		up    = cloudbaseStarted + "1.1.8\n"
		stays = "exec sleep 60"
		boot  = "does not run on virtio"
	)
	for name, c := range map[string]struct {
		img, console, network, end string
		folder                     string // a directory where this file is to go
		noQemu, booted             bool
		want                       string
	}{
		"overlay":          {img: "echo no space; exit 1", console: up, network: windowsDHCP, end: stays, want: "qemu-img create (virtio boot): exit status 1: no space"},
		"firmware state":   {console: up, network: windowsDHCP, end: stays, folder: "virtio-vars.fd", want: "virtio-vars.fd"},
		"console file":     {console: up, network: windowsDHCP, end: stays, folder: "virtio-console.log", want: "virtio-console.log"},
		"network file":     {console: up, network: windowsDHCP, end: stays, folder: "virtio-net.pcap", want: "virtio-net.pcap"},
		"qemu missing":     {noQemu: true, booted: true, want: "no such file"},
		"console too long": {end: `dd if=/dev/zero bs=1024 count=1025 >> "$BOOT_DIR/virtio-console.log" 2>/dev/null; ` + stays, booted: true, want: "more than 1024 KiB"},
		"network too long": {end: `dd if=/dev/zero bs=1024 count=16385 >> "$BOOT_DIR/virtio-net.pcap" 2>/dev/null; ` + stays, booted: true, want: "more than 16 MiB"},
		"console gone":     {end: `rm "$BOOT_DIR/virtio-console.log"; ` + stays, booted: true, want: "guest console: "},
		"network gone":     {end: `rm "$BOOT_DIR/virtio-net.pcap"; ` + stays, booted: true, want: "network dump: "},
	} {
		t.Run(name, func(t *testing.T) {
			dir, bin := t.TempDir(), t.TempDir()
			t.Setenv("BOOT_DIR", dir)
			o := virtioKVM()
			o.Qemu = fakeBoot(t, c.console, c.network, c.end)
			if c.noQemu {
				o.Qemu = filepath.Join(bin, "no-qemu")
			}
			o.QemuImg = filepath.Join(bin, "qemu-img")
			if err := os.WriteFile(o.QemuImg, []byte("#!/bin/sh\n"+c.img+"\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			if c.folder != "" {
				if err := os.Mkdir(filepath.Join(dir, c.folder), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			var w bytes.Buffer
			err := checkVirtioBoot(context.Background(), o, kvmPaths{root: filepath.Join(dir, "root.qcow2"), code: "CODE.fd"}, []byte("blank"), &w)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q\n%s", err, c.want, w.String())
			}
			// a failure before the boot says nothing about the disk
			if got := strings.Contains(err.Error(), boot); got != c.booted {
				t.Errorf("blames the disk: %v, want %v: %v", got, c.booted, err)
			}
			if c.booted && !c.noQemu {
				qemuIsGone(t, dir)
			}
		})
	}
}

func TestDumpHasReportsAFailedRead(t *testing.T) {
	// a directory opens, and cannot be read
	if _, err := dumpHas(t.TempDir(), windowsDHCP); err == nil || !strings.Contains(err.Error(), "network dump: ") {
		t.Errorf("err = %v, want a failed read", err)
	}
	// a missing dump is reported as missing, not as a read that failed
	if _, err := dumpHas(filepath.Join(t.TempDir(), "gone"), windowsDHCP); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("err = %v, want %v", err, os.ErrNotExist)
	}
}
