package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Windows boots from a disk only when a driver is already registered for that
// disk's controller; having virtio-win in the driver store is not enough
// (https://www.veeam.com/kb4970). So a build that wants a virtio image
//   - attaches a small virtio disk during the install, for Windows to bind
//     viostor to, and
//   - boots a throwaway overlay of the finished disk with nothing but virtio,
//     and takes an image only when that boot reached cloudbase-init and the
//     network.

// virtioBoot tells whether the finished image is to run on virtio. Only the
// specialized image is: its first boot is an ordinary boot that can be tried
// here, while a generalized one would run its one-time setup.
func (o kvmOpts) virtioBoot() bool { return o.Specialized && o.VirtioISO != "" }

const (
	// cloudbaseStarted is logged on COM1 by cloudbase-init as it starts
	// (cloudbaseinit/init.py): Windows is up, services included.
	cloudbaseStarted = "Cloudbase-Init version: "
	// windowsDHCP is the vendor class of Windows' own DHCP client. The firmware
	// has a virtio network driver too, but names itself PXEClient.
	windowsDHCP = "MSFT 5.0"
	// maxDumpBytes bounds the network dump, which is read again on every tick.
	maxDumpBytes = 16 << 20
)

// virtioBootLimit bounds the trial boot; tests shorten it. A boot in the cloud
// took up to about ten minutes to reach cloudbase-init, on SATA.
var virtioBootLimit = 30 * time.Minute

// probeArgs attach the small virtio disk of the install. It sits behind a PCIe
// root port, as libvirt places devices on q35: there a virtio device has its
// modern PCI id, the one the cloud will show. Windows Setup is not expected to
// have a driver for it; if it did and took it for DiskID 0, the install would
// fail on its size.
func probeArgs(p kvmPaths) []string {
	return []string{
		"-device", "pcie-root-port,id=rp1,chassis=1,slot=1",
		"-drive", "if=none,id=probe,format=qcow2,file=" + optPath(p.probe),
		"-device", "virtio-blk-pci,drive=probe,bus=rp1",
	}
}

// virtioBootArgs is the QEMU command line of the trial boot: virtio disk and
// network, no CD. restrict=on is a security boundary: cloudbase-init runs in
// this boot and asks 169.254.169.254 for its metadata, and without it QEMU
// would pass that on to the metadata service of the machine that builds the
// image, whose user-data the guest would then run. DHCP still answers.
func virtioBootArgs(o kvmOpts, p kvmPaths) []string {
	a := append(machineArgs(o, p),
		"-device", "pcie-root-port,id=rp1,chassis=1,slot=1",
		"-device", "pcie-root-port,id=rp2,chassis=2,slot=2",
		"-drive", "if=none,id=root,format=qcow2,file="+optPath(p.root),
		"-device", "virtio-blk-pci,drive=root,bus=rp1,bootindex=1",
	)
	a = append(a, monitorArgs(p)...)
	return append(a,
		"-netdev", "user,id=n0,restrict=on", "-device", "virtio-net-pci,netdev=n0,bus=rp2",
		"-object", "filter-dump,id=d0,netdev=n0,file="+optPath(p.netdump),
		"-rtc", "base=utc")
}

// printVirtioBoot is the dry run of the trial boot, if this build has one.
func printVirtioBoot(o kvmOpts, w io.Writer) {
	if !o.virtioBoot() {
		return
	}
	p := dryRunPaths(o)
	p.root, p.netdump = "OVERLAY.qcow2", "NET.pcap"
	fmt.Fprintln(w, o.Qemu, strings.Join(virtioBootArgs(o, p), " "))
}

// checkVirtioBoot boots an overlay of built.root on virtio with a blank
// firmware state (vars), and returns nil once Windows has started
// cloudbase-init and asked for an address. The overlay is thrown away:
// built.root is only read.
func checkVirtioBoot(ctx context.Context, o kvmOpts, built kvmPaths, vars []byte, w io.Writer) error {
	dir := filepath.Dir(built.root)
	p := kvmPaths{
		root: filepath.Join(dir, "virtio-boot.qcow2"), vars: filepath.Join(dir, "virtio-vars.fd"),
		console: filepath.Join(dir, "virtio-console.log"), netdump: filepath.Join(dir, "virtio-net.pcap"),
		code: built.code, monitor: built.monitor, screens: built.screens,
	}
	// a backing file name is relative to the overlay, which is next to it
	if out, err := exec.CommandContext(ctx, o.QemuImg, "create", "-f", "qcow2", "-b", filepath.Base(built.root), "-F", "qcow2", p.root).CombinedOutput(); err != nil {
		return fmt.Errorf("qemu-img create (virtio boot): %v: %s", err, out)
	}
	defer os.Remove(p.root)
	if err := os.WriteFile(p.vars, vars, 0o600); err != nil {
		return err
	}
	for _, f := range []string{p.console, p.netdump} {
		if err := os.WriteFile(f, nil, 0o600); err != nil {
			return err
		}
	}
	fmt.Fprintln(w, "virtio: booting a copy of the finished disk on virtio disk and network")
	if err := watchVirtioBoot(ctx, o, p, w); err != nil {
		printConsoleEnd(p.console, w)
		return fmt.Errorf("the finished disk does not run on virtio, no image taken: %w", err)
	}
	return nil
}

// consoleEndLines is how much of its console a failed trial boot leaves in the
// log: the files of the build are removed with it.
const consoleEndLines = 20

// printConsoleEnd prints the last lines of a guest console. One that cannot be
// read prints nothing: the error of the boot is what gets reported.
func printConsoleEnd(path string, w io.Writer) {
	out, _ := readConsole(path)
	lines := strings.FieldsFunc(out, func(r rune) bool { return r == '\n' || r == '\r' })
	for _, line := range lines[max(0, len(lines)-consoleEndLines):] {
		fmt.Fprintln(w, "virtio: console:", guestText(line))
	}
}

func watchVirtioBoot(ctx context.Context, o kvmOpts, p kvmPaths, w io.Writer) error {
	if !o.NoKVM { // emulated, only --timeout is long enough
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, virtioBootLimit)
		defer cancel()
	}
	cmd := exec.Command(o.Qemu, virtioBootArgs(o, p)...)
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("qemu: %w", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	stop := func() {
		_ = cmd.Process.Kill()
		<-done
	}
	start := time.Now()
	var disk, network bool
	look := func() error {
		out, err := readConsole(p.console)
		if err != nil {
			return err
		}
		if !disk && bytes.Contains([]byte(out), []byte(cloudbaseStarted)) {
			disk = true
			fmt.Fprintf(w, "virtio: Windows started cloudbase-init from the virtio disk after %s\n", time.Since(start).Round(time.Second))
		}
		asked, err := dumpHas(p.netdump, windowsDHCP)
		if err != nil {
			return err
		}
		if asked && !network {
			network = true
			fmt.Fprintf(w, "virtio: Windows asked for an address on the virtio network after %s\n", time.Since(start).Round(time.Second))
		}
		return nil
	}
	for {
		select {
		case err := <-done:
			if err == nil {
				err = errors.New("the guest powered off")
			}
			return fmt.Errorf("qemu ended before the check was done (cloudbase-init started: %t, network used: %t): %w", disk, network, err)
		case <-ctx.Done():
			snapshot(p, 994, w)
			stop()
			return fmt.Errorf("after %s, cloudbase-init started: %t, network used: %t: %w", time.Since(start).Round(time.Second), disk, network, ctx.Err())
		case <-time.After(tickEvery):
			if err := look(); err != nil {
				stop()
				return err
			}
			if disk && network {
				stop()
				return nil
			}
		}
	}
}

// dumpHas tells whether the network dump holds text, or fails once the dump is
// over maxDumpBytes.
func dumpHas(path, text string) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, fmt.Errorf("network dump: %w", err)
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxDumpBytes+1))
	if err != nil {
		return false, fmt.Errorf("network dump: %w", err)
	}
	if len(b) > maxDumpBytes {
		return false, fmt.Errorf("the guest sent more than %d MiB on a network that leads nowhere", maxDumpBytes>>20)
	}
	return bytes.Contains(b, []byte(text)), nil
}
