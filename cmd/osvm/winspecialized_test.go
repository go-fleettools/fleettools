package main

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

var updateGolden = flag.Bool("update-specialized", false, "rewrite testdata/specialized_dryrun.golden")

func mustSpecialized(t *testing.T) string {
	t.Helper()
	curT = t
	s, err := specializedProvision()
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// ordered asserts that each fragment appears, each after the previous one.
func ordered(t *testing.T, name, doc string, frags ...string) {
	t.Helper()
	pos := 0
	for _, f := range frags {
		i := strings.Index(doc[pos:], f)
		if i < 0 {
			t.Fatalf("%s: %q missing or out of order (after offset %d)", name, f, pos)
		}
		pos += i + len(f)
	}
}

func TestSpecializedFlagSelectsScriptOnBothCommands(t *testing.T) {
	curT = t
	for _, args := range [][]string{
		{"image", "build", "windows", "kvm", "--iso=w.iso", "--out=o.qcow2", "--dry-run", "--virtio-iso=v.iso"},
		{cloudArg, "image", "build", "windows", "--network=n", "--security-group=g", "--iso=w.iso", "--dry-run"},
	} {
		def, err := run(args...)
		if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		spec, err := run(append(args, "--specialized")...)
		if err != nil {
			t.Fatalf("%v --specialized: %v", args, err)
		}
		if strings.Contains(def, "--- "+provisionName) || strings.Contains(def, "OSVMPLACEHOLDER") {
			t.Fatalf("%v: the default dry run shows the specialized script", args)
		}
		if !strings.Contains(spec, "--- "+provisionName+" ---\n") || !strings.Contains(spec, "OSVMPLACEHOLDER") {
			t.Fatalf("%v: --specialized did not select the specialized script:\n%s", args, spec)
		}
		if strings.Contains(spec, "\r") {
			t.Fatalf("%v: carriage return in the dry run", args)
		}
		if strings.Contains(strings.Join(args, " "), "kvm") && !strings.Contains(spec, "qemu-system-x86_64 -machine q35,accel=kvm") {
			t.Fatalf("the KVM dry run lost its qemu line:\n%s", spec)
		}
	}
}

func TestSpecializedHelpStatesSharedSID(t *testing.T) {
	curT = t
	for _, c := range [][]string{{"image", "build", "windows"}, {"image", "build", "windows", "kvm"}} {
		out, err := run(append(c, "--help")...)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"--specialized", "machine SID", "Russinovich"} {
			if !strings.Contains(strings.Join(strings.Fields(out), " "), want) {
				t.Fatalf("%s --help lacks %q", c, want)
			}
		}
	}
}

func TestDefaultAnswerFileIsByteIdentical(t *testing.T) {
	want, err := os.ReadFile(filepath.Join("testdata", "unattend_default.xml"))
	if err != nil {
		t.Fatal(err)
	}
	if got := unattendXML("Windows Server 2025 SERVERSTANDARD", "Pw-Test-123"); got != string(want) {
		t.Fatal("the default answer file changed (golden generated from origin/main)")
	}
	if got := unattendXMLFor("Windows Server 2025 SERVERSTANDARD", "Pw-Test-123", false); got != string(want) {
		t.Fatal("unattendXMLFor(false) differs from the default")
	}
}

func TestDefaultMediaFilesUnchanged(t *testing.T) {
	curT = t
	files, err := mediaFiles("Windows Server 2025 SERVERSTANDARD", "Pw-Test-123", false)
	if err != nil {
		t.Fatal(err)
	}
	if string(files[provisionName]) != provisionScript || string(files[firstLogonName]) != firstLogonScript {
		t.Fatal("the default media carries a different script")
	}
	if string(files[firstLogonLauncherName]) != string(firstLogonLauncherFile()) {
		t.Fatal("the default media does not carry the first-logon launcher")
	}
	if !strings.Contains(string(files["autounattend.xml"]), "SetSetupComplete") && !strings.Contains(string(files["autounattend.xml"]), setupCompleteWriter) {
		t.Fatal("the default answer file lost its SetupComplete writer")
	}
}

func TestSpecializedMediaFiles(t *testing.T) {
	curT = t
	files, err := mediaFiles("Windows Server 2025 SERVERSTANDARD", "Pw-Test-123", true)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(files["autounattend.xml"]), setupCompleteWriter) {
		t.Fatal("the specialized answer file writes SetupComplete.cmd")
	}
	if !strings.Contains(string(files["autounattend.xml"]), defenderExcludeRoot) {
		t.Fatal("the specialized answer file lost the Defender exclusion")
	}
	if string(files[provisionName]) == provisionScript || string(files[provisionName]) != mustSpecialized(t) {
		t.Fatal("the specialized media does not carry the specialized script")
	}
	if string(files[firstLogonName]) != firstLogonScript {
		t.Fatal("the first-logon wrapper changed")
	}
	if string(files[firstLogonLauncherName]) != string(firstLogonLauncherFile()) {
		t.Fatal("the specialized media does not carry the first-logon launcher")
	}
}

func TestSpecializedScriptSteps(t *testing.T) {
	s := mustSpecialized(t)
	ordered(t, "script", s,
		"$plugins = '"+strings.Join(specializedPlugins, ",")+"'",
		"debug=false`r`nplugins=$plugins",
		"Set-Service -Name cloudbase-init -StartupType Manual",
		"powercfg /h off",
		"HiberbootEnabled",
		"NetBT",
		"NetbiosOptions",
		"ComputerName",
		specializedComputerName,
		specializedHostname,
		"NV Hostname",
		"RunOnce",
		"shutdown.exe /r /f /t 0",
	)
	// the verification part, embedded in the script and run after the reboot
	ordered(t, "verify", s[strings.Index(s, "Get-ItemProperty"):],
		"HiberbootEnabled",
		"SystemSetupInProgress",
		"OOBEInProgress",
		"SetupType",
		"Say 'OSVM-IMAGE-BUILD-OK'",
		"shutdown /s /t 0",
	)
}

func TestSpecializedScriptForbidsGeneralizing(t *testing.T) {
	s := mustSpecialized(t)
	low := strings.ToLower(s)
	for _, bad := range []string{"sysprep", "/generalize", "/oobe", "setsetupcomplete", "setupcomplete.cmd -value", "/mode:vm"} {
		if strings.Contains(low, bad) {
			t.Fatalf("the specialized script contains %q", bad)
		}
	}
	if strings.Contains(s, "@@") {
		t.Fatal("an unreplaced token remains")
	}
	i := strings.Index(s, "$plugins = '")
	if i < 0 {
		t.Fatal("no plugins list")
	}
	line := s[i : i+strings.Index(s[i:], "\n")]
	if strings.Contains(line, "SetHostNamePlugin") {
		t.Fatal("SetHostNamePlugin is in the plugins list")
	}
	for _, p := range specializedPlugins {
		if strings.Contains(p, "SetHostNamePlugin") {
			t.Fatal("specializedPlugins has SetHostNamePlugin")
		}
	}
	if strings.Contains(s, "StartupType Disabled") {
		t.Fatal("cloudbase-init must never be Disabled")
	}
}

// TestSpecializedCloudbaseInitFreesCOM1 holds the order that keeps the marker
// on the serial port: cloudbase-init logs to COM1 and opens it exclusively, so
// it must not start during the verify boot. Phase one leaves it Manual (before
// the reboot); the verify phase sets it Automatic, asserts it, and only then
// writes the marker, so the published image still starts it on every clone.
func TestSpecializedCloudbaseInitFreesCOM1(t *testing.T) {
	s := mustSpecialized(t)
	if !strings.Contains(s, "LOGGINGSERIALPORTNAME=COM1") {
		t.Fatal("premise changed: cloudbase-init no longer logs to COM1; revisit this order")
	}
	reboot := strings.Index(s, "shutdown.exe /r /f /t 0")
	manual := strings.Index(s, "Set-Service -Name cloudbase-init -StartupType Manual")
	if reboot < 0 || manual < 0 || manual > reboot {
		t.Fatalf("phase one must set cloudbase-init Manual before the reboot (manual at %d, reboot at %d)", manual, reboot)
	}
	if strings.Count(s, "StartupType Automatic") != 1 {
		t.Fatalf("want exactly one Automatic switch, got %d", strings.Count(s, "StartupType Automatic"))
	}
	v := specializedVerifyScript
	ordered(t, "verify", v,
		"Say 'build leftovers removed'",
		"Set-Service -Name cloudbase-init -StartupType Automatic",
		"StartType -ne 'Automatic'",
		"Say 'OSVM-IMAGE-BUILD-OK'",
	)
	// the clock script, which the verify phase runs, stops and starts w32time only
	clock := strings.TrimRight(clockSyncScript, "\r\n")
	tail := provisionTail(s)
	if strings.Count(tail, clock) != 1 || strings.Count(clock, "Get-Service") != 2 || strings.Count(clock, "$s = Get-Service -Name w32time\n") != 2 {
		t.Fatal("the clock script must be embedded once and stop and start w32time only")
	}
	for name, part := range map[string]string{"verify": v, "provision": strings.Replace(tail, clock, "", 1)} {
		if strings.Contains(part, "Start-Service") || strings.Contains(part, ".Start()") {
			t.Fatalf("%s: nothing may start cloudbase-init during the build", name)
		}
	}
	if strings.Contains(clock, "Start-Service") {
		t.Fatal("Start-Service waits without a limit")
	}
	if strings.Contains(v, "StartupType Manual") {
		t.Fatal("the verify phase must not set cloudbase-init back to Manual")
	}
}

// provisionTail is the part of the rendered script after the cloudbase-init
// install, where a Start-Service would run it during the build.
func provisionTail(s string) string {
	i := strings.Index(s, "LOGGINGSERIALPORTNAME=COM1")
	if i < 0 {
		return s
	}
	return s[i:]
}

func TestSpecializedScriptSharesTheDefaultBlocks(t *testing.T) {
	// drift guard: the install steps are copied from winprovision.ps1; a change
	// to one without the other fails here.
	blocks := [][2]string{
		{"function Say", "try {"},
		{"    Say 'git'", "cloudbase-init"},
		{"    # virtio drivers", "    Say 'Defender exclusion of C:\\ removed'"},
	}
	spec := specializedProvisionScript
	for _, b := range blocks {
		i := strings.Index(provisionScript, b[0])
		if i < 0 {
			t.Fatalf("default script lost %q", b[0])
		}
		j := strings.Index(provisionScript[i:], b[1])
		if j < 0 {
			t.Fatalf("default script has no %q after %q", b[1], b[0])
		}
		end := i + j + len(b[1])
		if b[1] == "cloudbase-init" {
			// through the end of the line that checks the service
			end += strings.Index(provisionScript[end:], "\n")
		}
		if blk := provisionScript[i:end]; !strings.Contains(spec, blk) {
			t.Fatalf("the specialized script diverged from the default block starting %q", b[0])
		}
	}
}

func TestValidatePlaceholders(t *testing.T) {
	good63 := strings.Repeat("a", 63)
	for _, c := range []struct {
		cn, hn string
		ok     bool
	}{
		{specializedComputerName, specializedHostname, true},
		{"ABCDEFGHIJKLMNO", good63, true},
		{"ABCDEFGHIJKLMN", good63, false},
		{"ABCDEFGHIJKLMNOP", good63, false},
		{"ABCDEFGHIJKLMN_", good63, false},
		{"", good63, false},
		{specializedComputerName, good63[:62], false},
		{specializedComputerName, good63 + "a", false},
		{specializedComputerName, "-" + good63[:62], false},
		{specializedComputerName, good63[:62] + "-", false},
		{specializedComputerName, good63[:62] + ".", false},
		{specializedComputerName, good63[:62] + "é", false},
	} {
		err := validatePlaceholders(c.cn, c.hn)
		if (err == nil) != c.ok {
			t.Errorf("validatePlaceholders(%q, %q) = %v, ok want %v", c.cn, c.hn, err, c.ok)
		}
	}
	if len(specializedComputerName) != 15 || len(specializedHostname) != 63 {
		t.Fatal("the shipped placeholders have the wrong length")
	}
}

func TestComposeSpecializedRefusals(t *testing.T) {
	p := "a @@PLUGINS@@ @@COMPUTERNAME@@ @@HOSTNAME@@\n@@VERIFY@@\n"
	v := "v @@COMPUTERNAME@@\n"
	cn, hn, pl := specializedComputerName, specializedHostname, specializedPlugins
	if out, err := composeSpecialized(p, v, cn, hn, pl); err != nil || !strings.Contains(out, "v "+cn) || strings.Contains(out, "@@") {
		t.Fatalf("good compose: %q, %v", out, err)
	}
	for name, c := range map[string]struct {
		prov, ver, cn, hn string
		pl                []string
	}{
		"short name":    {p, v, "SHORT", hn, pl},
		"long hostname": {p, v, cn, hn + "x", pl},
		"set hostname":  {p, v, cn, hn, append([]string{"x.SetHostNamePlugin"}, pl...)},
		"quote":         {p, v, cn, hn, []string{"a'b"}},
		"space":         {p, v, cn, hn, []string{"a b"}},
		"comma":         {p, v, cn, hn, []string{"a,b"}},
		"newline":       {p, v, cn, hn, []string{"a\nb"}},
		"empty":         {p, v, cn, hn, nil},
		"terminator":    {p, "x\n'@\n", cn, hn, pl},
		"leftover":      {p + "@@WHAT@@", v, cn, hn, pl},
	} {
		if _, err := composeSpecialized(c.prov, c.ver, c.cn, c.hn, c.pl); err == nil {
			t.Errorf("%s: no refusal", name)
		}
	}
}

// Run 53065503845 lost a finished image to one failed reboot request, and its
// only trace was "One or more errors occurred.": the request is retried, and a
// failure line carries the exceptions under the first.
func TestSpecializedRebootIsRetriedAndFailuresNameTheirCause(t *testing.T) {
	s := mustSpecialized(t)
	if strings.Contains(s, "Restart-Computer") {
		t.Error("the script reboots with Restart-Computer again")
	}
	ordered(t, "reboot", s[strings.Index(s, "Say 'rebooting once"):],
		"$out = cmd.exe /c 'shutdown.exe /r /f /t 0 2>&1'",
		"$code = $LASTEXITCODE",
		"$code -eq 0 -or $code -eq 1115",
		"$try -ge 6",
		"throw \"shutdown /r exited",
		"Start-Sleep 10",
		"Start-Sleep 600",
		"throw 'the machine did not restart'",
	)
	for name, script := range map[string]string{"provision": s[strings.LastIndex(s, "catch {"):], "verify": specializedVerifyScript[strings.LastIndex(specializedVerifyScript, "catch {"):]} {
		ordered(t, name, script, "$_.InvocationInfo.ScriptLineNumber", "$i -lt 10", "$e.GetType().FullName", "$all += @($e.InnerExceptions)", "$all += $e.InnerException", "$why.Substring(0, 2000)", "Say \"FAILED: $why\"")
	}
}

// A clone boots in the host's local time (Nova, os_type=windows): the script
// that corrects it must be written, configured, run once by the build, and run
// on the clone before the userdata.
func TestSpecializedClockSync(t *testing.T) {
	s := mustSpecialized(t)
	ordered(t, "script", s,
		"$scripts = \"$cb\\LocalScripts\"",
		"$clock = @'\n"+strings.TrimRight(clockSyncScript, "\r\n")+"\n'@\n",
		"Set-Content -Path \"$scripts\\osvm-clock-sync.ps1\" -Value $clock",
		"(plugins|debug|local_scripts_path)",
		"plugins=$plugins`r`nlocal_scripts_path=$scripts`r`n",
		"local_scripts_path= was not written",
		"shutdown.exe /r /f /t 0",
	)
	if !strings.Contains(s, "New-Item -ItemType Directory -Force -Path $scripts, \"$cb\\log\"") {
		t.Error("the log directory is not created: the clock script would lose its log in silence")
	}
	ordered(t, "verify", specializedVerifyScript,
		"want osvm-clock-sync.ps1 alone",
		"-File \"$scripts\\osvm-clock-sync.ps1\"",
		"$code = $LASTEXITCODE",
		// the host ends the build on either word
		"-replace 'FAILED:', 'not measured:' -replace 'OSVM-IMAGE-BUILD', 'build marker'",
		"-notmatch 'clock sync started$'",
		"$code -ne 0 -and $code -ne 1",
		"Remove-Item -Force $clockLog",
		"Say 'OSVM-IMAGE-BUILD-OK'",
	)
	if !strings.Contains(clockSyncScript, "Note 'clock sync started'\n") || !strings.Contains(clockSyncScript, "Note \"FAILED: $_\"") {
		t.Error("the verify phase looks for words the clock script does not log")
	}
	ordered(t, "plugins", strings.Join(specializedPlugins, ","), "NTPClientPlugin", "NetworkConfigPlugin", "LocalScriptsPlugin", "UserDataPlugin")
	ordered(t, "clock script", clockSyncScript,
		"[Diagnostics.Stopwatch]::StartNew()",
		"WaitForExit(20000)",
		"/stripchart /computer:$server /dataonly /samples:1",
		"WaitForStatus('Stopped', [TimeSpan]::FromSeconds(30))",
		"WaitForStatus('Running', [TimeSpan]::FromSeconds(30))",
		"$code = 1",
		"\n    Stop-TimeService\n", // a sample taken before the jump must not be applied after it
		"while ($watch.Elapsed.TotalSeconds -lt $budget)",
		"-le $limit",
		"$code = 0",
		"[Math]::Abs($offset - $last) -le 1", // one wrong answer must neither set the clock nor end the script
		"[Math]::Abs($moved + $offset) -gt $largest", // the limit is on the sum of the corrections
		"Set-Date -Adjust ([TimeSpan]::FromSeconds($offset))",
		"$moved += $offset",
		"\ncatch {",
		"\nStart-TimeService\nexit $code",
	)
	// w32time took four minutes to apply a one-hour offset it was asked for
	if strings.Contains(clockSyncScript, "/resync") {
		t.Error("the clock script waits for w32time to set the clock")
	}
	// the clock jumps while the script runs: a deadline read from it is wrong
	if strings.Contains(clockSyncScript, "Get-Date") {
		t.Error("the clock script reads the clock it is correcting")
	}
	for i, r := range clockSyncScript {
		if r > 126 {
			t.Fatalf("byte %d: %q would be lost by -Encoding Ascii", i, r)
		}
	}
}

func TestEmbedClockSyncRefusals(t *testing.T) {
	if got, err := embedClockSync("a\n@@CLOCKSYNC@@\nb", "x\r\n"); err != nil || got != "a\nx\nb" {
		t.Fatalf("good embed: %q, %v", got, err)
	}
	for name, c := range map[string][2]string{
		"no token":         {"a", "x"},
		"two tokens":       {"@@CLOCKSYNC@@ @@CLOCKSYNC@@", "x"},
		"terminator":       {"@@CLOCKSYNC@@", "x\n'@\n"},
		"first terminator": {"@@CLOCKSYNC@@", "'@\n"},
	} {
		if _, err := embedClockSync(c[0], c[1]); err == nil {
			t.Errorf("%s: no refusal", name)
		}
	}
	saved := clockSyncScript
	defer func() { clockSyncScript = saved }()
	clockSyncScript = "'@"
	if _, err := specializedProvision(); err == nil {
		t.Error("specializedProvision accepted a clock script that ends its here-string")
	}
}

func TestSpecializedDryRunGolden(t *testing.T) {
	curT = t
	got := specializedDryRunAnswer("Windows Server 2025 SERVERSTANDARD", mustSpecialized(t))
	path := filepath.Join("testdata", "specialized_dryrun.golden")
	if *updateGolden {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Fatal("the specialized dry run differs from testdata/specialized_dryrun.golden (rerun with -update-specialized after a deliberate change)")
	}
}

// The golden through the COMMANDS: the specialized branches of both verbs
// (winbuild.go and winkvm.go) print the golden, not just the helper.
func TestSpecializedDryRunGoldenThroughTheCommands(t *testing.T) {
	curT = t
	want, err := os.ReadFile(filepath.Join("testdata", "specialized_dryrun.golden"))
	if err != nil {
		t.Fatal(err)
	}
	const edition = "--edition=Windows Server 2025 SERVERSTANDARD"
	got, err := run(cloudArg, "image", "build", "windows", "--network=n", "--security-group=g", "--iso=w.iso", "--dry-run", "--specialized", edition)
	if err != nil || got != string(want) {
		t.Fatalf("image build windows --dry-run --specialized differs from the golden (err %v)", err)
	}
	got, err = run("image", "build", "windows", "kvm", "--iso=w.iso", "--out=o.qcow2", "--dry-run", "--specialized", edition)
	if err != nil || !strings.HasPrefix(got, string(want)+"qemu-system-x86_64 ") {
		t.Fatalf("image build windows kvm --dry-run --specialized does not start with the golden (err %v)", err)
	}
}

// Nothing may disarm the build login except the verification script: no
// sysprep runs, so the account, the AutoLogon and the build files are removed
// and ASSERTED there, each BEFORE the success marker.
func TestSpecializedVerifyDisarmsTheBuildLoginBeforeTheMarker(t *testing.T) {
	s := mustSpecialized(t)
	v := s[strings.LastIndex(s, "verify start"):]
	ordered(t, "verify", v,
		"net user "+buildUser+" /active:no",
		"if ($LASTEXITCODE -ne 0)",
		"(Get-LocalUser -Name "+buildUser+").Enabled",
		"Set-ItemProperty -Path $wl -Name AutoAdminLogon -Value '0'",
		"'DefaultPassword', 'AutoLogonCount'",
		"Remove-ItemProperty",
		"if ($wlp.AutoAdminLogon -ne '0') { throw",
		"if ($null -ne $wlp.$v) { throw",
		"$script:nolog = $true",
		"Remove-Item -Force -ErrorAction SilentlyContinue C:\\osvm-provision.log, C:\\osvm-verify.ps1",
		"'osvm-msi-*.log'",
		"is still present",
		"Say 'OSVM-IMAGE-BUILD-OK'",
		"shutdown /s /t 0",
	)
	if strings.Count(v, "net user "+buildUser+" /active:no |") != 1 {
		t.Fatal("the build account must be disabled once, before the marker")
	}
	if strings.Contains(v[strings.Index(v, "Say 'OSVM-IMAGE-BUILD-OK'"):], "net user") {
		t.Fatal("something still runs after the marker")
	}
}

// The installers are pinned: Git for Windows by version and hash in BOTH
// scripts, never "latest" without a check.
func TestGitInstallerIsPinnedInBothScripts(t *testing.T) {
	const sha = "4666c08263a3d9e2b2631cc27a4b4b4fac67ce9815470b8fe10219dc09bd8b1f"
	for name, s := range map[string]string{"default": provisionScript, "specialized": specializedProvisionScript} {
		curT = t
		ordered(t, name, s,
			"$gitSha = '"+sha+"'",
			"download/v2.56.1.windows.2/Git-2.56.1.2-64-bit.exe",
			"(Get-FileHash -Algorithm SHA256 \"$work\\git.exe\")",
			"if ($got -ne $gitSha) { throw",
			"Install-Exe \"$work\\git.exe\"",
		)
		if strings.Contains(s, "releases/latest") {
			t.Fatalf("%s script still asks for the latest Git release", name)
		}
	}
}

// GARM's install script uses C:\actions-runner without checking it, so the
// build pins, checks and runs the runner before it ships one.
func TestSpecializedShipsAPinnedActionsRunner(t *testing.T) {
	curT = t
	ordered(t, "provision", specializedProvisionScript,
		"Install-Msi \"$work\\cloudbase-init.msi\"",
		"$runnerVersion = '2.339.1'",
		"$runnerSha = 'f9db00513c1fd98332b2a58c3a4ddc9598074e90f729f465c71a3057048ec54d'",
		"$runner = 'C:\\actions-runner'",
		"releases/download/v$runnerVersion/actions-runner-win-x64-$runnerVersion.zip\" \"$work\\runner.zip\"",
		"(Get-FileHash -Algorithm SHA256 \"$work\\runner.zip\")",
		"if ($got -ne $runnerSha) { throw",
		"if (Test-Path $runner) { throw",
		"ExtractToDirectory(\"$work\\runner.zip\", $runner)",
		"Runner.Listener.exe\" --version",
		"if ($LASTEXITCODE -ne 0) { throw",
		"if ($got -ne $runnerVersion) { throw",
		"Remove-Item -Recurse -Force \"$runner\\_diag\"",
		"Remove-Item -Recurse -Force $work",
	)
	ordered(t, "verify", specializedVerifyScript,
		"$runner = 'C:\\actions-runner'",
		"'config.cmd', 'run.cmd', 'bin\\Runner.Listener.exe', 'bin\\Runner.Worker.exe', 'bin\\RunnerService.exe', 'externals'",
		"if (-not (Test-Path \"$runner\\$f\")) { throw",
		"'.runner', '.credentials', '.credentials_rsaparams', '.service', '_diag', '_work'",
		"if (Test-Path \"$runner\\$f\") { throw",
		"Say 'OSVM-IMAGE-BUILD-OK'",
	)
	if !strings.Contains(specializedHelp, "C:\\actions-runner") || !strings.Contains(specializedHelp, "63 days") {
		t.Fatal("the help does not say the image ships a runner that ages")
	}
}

func TestSpecializedRefusesBadPlaceholdersEverywhere(t *testing.T) {
	curT = t
	// the Go side refuses bad placeholders before any script is produced
	if _, err := composeSpecialized("", "", "x", specializedHostname, specializedPlugins); err == nil {
		t.Fatal("no refusal")
	}
	saved := specializedHostname
	defer func() { specializedHostname = saved }()
	specializedHostname = "too-short"
	if _, err := specializedProvision(); err == nil {
		t.Fatal("specializedProvision accepted a short hostname")
	}
	if _, err := mediaFiles("e", "p", true); err == nil {
		t.Fatal("mediaFiles accepted a short hostname")
	}
	if err := (&winOpts{Specialized: true}).composeScript(); err == nil {
		t.Fatal("winOpts.composeScript accepted a short hostname")
	}
	if err := (&kvmOpts{Specialized: true}).composeScript(); err == nil {
		t.Fatal("kvmOpts.composeScript accepted a short hostname")
	}
	if err := (&winOpts{}).composeScript(); err != nil {
		t.Fatal(err)
	}
	if err := (&kvmOpts{}).composeScript(); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"image", "build", "windows", "kvm", "--iso=w.iso", "--out=o.qcow2", "--dry-run", "--virtio-iso=v.iso", "--specialized"},
		{cloudArg, "image", "build", "windows", "--network=n", "--security-group=g", "--iso=w.iso", "--dry-run", "--specialized"},
	} {
		if _, err := run(args...); err == nil {
			t.Fatalf("%v: a dry run accepted a short hostname", args)
		}
	}
}

// TestSpecializedBadPlaceholderErrorReachesTheUser pins the moved guard by
// value: composeScript's error is what both verbs return, with --dry-run or not.
func TestSpecializedBadPlaceholderErrorReachesTheUser(t *testing.T) {
	curT = t
	saved := specializedHostname
	defer func() { specializedHostname = saved }()
	specializedHostname = "too-short"
	for _, args := range [][]string{
		{"image", "build", "windows", "kvm", "--iso=w.iso", "--out=o.qcow2", "--dry-run", "--specialized"},
		{"image", "build", "windows", "kvm", "--iso=w.iso", "--out=o.qcow2", "--specialized"},
		{cloudArg, "image", "build", "windows", "--network=n", "--security-group=g", "--iso=w.iso", "--dry-run", "--specialized"},
		{cloudArg, "image", "build", "windows", "--network=n", "--security-group=g", "--iso=w.iso", "--specialized"},
	} {
		_, err := run(args...)
		if err == nil || !strings.Contains(err.Error(), "Hostname placeholder") {
			t.Fatalf("%v: error %v, want the Hostname placeholder refusal", args, err)
		}
	}
	// without --specialized the same bad placeholder is never looked at
	for _, args := range [][]string{
		{"image", "build", "windows", "kvm", "--iso=w.iso", "--out=o.qcow2", "--dry-run"},
		{cloudArg, "image", "build", "windows", "--network=n", "--security-group=g", "--iso=w.iso", "--dry-run"},
	} {
		if _, err := run(args...); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
	}
}

// TestDryRunOutputIsExact pins both dry runs, default and specialized, on both
// verbs: the answer file (and for --specialized the script) exactly, and for
// the KVM verb the qemu line after it.
func TestDryRunOutputIsExact(t *testing.T) {
	curT = t
	const edition = "Windows 11 Pro"
	script, err := specializedProvision()
	if err != nil {
		t.Fatal(err)
	}
	defAnswer := strings.ReplaceAll(unattendXML(edition, "PASSWORD"), "\r", "")
	specAnswer := specializedDryRunAnswer(edition, script)
	winArgs := []string{cloudArg, "image", "build", "windows", "--network=n", "--security-group=g", "--iso=w.iso", "--dry-run"}
	kvmArgs := []string{"image", "build", "windows", "kvm", "--iso=w.iso", "--out=o.qcow2", "--dry-run"}
	for _, c := range []struct {
		args []string
		want string
	}{{winArgs, defAnswer}, {append(append([]string{}, winArgs...), "--specialized"), specAnswer}} {
		got, err := run(c.args...)
		if err != nil || got != c.want {
			t.Fatalf("%v: dry run differs from the expected answer (err %v)", c.args, err)
		}
	}
	for _, c := range []struct {
		args []string
		want string
	}{{kvmArgs, defAnswer}, {append(append([]string{}, kvmArgs...), "--specialized"), specAnswer}} {
		got, err := run(c.args...)
		if err != nil || !strings.HasPrefix(got, c.want+"qemu-system-x86_64 ") {
			t.Fatalf("%v: dry run does not start with the expected answer then the qemu line (err %v)", c.args, err)
		}
		if rest := strings.TrimPrefix(got, c.want); strings.Count(rest, "\n") != 1 || !strings.HasSuffix(rest, "\n") {
			t.Fatalf("%v: the qemu line is not exactly one line: %q", c.args, rest)
		}
	}
}

// bootTree7z is a shell stand-in for 7z that "extracts" the boot files.
func bootTree7z(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell stand-in for 7z")
	}
	body := "#!/bin/sh\nfor a in \"$@\"; do case \"$a\" in -o*) d=${a#-o};; esac; done\n" +
		"mkdir -p \"$d/sources\" \"$d/efi/boot\" \"$d/efi/microsoft/boot\" \"$d/boot\"\n" +
		"for f in bootmgr.efi efi/boot/bootx64.efi efi/microsoft/boot/bcd boot/boot.sdi sources/boot.wim; do echo x > \"$d/$f\"; done\n"
	p := filepath.Join(t.TempDir(), "7z")
	if err := os.WriteFile(p, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestPrepareBootDiskSpecialized(t *testing.T) {
	curT = t
	d := t.TempDir()
	o := winOpts{ISO: "w.iso", Edition: "Windows Server 2025 SERVERSTANDARD", SevenZip: bootTree7z(t), WorkDir: d, Specialized: true}
	dst := filepath.Join(d, "boot.raw")
	var w bytes.Buffer
	if _, err := prepareBootDisk(t.Context(), o, dst, &w); err != nil {
		t.Fatalf("%v\n%s", err, w.String())
	}
	if _, err := os.Stat(answerISOPath(dst)); err != nil {
		t.Fatal("no answer ISO: ", err)
	}

	// a refused placeholder leaves no boot disk behind
	saved := specializedHostname
	defer func() { specializedHostname = saved }()
	specializedHostname = "too-short"
	dst2 := filepath.Join(d, "boot2.raw")
	if _, err := prepareBootDisk(t.Context(), o, dst2, &w); err == nil || !strings.Contains(err.Error(), "Hostname placeholder") {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(dst2); err == nil {
		t.Fatal("the boot disk of a refused build was left behind")
	}
}

func TestWriteAnswerISOSpecialized(t *testing.T) {
	curT = t
	p := filepath.Join(t.TempDir(), "a.iso")
	if err := writeAnswerISOFor(p, "Windows Server 2025 SERVERSTANDARD", true, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	saved := specializedHostname
	defer func() { specializedHostname = saved }()
	specializedHostname = "too-short"
	p2 := filepath.Join(t.TempDir(), "b.iso")
	if err := writeAnswerISOFor(p2, "e", true, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "Hostname placeholder") {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(p2); err == nil {
		t.Fatal("an answer ISO was written for a refused placeholder")
	}
}

func TestSpecializedBuildRefusesResume(t *testing.T) {
	curT = t
	_, err := run(cloudArg, "image", "build", "windows", "--network=n", "--security-group=g", "--iso=w.iso", "--specialized", "--resume-builder=x")
	if err == nil || !strings.Contains(err.Error(), "--specialized") {
		t.Fatalf("err = %v", err)
	}
}
