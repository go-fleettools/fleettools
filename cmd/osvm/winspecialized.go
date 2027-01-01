package main

import (
	_ "embed"
	"fmt"
	"strings"
)

// --specialized builds a Windows image that is NOT generalized. A generalized
// image (sysprep /generalize, "Sysprep (Generalize) a Windows installation",
// Microsoft Learn) runs Windows Setup again on every clone, which renames the
// machine and reboots; a runner pool that renames the clone OFFLINE, by editing
// the SYSTEM hive of the Cinder volume before its first boot, refuses a
// generalized image (non-zero SYSTEM\Setup SystemSetupInProgress, OOBEInProgress
// or SetupType). So the build installs the tools, reserves room for the machine
// name in the hive, reboots once to check it, and powers off.
//
// Known and accepted: every clone shares the machine SID. The runners are
// ephemeral and never domain-joined; see Russinovich, "The Machine SID
// Duplication Myth" (2009).

// specializedHelp is the --specialized flag's help text.
const specializedHelp = "build a SPECIALIZED image: no sysprep and no SetupComplete.cmd (cloudbase-init Automatic in the image but Manual during the build, so its COM1 log cannot hold the port the marker needs, with an explicit plugins list without SetHostNamePlugin and debug=false), a LocalScripts script that asks NTP to correct the clone's clock before its userdata runs (Nova starts a Windows guest in the host's local time; best effort, at most about six minutes, the userdata runs either way) and logs the measured offset, run once during the build, the GitHub Actions runner unpacked in C:\\actions-runner (version and SHA-256 pinned, unregistered) so GARM's install script skips its download and extraction (GitHub gives no job to a runner 63 days behind a newer release: rebuild the image before that), a 15-character ComputerName and 63-character Hostname placeholder in every ControlSet verified after one reboot, Fast Startup and hibernation off, NetBIOS over TCP/IP off (NetBT Start=4), the SYSTEM\\Setup keys asserted 0, the build account disabled, AutoLogon and its plaintext password removed and the build logs deleted (each asserted before the marker), then power-off; Windows automatic updates stay OFF in the image (NoAutoUpdate=1 persists, so patch by building a new image); for a pool that renames the clone offline. Every clone shares the machine SID (ephemeral, never domain-joined runners; Russinovich, The Machine SID Duplication Myth, 2009)"

//go:embed winprovision_specialized.ps1
var specializedProvisionScript string

//go:embed winverify_specialized.ps1
var specializedVerifyScript string

// clockSyncScript corrects a clone's clock before its runner starts. Nova gives
// an os_type=windows guest a hardware clock in the host's local time, while the
// image is in UTC (Launchpad bug 1231254), and Windows outside a domain polls
// NTP every 604800 s ("Windows Time service tools and settings", Microsoft
// Learn): the first clone stayed one hour fast, which is probably why its runner
// stayed offline (the runner's own log was not read).
//
//go:embed winclocksync.ps1
var clockSyncScript string

const (
	// specializedComputerName is the ComputerName placeholder: 15 characters,
	// the NetBIOS limit, so every real name fits in place.
	specializedComputerName = "OSVMPLACEHOLDER"
	// the Hostname and NV Hostname placeholder (specializedHostname) is 63
	// characters, the DNS label limit (letters, digits and hyphens).
	computerNameLen = 15
	hostnameLen     = 63
)

var specializedHostname = "osvm-placeholder-" + strings.Repeat("0", hostnameLen-len("osvm-placeholder-"))

// specializedPlugins is cloudbase-init's plugin list for a clone: the default
// list of its Windows service WITHOUT SetHostNamePlugin, which would rename the
// machine and reboot (its Notes: "May require a system restart"; plugins=
// documented at cloudbase-init.readthedocs.io/en/latest/plugins.html).
var specializedPlugins = []string{
	"cloudbaseinit.plugins.common.mtu.MTUPlugin",
	"cloudbaseinit.plugins.windows.ntpclient.NTPClientPlugin",
	"cloudbaseinit.plugins.windows.createuser.CreateUserPlugin",
	"cloudbaseinit.plugins.common.networkconfig.NetworkConfigPlugin",
	"cloudbaseinit.plugins.common.sshpublickeys.SetUserSSHPublicKeysPlugin",
	"cloudbaseinit.plugins.common.setuserpassword.SetUserPasswordPlugin",
	"cloudbaseinit.plugins.windows.extendvolumes.ExtendVolumesPlugin",
	"cloudbaseinit.plugins.windows.winrmlistener.ConfigWinRMListenerPlugin",
	"cloudbaseinit.plugins.windows.winrmcertificateauth.ConfigWinRMCertificateAuthPlugin",
	"cloudbaseinit.plugins.common.localscripts.LocalScriptsPlugin",
	"cloudbaseinit.plugins.common.userdata.UserDataPlugin",
}

func validName(s string) bool {
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-') {
			return false
		}
	}
	return s != ""
}

// validatePlaceholders is the length check done in Go, not in the script: the
// script receives constants that already passed it.
func validatePlaceholders(cn, hn string) error {
	switch {
	case len(cn) != computerNameLen || !validName(cn):
		return fmt.Errorf("ComputerName placeholder %q must be %d letters, digits or hyphens, is %d", cn, computerNameLen, len(cn))
	case len(hn) != hostnameLen || !validName(hn) || strings.HasSuffix(hn, "-") || strings.HasPrefix(hn, "-"):
		return fmt.Errorf("Hostname placeholder %q must be %d letters, digits or hyphens, neither first nor last a hyphen, is %d", hn, hostnameLen, len(hn))
	}
	return nil
}

// specializedProvision returns the provisioning script of a specialized build:
// phase one with the verification phase embedded.
func specializedProvision() (string, error) {
	provision, err := embedClockSync(specializedProvisionScript, clockSyncScript)
	if err != nil {
		return "", err
	}
	return composeSpecialized(provision, specializedVerifyScript, specializedComputerName, specializedHostname, specializedPlugins)
}

// embedClockSync puts the clock script in the here-string of the provisioning
// script that writes it into the image.
func embedClockSync(provision, clock string) (string, error) {
	if n := strings.Count(provision, "@@CLOCKSYNC@@"); n != 1 {
		return "", fmt.Errorf("the provisioning script has %d @@CLOCKSYNC@@ tokens, want 1", n)
	}
	if strings.Contains("\n"+clock, "\n'@") {
		return "", fmt.Errorf("the clock script would end its here-string early")
	}
	return strings.Replace(provision, "@@CLOCKSYNC@@", strings.TrimRight(clock, "\r\n"), 1), nil
}

func composeSpecialized(provision, verify, cn, hn string, plugins []string) (string, error) {
	if err := validatePlaceholders(cn, hn); err != nil {
		return "", err
	}
	for _, p := range plugins {
		if strings.Contains(p, "SetHostNamePlugin") || strings.ContainsAny(p, "' \r\n,$`") {
			return "", fmt.Errorf("plugin %q is not allowed", p)
		}
	}
	if len(plugins) == 0 {
		return "", fmt.Errorf("the plugins list is empty")
	}
	sub := strings.NewReplacer("@@COMPUTERNAME@@", cn, "@@HOSTNAME@@", hn)
	verify = sub.Replace(verify)
	if strings.Contains(verify, "\n'@") {
		return "", fmt.Errorf("the verification script would end its here-string early")
	}
	out := sub.Replace(provision)
	out = strings.Replace(out, "@@PLUGINS@@", strings.Join(plugins, ","), 1)
	out = strings.Replace(out, "@@VERIFY@@", strings.TrimRight(verify, "\r\n"), 1)
	if strings.Contains(out, "@@") {
		return "", fmt.Errorf("an unreplaced @@ token remains in the specialized script")
	}
	return out, nil
}

// mediaFiles is the content of the answer ISO. The default is the historic map
// (generalizing script); specialized swaps the answer file and the script.
func mediaFiles(edition, password string, specialized bool) (map[string][]byte, error) {
	script := provisionScript
	if specialized {
		s, err := specializedProvision()
		if err != nil {
			return nil, err
		}
		script = s
	}
	return map[string][]byte{
		"autounattend.xml":     []byte(unattendXMLFor(edition, password, specialized)),
		provisionName:          []byte(script),
		firstLogonName:         []byte(firstLogonScript),
		firstLogonLauncherName: firstLogonLauncherFile(),
	}, nil
}

// specializedDryRunAnswer is what --dry-run --specialized prints first: the
// answer file, then the provisioning script, which the caller composed (and
// so validated) before the dry-run branch, so this cannot fail. The default
// build's dry-run branch is left as it was and prints the answer file alone.
func specializedDryRunAnswer(edition, script string) string {
	return strings.ReplaceAll(unattendXMLFor(edition, "PASSWORD", true), "\r", "") + "--- " + provisionName + " ---\n" + strings.ReplaceAll(script, "\r", "")
}

// dryRunPaths are the placeholder paths a KVM dry-run prints in the QEMU
// command line instead of real files.
func dryRunPaths(o kvmOpts) kvmPaths {
	p := kvmPaths{root: "ROOT.qcow2", answer: "ANSWER.iso", vars: "VARS.fd", code: "CODE.fd", console: "CONSOLE.log", iso: o.ISO, virtio: o.VirtioISO}
	if o.virtioBoot() {
		p.probe = "PROBE.qcow2"
	}
	return p
}

// composeScript composes the specialized script once, before any
// dry-run or build branch, so a bad placeholder is refused up front.
func (o *winOpts) composeScript() error {
	if !o.Specialized {
		return nil
	}
	s, err := specializedProvision()
	o.script = s
	return err
}

func (o *kvmOpts) composeScript() error {
	if !o.Specialized {
		return nil
	}
	s, err := specializedProvision()
	o.script = s
	return err
}
