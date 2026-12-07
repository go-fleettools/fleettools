package main

import (
	"encoding/xml"
	"io"
	"strings"
	"testing"
)

func TestUnattendXMLIsWellFormed(t *testing.T) {
	doc := unattendXML("Windows 11 Pro", "pw")
	dec := xml.NewDecoder(strings.NewReader(doc))
	for {
		_, err := dec.Token()
		if err == io.EOF {
			return
		}
		if err != nil {
			t.Fatalf("answer file is not well-formed XML: %v", err)
		}
	}
}

func TestUnattendXMLContent(t *testing.T) {
	doc := unattendXML("Windows 11 Pro", "s3cret")
	for _, k := range labConfigBypass {
		if !strings.Contains(doc, "/v "+k+" ") {
			t.Errorf("missing LabConfig bypass %s", k)
		}
	}
	for _, want := range []string{genericProKeyValue, "<Value>Windows 11 Pro</Value>", firstLogonName, "<Value>s3cret</Value>"} {
		if !strings.Contains(doc, want) {
			t.Errorf("answer file lacks %q", want)
		}
	}
}

func TestUnattendXMLEscapesEdition(t *testing.T) {
	doc := unattendXML(`A<&"B`, "pw")
	if strings.Contains(doc, `A<&"B`) {
		t.Fatal("edition is not escaped")
	}
	if !strings.Contains(doc, "A&lt;&amp;") {
		t.Fatalf("escaped edition not found")
	}
	if strings.Contains(doc, genericProKeyValue) {
		t.Fatal("the generic Pro key must only go with the Pro edition")
	}
	dec := xml.NewDecoder(strings.NewReader(doc))
	for {
		if _, err := dec.Token(); err == io.EOF {
			break
		} else if err != nil {
			t.Fatalf("not well-formed: %v", err)
		}
	}
}

func TestRandomPassword(t *testing.T) {
	a, err := randomPassword(24)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := randomPassword(24)
	if len(a) != 24 || a == b {
		t.Fatalf("passwords %q %q", a, b)
	}
	if strings.ContainsAny(a, `<>&"'$`+"`") {
		t.Fatalf("password %q needs quoting", a)
	}
}

func TestProvisionScriptPrintsTheMarker(t *testing.T) {
	if !strings.Contains(provisionScript, buildMarker) {
		t.Fatalf("winprovision.ps1 never prints %q", buildMarker)
	}
}

func TestUnattendCreatesTheBuildAccount(t *testing.T) {
	doc := unattendXML("Windows 11 Pro", "pw")
	for _, want := range []string{"<LocalAccounts>", "<Name>" + buildUser + "</Name>", "<Group>Administrators</Group>", "<Username>" + buildUser + "</Username>"} {
		if !strings.Contains(doc, want) {
			t.Errorf("answer file lacks %q", want)
		}
	}
	if !strings.Contains(provisionScript, "net user "+buildUser+" /active:no") {
		t.Error("the provisioning script leaves the build account active")
	}
}

func TestProvisionScriptFollowsCloudbase(t *testing.T) {
	for _, want := range []string{"SetSetupComplete.cmd", "0e7fa42e0cbc0ce7657f85730b0c6cc7afc4087a3639df0ff51a721a0be19bd5", "CloudbaseInitSetup_1_1_8_x64.msi"} {
		if !strings.Contains(provisionScript, want) {
			t.Errorf("winprovision.ps1 lacks %q", want)
		}
	}
	if strings.Contains(provisionScript, "_Stable_") {
		t.Error("the cloudbase-init MSI must be pinned, not the moving stable URL")
	}
	if i, j := strings.Index(provisionScript, "SetSetupComplete.cmd"), strings.Index(provisionScript, "sysprep.exe"); i < 0 || j < 0 || i > j {
		t.Error("SetSetupComplete.cmd must run before sysprep")
	}
}

// Run 46305394801: sysprep was still removing Appx packages when a fixed
// 10-minute sleep expired and the script declared failure.
func TestProvisionScriptWaitsForSysprep(t *testing.T) {
	for _, want := range []string{"Start-Process", "sysprep still running after", "$sp.WaitForExit(60000)", "-ge 90"} {
		if !strings.Contains(provisionScript, want) {
			t.Errorf("winprovision.ps1 lacks %q", want)
		}
	}
	// Run 46662461965: sysprep said "Unable to parse command-line arguments"
	// for /unattend:"<path with spaces>"; the path now has no space, so the
	// argument string holds no quote at all.
	const argLine = `$spArgs = "/generalize /oobe /mode:vm /shutdown /unattend:$ua"`
	if !strings.Contains(provisionScript, argLine) {
		t.Errorf("winprovision.ps1 lacks %q", argLine)
	}
	if !strings.Contains(provisionScript, `$ua = 'C:\Windows\Temp\osvm-unattend.xml'`) {
		t.Error("the answer file must be copied to a path without spaces")
	}
	// The argument string and the path must need no quoting at all.
	// (checked on the script's own text, not on literals of this test)
	between := func(open, close string) string {
		i := strings.Index(provisionScript, open)
		if i < 0 {
			t.Fatalf("winprovision.ps1 lacks %q", open)
		}
		rest := provisionScript[i+len(open):]
		j := strings.Index(rest, close)
		if j < 0 {
			t.Fatalf("winprovision.ps1: no %q after %q", close, open)
		}
		return rest[:j]
	}
	if strings.ContainsAny(between(`$spArgs = "`, `"`), "\"'`") {
		t.Error("sysprep arguments must hold no quote character")
	}
	if strings.Contains(between(`$ua = '`, `'`), " ") {
		t.Error("the answer file path must hold no space")
	}
	for _, want := range []string{`Say "sysprep arguments: $spArgs"`, "Unable to parse"} {
		if !strings.Contains(provisionScript, want) {
			t.Errorf("winprovision.ps1 lacks %q", want)
		}
	}
	if strings.Contains(provisionScript, "/unattend:\"$cb\\conf\\Unattend.xml\"\n    Start-Sleep 600") {
		t.Error("sysprep must be waited for, not followed by a fixed sleep")
	}
}

func TestBuilderBlockDevices(t *testing.T) {
	bd := builderBlockDevices("root", "boot", "iso", "ans")
	if len(bd) != 4 {
		t.Fatalf("got %d devices", len(bd))
	}
	if bd[0].UUID != "root" || bd[0].BootIndex != 0 {
		t.Fatalf("root must be first with boot index 0: %+v", bd[0])
	}
	for _, d := range bd {
		if d.SourceType != "volume" {
			t.Errorf("%s: source %q, want a ready volume", d.UUID, d.SourceType)
		}
		if !d.DeleteOnTermination {
			t.Errorf("%s survives the builder", d.UUID)
		}
	}
}

func TestValidate(t *testing.T) {
	ok := winOpts{ISO: "x.iso", Edition: "e", Network: "n", Group: "g", Timeout: 1}
	if err := ok.validate(); err != nil {
		t.Fatal(err)
	}
	for name, mut := range map[string]func(*winOpts){
		"no iso":     func(o *winOpts) { o.ISO = "" },
		"no edition": func(o *winOpts) { o.Edition = "" },
		"no network": func(o *winOpts) { o.Network = "" },
		"no group":   func(o *winOpts) { o.Group = "" },
		"no timeout": func(o *winOpts) { o.Timeout = 0 },
	} {
		o := ok
		mut(&o)
		if o.validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	up := winOpts{ISO: "x.iso", Edition: "e", Timeout: 1, UploadOnly: true}
	if err := up.validate(); err != nil {
		t.Errorf("upload-only needs no network: %v", err)
	}
}

// The first-logon command must show a console and write to COM1 itself, and the
// specialize pass must announce itself on COM1, so a silent guest is told apart
// from one whose command never ran.
func TestUnattendXMLReportsOnCOM1(t *testing.T) {
	doc := unattendXML("Windows 11 Pro", "pw")
	for _, want := range []string{"-WindowStyle Normal", `\\.\COM1`, "OSVM: specialize pass", "<Description>", firstLogonName} {
		if !strings.Contains(doc, want) {
			t.Errorf("answer file lacks %q", want)
		}
	}
	// redirection first: "echo OSVM: 1>\\.\COM1" would read the 1 as a handle
	if !strings.Contains(provisionScript, `cmd.exe /c ">\\.\COM1 echo OSVM: $c"`) {
		t.Error("the provisioning script does not write COM1 through cmd echo")
	}
	if !strings.Contains(firstLogonScript, `'>\\.\COM1 echo OSVM: '`) {
		t.Error("the first-logon wrapper does not put the redirection first")
	}
	for name, s := range map[string]string{"script": provisionScript, "wrapper": firstLogonScript} {
		if !strings.Contains(s, `'[\r\n]'`) || !strings.Contains(s, `'[&|<>^%"]'`) {
			t.Errorf("%s does not blank quotes and line breaks in console messages", name)
		}
	}
	// no PowerShell write to COM1 anywhere: it was never shown to work
	for name, s := range map[string]string{"answer file": doc, "script": provisionScript} {
		if strings.Contains(s, "OpenWrite") || strings.Contains(s, "SerialPort 'COM1'") {
			t.Errorf("%s writes COM1 from PowerShell", name)
		}
	}
}

// The three markers, in the order a healthy guest shows them: specialize,
// SetupComplete (OOBE finished), first-logon pass (before PowerShell starts).
func TestUnattendXMLMarkers(t *testing.T) {
	doc := unattendXML("Windows 11 Pro", "pw")
	order := []string{"OSVM: specialize pass", "SetupComplete.cmd echo echo OSVM: setupcomplete^&gt;\\\\.\\COM1", "cmd.exe /c echo OSVM: firstlogon pass&gt;\\\\.\\COM1", "osvm provisioning"}
	last := -1
	for _, w := range order {
		i := strings.Index(doc, w)
		if i < 0 {
			t.Fatalf("answer file lacks %q", w)
		}
		if i < last {
			t.Errorf("%q is out of order", w)
		}
		last = i
	}
	if strings.Contains(doc, "pass>\\") {
		t.Error("an unescaped > in the answer file")
	}
}

// maxCommandLine is Microsoft's documented limit for a FirstLogonCommands or
// RunSynchronous command: "a string with a maximum length of 1024 characters"
// (microsoft-windows-shell-setup-firstlogoncommands-synchronouscommand-
// commandline). 980dfa3 shipped a ~1.5 KB line and Setup refused the answer
// file.
const maxCommandLine = 1024

func TestEveryCommandLineFitsTheDocumentedLimit(t *testing.T) {
	for name, doc := range map[string]string{
		"install answer file": unattendXML("Windows 11 Pro", "pw"),
		"clone answer file":   cloneUnattendXML(true),
	} {
		dec := xml.NewDecoder(strings.NewReader(doc))
		n := 0
		for {
			tok, err := dec.Token()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			se, ok := tok.(xml.StartElement)
			if !ok || (se.Name.Local != "CommandLine" && se.Name.Local != "Path") {
				continue
			}
			var s string
			if err := dec.DecodeElement(&s, &se); err != nil {
				t.Fatal(err)
			}
			n++
			if len(s) > maxCommandLine {
				t.Errorf("%s: %s of %d characters exceeds %d: %.80s...", name, se.Name.Local, len(s), maxCommandLine, s)
			}
		}
		if n < 3 {
			t.Fatalf("%s: only %d command lines found: the test reads nothing", name, n)
		}
	}
}

func TestFirstLogonWrapperIsOnTheMedia(t *testing.T) {
	for _, want := range []string{"osvm-provision.ps1", "provisioning script exit code", `\\.\COM1`, "Select-Object -Last 12"} {
		if !strings.Contains(firstLogonScript, want) {
			t.Errorf("first-logon wrapper lacks %q", want)
		}
	}
}

func TestFirstLogonWrapperReportsNonZeroExit(t *testing.T) {
	if !strings.Contains(firstLogonScript, `if ($rc -ne 0) { Com ('FAILED: provisioning script exit code ' + $rc) }`) {
		t.Error("a non-zero provisioning exit code is not reported as FAILED")
	}
}

// The specialize pass excludes C:\ from Defender; the image must not keep it:
// removal and verification come after the last install and before the marker
// and sysprep, and the script never adds an exclusion (AMSI).
func TestProvisionScriptRemovesDefenderExclusionBeforeSysprep(t *testing.T) {
	marker := strings.Index(provisionScript, "Say 'OSVM-IMAGE-BUILD-OK'")
	sysprep := strings.Index(provisionScript, "sysprep.exe")
	if marker < 0 || sysprep < 0 || marker > sysprep {
		t.Fatal("marker or sysprep not found in order")
	}
	last := -1
	first := strings.Index(provisionScript, `Remove-MpPreference -ExclusionPath 'C:\'`)
	if first < 0 || first > marker {
		t.Fatal("the exclusion removal is missing or after the marker")
	}
	// PowerShell 5.1 under 'Stop': a redirected native stderr line terminates
	// the script, and reg.exe errors exactly when the removal worked.
	block := provisionScript[first:marker]
	for _, bad := range []string{"2>", "reg delete", "reg query", "reg.exe"} {
		if strings.Contains(block, bad) {
			t.Errorf("the Defender block holds %q: use registry cmdlets", bad)
		}
	}
	if strings.Contains(block, "FAILED:") {
		t.Error("the catch block adds FAILED:, the throw must not")
	}
	for _, want := range []string{
		`Remove-MpPreference -ExclusionPath 'C:\'`,
		`Remove-ItemProperty -Path $k -Name 'C:\' -ErrorAction SilentlyContinue`,
		`(Get-MpPreference).ExclusionPath -contains 'C:\') { throw 'Defender still excludes C:\ (Get-MpPreference)' }`,
		`Get-ItemProperty -Path $k -Name 'C:\' -ErrorAction SilentlyContinue)) { throw 'Defender still excludes C:\ (registry)' }`,
	} {
		i := strings.Index(provisionScript, want)
		if i < 0 {
			t.Fatalf("winprovision.ps1 lacks %q", want)
		}
		if i < last || i > marker {
			t.Errorf("%q is out of order or after the marker", want)
		}
		last = i
	}
	if strings.Contains(provisionScript, "Add-MpPreference") {
		t.Error("the script must never add a Defender exclusion")
	}
}

// Run 46256498375: AMSI blocked the provisioning script as malicious content.
// The Defender exclusion is Setup's job (specialize), not the script's.
func TestDefenderExclusionIsSetBySetupNotByTheScript(t *testing.T) {
	if strings.Contains(provisionScript, "Add-MpPreference") {
		t.Error("the provisioning script asks Defender for an exclusion itself: AMSI blocked it for that")
	}
	if !strings.Contains(unattendXML("Windows 11 Pro", "pw"), `Windows Defender\Exclusions\Paths`) {
		t.Error("the answer file does not set the Defender exclusion")
	}
}

// Run 46270302698: the host's silence bound fired inside a slow Go install. An
// installer must be waited on with a heartbeat on COM1, not an opaque -Wait.
func TestInstallersHeartbeatWhileTheyRun(t *testing.T) {
	if strings.Contains(provisionScript, "-Wait") {
		t.Error("the provisioning script waits on an installer with -Wait: the console goes silent")
	}
	if strings.Count(provisionScript, "Wait-Process-Say $p") != 2 || !strings.Contains(provisionScript, "still running after") {
		t.Error("Install-Exe and Install-Msi must both report progress while they wait")
	}
}

// Run 46290231186: the first, unretried Invoke-RestMethod ended the build with
// "The underlying connection was closed". Every network call retries.
func TestProvisionNetworkCallsRetry(t *testing.T) {
	if n := strings.Count(provisionScript, "Invoke-RestMethod"); n != 2 {
		t.Errorf("Invoke-RestMethod appears %d times: only Rest (twice, with and without headers) may call it", n)
	}
	if strings.Count(provisionScript, "Rest '") != 2 || !strings.Contains(provisionScript, "request retry") {
		t.Error("the Git and Go release lookups must go through the retrying Rest")
	}
}

// F4: with debug on, cloudbase-init logs the userdata (a runner registration
// token) to COM1, and COM1 is the Nova console log anyone with read access sees.
func TestProvisionScriptTurnsCloudbaseDebugOff(t *testing.T) {
	for _, want := range []string{`cloudbase-init.conf`, `'debug=false'`, `'cloudbase-init debug is still on'`, `LOGGINGSERIALPORTNAME=COM1`} {
		if !strings.Contains(provisionScript, want) {
			t.Errorf("winprovision.ps1 lacks %q", want)
		}
	}
	rewrite := strings.Index(provisionScript, `'debug=false'`)
	sysprep := strings.Index(provisionScript, "/generalize")
	if rewrite < 0 || sysprep < 0 || rewrite > sysprep {
		t.Errorf("debug is turned off at %d, after sysprep at %d", rewrite, sysprep)
	}
}
