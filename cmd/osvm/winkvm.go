package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

// kvmOpts drive image-build-windows-kvm: Windows is installed unattended by a
// QEMU process on THIS machine (a Linux CI runner with /dev/kvm), so the whole
// build sees every disk the way the firmware expects, and only the finished
// disk goes to Glance.
type kvmOpts struct {
	Name, ISO, ISOSHA, VirtioISO, SevenZip, WorkDir, Out string
	ScreenDir                                            string
	Qemu, QemuImg, OVMFCode, OVMFVars, Edition           string
	CPUs, MemoryMB, DiskGB                               int
	Timeout                                              time.Duration
	Upload, DryRun, NoKVM, Specialized                   bool
	script                                               string // the specialized script, composed before any branch
}

func (o kvmOpts) validate() error {
	switch {
	case o.ISO == "":
		return errNoISO
	case o.Out == "":
		return errors.New("--out is required: the qcow2 the build leaves")
	case o.Edition == "":
		return errors.New("--edition must not be empty")
	case o.CPUs < 1 || o.MemoryMB < 4096 || o.DiskGB < 40:
		return errors.New("--cpus must be at least 1, --memory-mb at least 4096 and --disk-gb at least 40")
	case o.Timeout <= 0:
		return errors.New("--timeout must be positive")
	}
	return nil
}

// ovmfCodeCandidates and ovmfVarsCandidates are where distributions ship the
// 4 MiB OVMF build (Debian and Ubuntu, Fedora).
var (
	ovmfCodeCandidates = []string{"/usr/share/OVMF/OVMF_CODE_4M.fd", "/usr/share/OVMF/OVMF_CODE.fd", "/usr/share/edk2/ovmf/OVMF_CODE.fd", "/usr/share/qemu/OVMF_CODE.fd"}
	ovmfVarsCandidates = []string{"/usr/share/OVMF/OVMF_VARS_4M.fd", "/usr/share/OVMF/OVMF_VARS.fd", "/usr/share/edk2/ovmf/OVMF_VARS.fd", "/usr/share/qemu/OVMF_VARS.fd"}
)

func firstExisting(given string, candidates []string) (string, error) {
	if given != "" {
		if _, err := os.Stat(given); err != nil {
			return "", err
		}
		return given, nil
	}
	for _, c := range candidates {
		if _, err := os.Stat(c); err == nil {
			return c, nil
		}
	}
	return "", fmt.Errorf("none of %s exists: install ovmf or pass the path", strings.Join(candidates, ", "))
}

func imageBuildWindowsKVMCmd(cloud *string) *cobra.Command {
	o := kvmOpts{}
	c := &cobra.Command{
		Use:   "kvm",
		Short: "install Windows unattended under QEMU/KVM on this machine, install the CI tools and cloudbase-init, sysprep, leave a qcow2 (and upload it to Glance with --upload)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if o.Name == "" {
				o.Name = defaultWindowsImageName(o.Specialized, now())
			}
			if err := checkImageName(o.Specialized, o.Name); err != nil {
				return err
			}
			if err := o.validate(); err != nil {
				return err
			}
			if err := o.composeScript(); err != nil {
				return err
			}
			if o.Upload && *cloud == "" && !o.DryRun {
				return errors.New("--upload needs --cloud")
			}
			return imageBuildWindowsKVM(cmd.Context(), *cloud, o, cmd.OutOrStdout())
		},
	}
	f := c.Flags()
	f.StringVar(&o.Name, "name", "", "name of the Glance image with --upload (default garm-runner-windows-<UTC date-time>, garm-specialized-windows-<UTC date-time> with --specialized)")
	f.StringVar(&o.ISO, "iso", "", "local Windows 11 x64 installer ISO (a licence you hold; the system stays unactivated)")
	f.StringVar(&o.ISOSHA, "iso-sha256", "", "expected SHA-256 of --iso (refuse to build from a different file)")
	f.StringVar(&o.VirtioISO, "virtio-iso", "", "virtio-win driver ISO attached as a CD; its Windows 11 amd64 drivers are staged in the driver store (optional). With --specialized the finished disk must then boot on a virtio disk and network before an image is taken, and --upload marks the image to run on them")
	f.StringVar(&o.SevenZip, "seven-zip", "7zz", "7-Zip binary that reads the ISO's UDF file system")
	f.StringVar(&o.WorkDir, "work-dir", "", "directory for the boot disk, the root disk and the console log (default <user config dir>/osvm/windows-build)")
	f.StringVar(&o.ScreenDir, "screenshot-dir", "", "directory that receives a PNG of the guest display every 5 minutes and when the build ends (to see where an install hangs)")
	f.StringVar(&o.Out, "out", "", "path of the finished qcow2 (required; must not exist)")
	f.StringVar(&o.Qemu, "qemu", "qemu-system-x86_64", "QEMU system emulator")
	f.StringVar(&o.QemuImg, "qemu-img", "qemu-img", "qemu-img binary")
	f.StringVar(&o.OVMFCode, "ovmf-code", "", "OVMF_CODE firmware (default: the first one found in the usual places)")
	f.StringVar(&o.OVMFVars, "ovmf-vars", "", "OVMF_VARS template (default: the first one found in the usual places)")
	f.StringVar(&o.Edition, "edition", "Windows 11 Pro", "install.wim image name to install")
	f.IntVar(&o.CPUs, "cpus", 4, "guest vCPUs")
	f.IntVar(&o.MemoryMB, "memory-mb", 6144, "guest RAM in MiB")
	f.IntVar(&o.DiskGB, "disk-gb", 64, "virtual size of the Windows disk in GB")
	f.DurationVar(&o.Timeout, "timeout", 3*time.Hour, "bound on the whole build")
	f.BoolVar(&o.Upload, "upload", false, "upload the finished qcow2 to Glance as --name (needs --cloud)")
	f.BoolVar(&o.NoKVM, "no-kvm", false, "emulate without /dev/kvm (hours slower: for a test of the plumbing only)")
	f.BoolVar(&o.DryRun, "dry-run", false, "print the QEMU command line and the answer file (password masked), run nothing")
	f.BoolVar(&o.Specialized, "specialized", false, specializedHelp)
	return c
}

// kvmPaths are the files one build uses.
type kvmPaths struct {
	root, answer, vars, code, console, iso, virtio, monitor, screens string
	probe, netdump                                                   string // see winvirtioboot.go
}

// monitorCommand sends one command to the QEMU monitor on sock and gives QEMU
// settle to run it before the connection closes.
func monitorCommand(sock, line string, settle time.Duration) error {
	c, err := net.DialTimeout("unix", sock, 5*time.Second)
	if err != nil {
		return err
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(15 * time.Second))
	if _, err := fmt.Fprintf(c, "%s\n", line); err != nil {
		return err
	}
	buf := make([]byte, 4096)
	// QEMU's monitor always sends its banner on connect: nothing read means it
	// hung up (EOF) or stayed silent (deadline) without taking the command.
	if n, err := c.Read(buf); n == 0 && err != nil {
		return fmt.Errorf("the monitor at %s sent no banner and did not take %q: %w", sock, line, err)
	}
	time.Sleep(settle)
	return nil
}

// screenshot asks the QEMU monitor on sock for a PNG of the guest display.
func screenshot(sock, file string) error {
	return monitorCommand(sock, "screendump "+file+" -f png", 2*time.Second)
}

// pressAnyKey answers "Press any key to boot from CD or DVD...": the Windows
// ISO's UEFI boot image (efisys.bin) waits for a key for five seconds and then
// gives up, and nothing is at the keyboard. Enter is sent every few seconds
// for keyFor, longer than firmware start-up plus that prompt; once Windows is
// installed the disk boots first and the CD is never asked. (The alternative,
// remastering the 5 GB ISO with efisys_noprompt.bin, costs a full copy of it.)
func pressAnyKey(ctx context.Context, sock string, keyFor time.Duration) {
	end := time.Now().Add(keyFor)
	for time.Now().Before(end) {
		_ = monitorCommand(sock, "sendkey ret", 300*time.Millisecond)
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
	}
}

// stallTicks is how many 10 s ticks the Windows disk may go without a write
// before the build fails, while the guest has not said anything yet: run
// 45969309942 sat 100 minutes in the UEFI shell with a 92 MiB disk. A write is a
// change of the qcow2 file's size OR modification time: Setup's "Installing %"
// phase can write into clusters that are already allocated, so the size alone
// stands still while the guest works (it froze at 18144 MiB for 18.5 minutes
// before the first line of green run 49144716154, and run 51578709031 was still
// showing "Installing 42%" 25 minutes after it froze at 18163 MiB). POSIX
// write() marks the modification time for update, and the drive's
// cache=writeback (qemuArgs) hands guest writes to the host file as they are
// made.
const stallTicks = 150

// Console silence bounds, in 10 s ticks. Run 46031301930 sat 40 minutes at a
// black desktop with not one "OSVM:" line while the disk grew a few MiB, so the
// disk-size stall never fired. The answer file writes "OSVM: specialize pass"
// (long before the desktop) and the first-logon command "OSVM: firstlogon ...":
// once any line is there, the script must say "provision start" within
// provisionTicks (60 min: run 46121232483 was still working 25 min after
// specialize; the build's --timeout, 300m in the workflow, stays the outer bound);
// with no line at all the guest has no working console by
// noConsoleTicks (150 min: green run 49144716154 said its first line about 60
// minutes after the start; run 51578709031 had said none after 80 minutes and
// was still installing).
const (
	provisionTicks = 360
	noConsoleTicks = 900
	provisionLine  = "provision start"
	logonLine      = "OSVM: firstlogon "
	// quietTicks (20 min): once the first logon has begun, a console that
	// gets no NEW line for this long fails the build with the last line. Run
	// 46151100380 printed "provisioning script returned" at 15:02 and then
	// nothing for 28 minutes until the 100 min job bound; "provision start"
	// never came, and the 60 min bound above counts from the first line.
	// Between "specialize pass" and "firstlogon pass" nothing of ours runs, so
	// silence there is Windows at work (device setup, a reboot, OOBE): 7 to 24
	// minutes in the runs that got through, and run 52012320272 was killed at 20
	// with OOBE on its screen and the disk still growing. That stretch is
	// bounded by provisionTicks alone.
	quietTicks = 120
	// rebootLine is the last line of a specialized build before its one reboot,
	// and rebootTicks (120 min) replaces quietTicks while it is still the last
	// line: nothing of ours runs until Windows has shut down and booted again.
	// Run 52040129693 was killed there after 20 minutes, "Restarting" on its
	// screen; green run 49144716154 went 85 minutes between its last line and
	// its power-off (the end of sysprep and the shutdown) and then succeeded.
	rebootLine  = "rebooting once to verify the placeholders"
	rebootTicks = 720
	// rebootRetryPrefix begins the line that follows a refused reboot request:
	// the next request may be granted, and is then as silent as the first.
	rebootRetryPrefix = "shutdown /r exited "
)

// diskStalled reports whether the Windows disk has not been written for
// stallTicks (lastTick = tick of the last write diskWatch saw). It guards the Setup copy only: once the guest has said anything
// (firstLine != 0) specialize, OOBE and first logon write little, and
// consoleSilence, then guestQuiet, watch the console instead (run 46237295757
// was killed here at 08:38, 18 min into specialize).
func diskStalled(ticks, lastTick, firstLine int) bool {
	return firstLine == 0 && ticks-lastTick >= stallTicks
}

// lastGuestLine returns the text of the last "OSVM:" line of the console.
func lastGuestLine(out string) string {
	last := ""
	for _, line := range strings.Split(out, "\n") {
		if i := strings.Index(line, "OSVM: "); i >= 0 {
			last = strings.TrimSpace(line[i+len("OSVM: "):])
		}
	}
	return last
}

// logonBegun reports whether a line of the first logon, or of the provisioning
// script it starts, is among the console lines seen.
func logonBegun(seen map[string]bool) bool {
	for line := range seen {
		if strings.Contains(line, logonLine) || strings.Contains(line, provisionLine) {
			return true
		}
	}
	return false
}

// quietBound is how many ticks the guest may stay silent after line, its last
// one: rebootTicks while it reboots, quietTicks otherwise.
func quietBound(line string) int {
	if line == rebootLine {
		return rebootTicks
	}
	if strings.HasPrefix(line, rebootRetryPrefix) {
		return rebootTicks
	}
	return quietTicks
}

// guestQuiet reports whether the guest, its first logon begun, has been silent
// for bound ticks (see quietBound) since its last new line (last = tick of that
// line, 0 = none yet). Before the first logon consoleSilence bounds the wait.
func guestQuiet(seen map[string]bool, ticks, last, bound int) bool {
	return last != 0 && ticks-last >= bound && logonBegun(seen)
}

// consoleSilence returns why the build must fail, or "" while it may go on:
// ticks is the current tick, first the tick of the first "OSVM:" line (0 =
// none yet) and started whether the provisioning script said it started.
func consoleSilence(ticks, first int, started bool) string {
	switch {
	case started:
		return ""
	case first == 0 && ticks >= noConsoleTicks:
		return fmt.Sprintf("no \"OSVM:\" line on the guest console after %d minutes: the answer file's commands do not run or COM1 does not reach the host", noConsoleTicks/6)
	case first != 0 && ticks-first >= provisionTicks:
		return fmt.Sprintf("no %q line %d minutes after the first \"OSVM:\" line: the first-logon command did not start the provisioning script", provisionLine, provisionTicks/6)
	}
	return ""
}

// A guest that missed the CD's five-second "press any key" prompt falls to the
// UEFI shell with a ~92 MiB disk and stays there (runs 45969309942 and
// 46063104691; run 46031301930 caught the prompt and installed). The keys of
// pressAnyKey only last keyFor, so when the disk is still under bootGrewBytes
// bootRetryTicks (8 minutes) after the start or the last reset, the guest is
// reset and the keys are sent again, at most maxBootResets times. Setup copies
// far more than 512 MiB in that time, so a guest that is installing is left alone.
const (
	bootRetryTicks = 48
	bootGrewBytes  = 512 << 20
	maxBootResets  = 3
)

// bootRetryDue says whether the guest, sinceStart ticks after the start or its
// last reset, with a disk of size bytes, has to be reset and sent the keys again.
func bootRetryDue(sinceStart int, size int64, resets int) bool {
	return resets < maxBootResets && sinceStart >= bootRetryTicks && size < bootGrewBytes
}

// shotDue says whether tick n (10 s each) takes a screenshot: every 20 s for
// the first 500 s, where the CD prompt, Setup's start and its first
// reboot happen, then every 5 minutes.
func shotDue(n int) bool {
	if n <= 50 {
		return n%2 == 0
	}
	return n%30 == 0
}

// diskState is what the host sees of the Windows disk file.
type diskState struct {
	size  int64
	mtime time.Time
}

// diskBytes is the size of the Windows disk file.
func diskBytes(path string) (int64, bool) {
	st, ok := statDisk(path)
	return st.size, ok
}

// statDisk reads the size and modification time of the Windows disk file.
func statDisk(path string) (diskState, bool) {
	fi, err := os.Stat(path)
	if err != nil {
		return diskState{}, false
	}
	return diskState{size: fi.Size(), mtime: fi.ModTime()}, true
}

// diskWatch remembers the tick at which the disk was last seen written.
type diskWatch struct {
	state    diskState
	lastTick int
}

// observe records the state s seen at tick and returns the tick of the last
// change of size or modification time.
func (d *diskWatch) observe(tick int, s diskState) int {
	if s.size != d.state.size || !s.mtime.Equal(d.state.mtime) {
		d.state, d.lastTick = s, tick
	}
	return d.lastTick
}

// kvmMinRAMMB is Windows 11's 4 GB minimum, recorded as Glance min_ram.
const kvmMinRAMMB = 4096

// newPassword and answerISO are replaced by tests that make them fail.
var (
	newPassword = randomPassword
	answerISO   = writeAnswerISO
	// answerISOSpecialized is answerISO for a --specialized build.
	answerISOSpecialized = func(path, edition string, w io.Writer) error {
		return writeAnswerISOFor(path, edition, true, w)
	}
)

// writeAnswerISO writes the answer ISO (autounattend.xml and the provisioning
// script) with a fresh random Administrator password that lives only there.
func writeAnswerISO(path, edition string, w io.Writer) error {
	return writeAnswerISOFor(path, edition, false, w)
}

func writeAnswerISOFor(path, edition string, specialized bool, w io.Writer) error {
	if _, err := os.Stat(path); err == nil {
		return fmt.Errorf("%s already exists", path)
	}
	pw, err := newPassword(24)
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "building answer ISO %s\n", path)
	files, err := mediaFiles(edition, pw, specialized)
	if err != nil {
		return err
	}
	if err := buildAnswerISO(path, files); err != nil {
		os.Remove(path)
		return err
	}
	return nil
}

// keyFor is how long pressAnyKey keeps sending Enter. It must END before Setup
// has a window: run 45897281319 sent Enter for 3 minutes, which reached Setup's
// "Installing Windows 11" screen, pressed its focused Cancel button, and left
// "Are you sure you want to quit?" open at 12% for the rest of the build. The
// firmware reaches the CD prompt (which lasts 5 s) well within this.
const keyFor = 45 * time.Second

// snapshot writes one numbered screenshot and says how big the Windows disk
// has grown and how long ago it was last written: a guest that writes into
// clusters it already has keeps its size and is still at work.
func snapshot(p kvmPaths, n int, w io.Writer) {
	if st, ok := statDisk(p.root); ok {
		fmt.Fprintf(w, "disk: %d MiB allocated, last written %s ago\n", st.size>>20, time.Since(st.mtime).Round(time.Second))
	}
	if p.monitor == "" || p.screens == "" {
		return
	}
	f := filepath.Join(p.screens, fmt.Sprintf("screen-%03d.png", n))
	if err := screenshot(p.monitor, f); err != nil {
		fmt.Fprintln(w, "screenshot:", err)
		return
	}
	fmt.Fprintln(w, "screenshot:", f)
}

// hvFlags are the Hyper-V enlightenments KVM offers a Windows guest. Without
// hv-stimer "certain Windows versions revert to using HPET (or even RTC when
// HPET is unavailable) extensively", every read of which leaves the guest, and
// QEMU recommends all of them unless there is a reason not to
// (https://qemu.readthedocs.io/en/master/system/i386/hyperv.html). hv-stimer
// needs hv-vpindex, hv-synic and hv-time; hv-tlbflush and hv-ipi need
// hv-vpindex. Left out: what only a nested Hyper-V uses (hv-evmcs,
// hv-reenlightenment, hv-stimer-direct: VMX is hidden), hv-passthrough and
// hv-syndbg, which are for debugging, and hv-avic, hv-xmm-input and
// hv-tlbflush-ext: QEMU does not start when the host's KVM lacks a flag, and
// nothing here has shown a need for these three.
const hvFlags = "hv-relaxed,hv-vapic,hv-spinlocks=0x1fff,hv-vpindex,hv-runtime,hv-synic,hv-time,hv-stimer,hv-frequencies,hv-tlbflush,hv-ipi"

// machineArgs are the machine, console and firmware of every boot.
func machineArgs(o kvmOpts, p kvmPaths) []string {
	accel := "kvm"
	cpu := "host,-vmx," + hvFlags
	if o.NoKVM {
		accel, cpu = "tcg", "qemu64"
	}
	return []string{
		"-machine", "q35,accel=" + accel, "-cpu", cpu,
		"-smp", fmt.Sprint(o.CPUs), "-m", fmt.Sprint(o.MemoryMB),
		"-display", "none", "-serial", "file:" + p.console,
		"-drive", "if=pflash,format=raw,readonly=on,file=" + optPath(p.code),
		"-drive", "if=pflash,format=raw,file=" + optPath(p.vars),
	}
}

// optPath writes a path as the value of a QEMU option, where a comma starts the
// next option unless it is doubled. "-serial file:" is not such a list: it takes
// the rest of the argument as it is.
func optPath(path string) string { return strings.ReplaceAll(path, ",", ",,") }

func monitorArgs(p kvmPaths) []string {
	if p.monitor == "" {
		return []string{"-monitor", "none"}
	}
	return []string{"-monitor", "unix:" + optPath(p.monitor) + ",server,nowait"}
}

// qemuArgs is the whole QEMU command line of the install. The Windows disk is
// the ONLY fixed disk Setup has a driver for (so Setup's DiskID 0 is it; see
// probeArgs for the other) and the first boot device; it is blank, so
// the firmware falls through to the Windows installer ISO attached as a CD (the
// second boot device, the standard way to install Windows under QEMU), and
// after the install it boots the disk. The answer ISO and the driver ISO are
// further CDs on the same AHCI controller; Setup finds Autounattend.xml on the
// root of a CD and install.wim on its own boot media. The guest console (COM1)
// goes to a file the host reads. -vmx hides VMX from the guest so Windows does
// not try to turn on VBS/Hyper-V on top of the runner's nested KVM.
func qemuArgs(o kvmOpts, p kvmPaths) []string {
	a := append(machineArgs(o, p),
		"-device", "ich9-ahci,id=ahci",
		// writeback is QEMU's default; said here because the stall check reads
		// the file's modification time (see stallTicks)
		"-drive", "if=none,id=root,format=qcow2,cache=writeback,file="+optPath(p.root),
		"-device", "ide-hd,drive=root,bus=ahci.0,bootindex=1",
		"-drive", "if=none,id=iso,format=raw,media=cdrom,readonly=on,file="+optPath(p.iso),
		"-device", "ide-cd,drive=iso,bus=ahci.1,bootindex=2",
		"-drive", "if=none,id=answer,format=raw,media=cdrom,readonly=on,file="+optPath(p.answer),
		"-device", "ide-cd,drive=answer,bus=ahci.2",
	)
	a = append(a, monitorArgs(p)...)
	if p.virtio != "" {
		a = append(a, "-drive", "if=none,id=virtio,format=raw,media=cdrom,readonly=on,file="+optPath(p.virtio), "-device", "ide-cd,drive=virtio,bus=ahci.3")
	}
	if p.probe != "" {
		a = append(a, probeArgs(p)...)
	}
	return append(a,
		"-netdev", "user,id=n0", "-device", "e1000e,netdev=n0",
		"-rtc", "base=utc")
}

// processLine starts each line of the process list winfirstlogon.cmd sends.
const processLine = "OSVM: process at "

// maxConsoleBytes bounds the guest console: it is read again on every tick, and
// each distinct line is kept and printed. A build writes about a hundred lines.
const maxConsoleBytes = 1 << 20

// readConsole returns the guest console, or an error once it is over
// maxConsoleBytes. The file is there before the guest starts, so one that cannot
// be read is a fault of the host, not a silent guest.
func readConsole(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("guest console: %w", err)
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxConsoleBytes+1))
	if err != nil {
		return "", fmt.Errorf("guest console: %w", err)
	}
	if len(b) > maxConsoleBytes {
		return "", fmt.Errorf("the guest wrote more than %d KiB on its console: it is not following the build script", maxConsoleBytes>>10)
	}
	return string(b), nil
}

// guestText makes a text of the guest safe to print: escaped and bounded. The
// GitHub Actions runner obeys "##[command]" ANYWHERE in a log line (ActionCommand
// TryParse), so a prefix does not disarm it; "::" counts only at the start.
func guestText(s string) string {
	return capText(strings.ReplaceAll(cleanText(s), "##[", `#\u0023[`))
}

// consoleProgress prints the "OSVM: " lines of the guest console that are new,
// and reports the success marker and the first FAILED line.
func consoleProgress(out string, seen map[string]bool, w io.Writer) (marker bool, failure string) {
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(strings.ReplaceAll(line, "\r", ""))
		i := strings.Index(line, "OSVM: ")
		if i < 0 {
			continue
		}
		// a process list line carries window titles: printed, never a verdict
		verdict := !strings.HasPrefix(line[i:], processLine)
		if verdict && strings.Contains(line, buildMarker) {
			marker = true
		}
		if verdict && strings.Contains(line, "FAILED:") && failure == "" {
			failure = guestText(line[i:])
		}
		// a copy: a substring would keep the whole console of this tick in memory
		key := strings.Clone(capText(line))
		if seen[key] {
			continue
		}
		seen[key] = true
		fmt.Fprintln(w, "guest:", guestText(line[i+len("OSVM: "):]))
	}
	return marker, failure
}

// finishedSource is the image a finished build uploads.
func finishedSource(o kvmOpts) sourceImage {
	return sourceImage{Name: o.Name, Path: o.Out, Format: "qcow2", Props: finishedImageProps(o.Specialized, o.virtioBoot()), MinDisk: o.DiskGB, MinRAM: kvmMinRAMMB}
}

func imageBuildWindowsKVM(ctx context.Context, cloud string, o kvmOpts, w io.Writer) error {
	if o.DryRun && o.Upload {
		fmt.Fprintf(w, "would upload as: %s (%s=%s)\n", o.Name, imageKindProp, finishedImageProps(o.Specialized, o.virtioBoot())[imageKindProp])
		props := finishedSource(o).Props
		fmt.Fprintf(w, "its VMs get: hw_disk_bus=%s hw_vif_model=%s\n", props["hw_disk_bus"], props["hw_vif_model"])
	}
	if o.DryRun {
		defer printVirtioBoot(o, w) // last: this boot follows the install
	}
	if o.DryRun && o.Specialized {
		fmt.Fprint(w, specializedDryRunAnswer(o.Edition, o.script))
		fmt.Fprintln(w, o.Qemu, strings.Join(qemuArgs(o, dryRunPaths(o)), " "))
		return nil
	}
	if o.DryRun {
		fmt.Fprint(w, strings.ReplaceAll(unattendXML(o.Edition, "PASSWORD"), "\r", ""))
		fmt.Fprintln(w, o.Qemu, strings.Join(qemuArgs(o, kvmPaths{root: "ROOT.qcow2", answer: "ANSWER.iso", vars: "VARS.fd", code: "CODE.fd", console: "CONSOLE.log", iso: o.ISO, virtio: o.VirtioISO}), " "))
		return nil
	}
	if _, err := os.Stat(o.Out); err == nil {
		return fmt.Errorf("%s already exists", o.Out)
	}
	if !o.NoKVM {
		if f, err := os.OpenFile("/dev/kvm", os.O_RDWR, 0); err != nil {
			return fmt.Errorf("/dev/kvm is not usable (%v): run on a runner with KVM, or pass --no-kvm", err)
		} else {
			f.Close()
		}
	}
	bctx, cancel := context.WithTimeout(ctx, o.Timeout)
	defer cancel()
	if o.ISOSHA != "" {
		sum, _, err := hashFile(o.ISO)
		if err != nil {
			return err
		}
		if sum != o.ISOSHA {
			return fmt.Errorf("%s: sha256 %s is not the expected %s", o.ISO, sum, o.ISOSHA)
		}
	}
	code, err := firstExisting(o.OVMFCode, ovmfCodeCandidates)
	if err != nil {
		return err
	}
	varsTpl, err := firstExisting(o.OVMFVars, ovmfVarsCandidates)
	if err != nil {
		return err
	}
	work, err := workDir(winOpts{WorkDir: o.WorkDir})
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp(work, "kvm-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	p := kvmPaths{
		root: filepath.Join(dir, "root.qcow2"), vars: filepath.Join(dir, "vars.fd"), answer: filepath.Join(dir, "answer.iso"),
		code: code, console: filepath.Join(dir, "console.log"), iso: o.ISO, virtio: o.VirtioISO,
	}
	// the monitor socket is always there: it presses the "any key" of the
	// installer CD, and takes the screenshots when asked for
	// (a unix socket path is limited to about 100 bytes: keep it short)
	mdir, err := os.MkdirTemp("", "osvm-m")
	if err != nil {
		return err
	}
	defer os.RemoveAll(mdir)
	p.monitor = filepath.Join(mdir, "m.sock")
	if o.ScreenDir != "" {
		if err := os.MkdirAll(o.ScreenDir, 0o755); err != nil {
			return err
		}
		p.screens = o.ScreenDir
	}
	if err := checkEdition(bctx, o.SevenZip, o.ISO, work, o.Edition, w); err != nil {
		return err
	}
	writeAnswer := answerISO
	if o.Specialized {
		writeAnswer = answerISOSpecialized
	}
	if err := writeAnswer(p.answer, o.Edition, w); err != nil {
		return err
	}
	vars, err := os.ReadFile(varsTpl)
	if err != nil {
		return err
	}
	if err := os.WriteFile(p.vars, vars, 0o600); err != nil {
		return err
	}
	if out, err := exec.CommandContext(bctx, o.QemuImg, "create", "-f", "qcow2", p.root, fmt.Sprintf("%dG", o.DiskGB)).CombinedOutput(); err != nil {
		return fmt.Errorf("qemu-img create: %v: %s", err, out)
	}
	if o.virtioBoot() {
		p.probe = filepath.Join(dir, "probe.qcow2")
		if out, err := exec.CommandContext(bctx, o.QemuImg, "create", "-f", "qcow2", p.probe, "64M").CombinedOutput(); err != nil {
			return fmt.Errorf("qemu-img create (virtio probe): %v: %s", err, out)
		}
	}
	if err := os.WriteFile(p.console, nil, 0o600); err != nil {
		return err
	}
	if err := runQemu(bctx, o, p, w); err != nil {
		return err
	}
	if o.virtioBoot() {
		if err := checkVirtioBoot(bctx, o, p, vars, w); err != nil {
			return err
		}
	}
	fmt.Fprintln(w, "compacting", p.root, "into", o.Out)
	if out, err := exec.CommandContext(bctx, o.QemuImg, "convert", "-O", "qcow2", p.root, o.Out).CombinedOutput(); err != nil {
		os.Remove(o.Out)
		return fmt.Errorf("qemu-img convert: %v: %s", err, out)
	}
	fmt.Fprintln(w, "image built:", o.Out)
	if !o.Upload {
		return nil
	}
	c, err := connect(bctx, cloud)
	if err != nil {
		return err
	}
	fmt.Fprintln(w, "project:", projectName(c.provider))
	id, err := ensureSourceImage(bctx, c, finishedSource(o), "", w)
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "image uploaded: %s id=%s\n", o.Name, id)
	return nil
}

// tickEvery is the length of one tick of runQemu; tests shorten it.
var tickEvery = 10 * time.Second

// runQemu runs the guest until it powers itself off (sysprep /shutdown) and
// follows its console. A power-off without the marker, a FAILED line or the
// timeout kills the guest and fails the build: no image is taken from it.
func runQemu(ctx context.Context, o kvmOpts, p kvmPaths, w io.Writer) error {
	cmd := exec.CommandContext(ctx, o.Qemu, qemuArgs(o, p)...)
	cmd.Stdout, cmd.Stderr = nil, os.Stderr
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("qemu: %w", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	if p.monitor != "" {
		kctx, kcancel := context.WithCancel(ctx)
		defer kcancel()
		go pressAnyKey(kctx, p.monitor, keyFor)
	}
	seen := map[string]bool{}
	marker := false
	lastLine := ""
	read := func() error {
		out, err := readConsole(p.console)
		if err != nil {
			return err
		}
		lastLine = lastGuestLine(out)
		m, fail := consoleProgress(out, seen, w)
		marker = marker || m
		if fail != "" {
			return fmt.Errorf("the guest reported a failure: %s", fail)
		}
		return nil
	}
	ticks, shots := 0, 0
	var disk diskWatch
	firstLine, lastNew, lastCount := 0, 0, 0
	bound := quietTicks // chosen by the last NEW line, as lastNew is
	lastReset, resets := 0, 0
	for {
		select {
		case err := <-done:
			fail := read()
			switch {
			case fail != nil:
				return fail
			case err != nil:
				return fmt.Errorf("qemu ended: %w", err)
			case !marker:
				return fmt.Errorf("the guest powered off without %s on its console: no image taken", buildMarker)
			}
			return nil
		case <-ctx.Done():
			snapshot(p, 999, w)
			_ = cmd.Process.Kill()
			<-done
			read()
			return fmt.Errorf("the guest did not finish (marker seen: %t): %w", marker, ctx.Err())
		case <-time.After(tickEvery):
			ticks++
			if shotDue(ticks) {
				shots++
				snapshot(p, shots, w)
			}
			if st, ok := statDisk(p.root); ok {
				size := st.size
				if p.monitor != "" && bootRetryDue(ticks-lastReset, size, resets) {
					resets++
					lastReset = ticks
					fmt.Fprintf(w, "boot: the disk is %d MiB after %d minutes, the CD prompt was missed: reset %d of %d and keys again\n", size>>20, bootRetryTicks/6, resets, maxBootResets)
					_ = monitorCommand(p.monitor, "system_reset", 300*time.Millisecond)
					go pressAnyKey(ctx, p.monitor, keyFor)
				}
				if diskStalled(ticks, disk.observe(ticks, st), firstLine) {
					snapshot(p, 997, w)
					_ = cmd.Process.Kill()
					<-done
					read()
					return fmt.Errorf("the Windows disk was not written for %d minutes (%d MiB): Setup is not installing", stallTicks/6, size>>20)
				}
			}
			if fail := read(); fail != nil {
				snapshot(p, 998, w)
				_ = cmd.Process.Kill()
				<-done
				return fail
			}
			started := false
			for line := range seen {
				if strings.Contains(line, provisionLine) {
					started = true
				}
			}
			if len(seen) > 0 && firstLine == 0 {
				firstLine = ticks
			}
			if len(seen) != lastCount {
				lastCount, lastNew, bound = len(seen), ticks, quietBound(lastLine)
			}
			if !marker && guestQuiet(seen, ticks, lastNew, bound) {
				snapshot(p, 995, w)
				_ = cmd.Process.Kill()
				<-done
				sz, _ := diskBytes(p.root)
				return fmt.Errorf("the guest console has been silent for %d minutes without %s (%d lines seen, last %q, disk %d MiB): the guest is not progressing", bound/6, buildMarker, len(seen), guestText(lastLine), sz>>20)
			}
			if why := consoleSilence(ticks, firstLine, started); why != "" {
				snapshot(p, 996, w)
				_ = cmd.Process.Kill()
				<-done
				sz, _ := diskBytes(p.root)
				return fmt.Errorf("%s (%d lines seen, last %q, disk %d MiB)", why, len(seen), guestText(lastLine), sz>>20)
			}
		}
	}
}
