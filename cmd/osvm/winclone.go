package main

import (
	"strings"
)

// cloneUnattendName is the clone answer file's name on the provisioning media:
// the first-logon wrapper copies it to C:\ and the provisioning script hands it
// to sysprep (/unattend) and registers it for the specialize pass of every clone.
const cloneUnattendName = "osvm-clone-unattend.xml"

// The markers a clone prints on COM1. The clone gate (finishBuild) and
// windows-boot-report read them from the Nova console log; the first three are
// written by the answer file / SetupComplete.cmd, the last by the userdata the
// gate boots the clone with.
const (
	cloneMarkSpecializeBegin = "clone-specialize-begin"
	cloneMarkSpecializeEnd   = "clone-specialize-end"
	cloneMarkSetupComplete   = "clone-setupcomplete"
	cloneMarkRunnerReady     = "clone-runner-ready"
)

// cloneGateMarkers is the order a healthy first boot prints them in.
var cloneGateMarkers = []string{cloneMarkSpecializeBegin, cloneMarkSpecializeEnd, cloneMarkSetupComplete, cloneMarkRunnerReady}

// cloudbaseInitDir is where the pinned cloudbase-init MSI installs; the clone
// answer file runs it by absolute path (cloudbase's own file uses an MSI
// property, %INSTALLDIR%, that only its installer expands).
const cloudbaseInitDir = `C:\Program Files\Cloudbase Solutions\Cloudbase-Init\`

// cloneSpecializeCommand is cloudbase's own specialize command (its installer's
// Unattend.xml, RunSynchronous Order 1) with the path written out: cloudbase-init
// runs once in the specialize pass with its unattend configuration, and its exit
// code tells Setup whether to reboot (1: yes, 2: no; WillReboot=OnRequest).
// Written XML-escaped.
const cloneSpecializeCommand = `cmd.exe /c ""` + cloudbaseInitDir + `Python\Scripts\cloudbase-init.exe" --config-file "` +
	cloudbaseInitDir + `conf\cloudbase-init-unattend.conf" &amp;&amp; exit 1 || exit 2"`

// cloneMarkerCommand echoes one COM1 line (the same device form the build's
// markers use). Written XML-escaped.
func cloneMarkerCommand(mark string) string {
	return `cmd.exe /c echo OSVM: ` + mark + `&gt;\\.\COM1`
}

// cloneUnattendXML is the answer file sysprep generalizes the golden image with
// and every clone's specialize and oobeSystem passes then read. It is
// cloudbase-init's own answer file (generalize PersistAllDeviceInstalls, the
// OOBE page skips, the specialize command; read from its installer, Unattend.xml)
// with additions, each from the Microsoft unattend reference:
//   - HideOnlineAccountScreens and HideWirelessSetupInOOBE (OOBE pages whose
//     only effect on a clone is time; both read, oobeSystem pass)
//   - Microsoft-Windows-International-Core with en-US (the component holds the
//     system and user language and input locale settings), so OOBE never asks
//   - with vmMode, OOBE\VMModeOptimizations: SkipAdministratorProfileRemoval,
//     SkipNotifyUILanguageChange, SkipWinREInitialization (oobeSystem; "You must
//     specify /mode:vm during sysprep to fully enable this setting")
//   - COM1 markers around the cloudbase-init command, to time the specialize pass.
//
// It carries no account and no password: cloudbase-init sets the Administrator
// password from the instance's metadata on each clone.
func cloneUnattendXML(vmMode bool) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="utf-8"?>
<unattend xmlns="urn:schemas-microsoft-com:unattend" xmlns:wcm="http://schemas.microsoft.com/WMIConfig/2002/State">
  <settings pass="generalize">
    <component name="Microsoft-Windows-PnpSysprep" processorArchitecture="amd64" publicKeyToken="31bf3856ad364e35" language="neutral" versionScope="nonSxS">
      <PersistAllDeviceInstalls>true</PersistAllDeviceInstalls>
    </component>
  </settings>
  <settings pass="specialize">
    <component name="Microsoft-Windows-Deployment" processorArchitecture="amd64" publicKeyToken="31bf3856ad364e35" language="neutral" versionScope="nonSxS">
      <RunSynchronous>
        <RunSynchronousCommand wcm:action="add"><Order>1</Order><Path>` + cloneMarkerCommand(cloneMarkSpecializeBegin) + `</Path></RunSynchronousCommand>
        <RunSynchronousCommand wcm:action="add"><Order>2</Order><Path>` + cloneSpecializeCommand + `</Path><WillReboot>OnRequest</WillReboot></RunSynchronousCommand>
        <RunSynchronousCommand wcm:action="add"><Order>3</Order><Path>` + cloneMarkerCommand(cloneMarkSpecializeEnd) + `</Path></RunSynchronousCommand>
      </RunSynchronous>
    </component>
  </settings>
  <settings pass="oobeSystem">
    <component name="Microsoft-Windows-Shell-Setup" processorArchitecture="amd64" publicKeyToken="31bf3856ad364e35" language="neutral" versionScope="nonSxS">
      <OOBE>
        <HideEULAPage>true</HideEULAPage>
        <HideOnlineAccountScreens>true</HideOnlineAccountScreens>
        <HideWirelessSetupInOOBE>true</HideWirelessSetupInOOBE>
        <NetworkLocation>Work</NetworkLocation>
        <ProtectYourPC>1</ProtectYourPC>
        <SkipMachineOOBE>true</SkipMachineOOBE>
        <SkipUserOOBE>true</SkipUserOOBE>
`)
	if vmMode {
		b.WriteString(`        <VMModeOptimizations>
          <SkipAdministratorProfileRemoval>true</SkipAdministratorProfileRemoval>
          <SkipNotifyUILanguageChange>true</SkipNotifyUILanguageChange>
          <SkipWinREInitialization>true</SkipWinREInitialization>
        </VMModeOptimizations>
`)
	}
	b.WriteString(`      </OOBE>
    </component>
    <component name="Microsoft-Windows-International-Core" processorArchitecture="amd64" publicKeyToken="31bf3856ad364e35" language="neutral" versionScope="nonSxS">
      <InputLocale>en-US</InputLocale><SystemLocale>en-US</SystemLocale><UILanguage>en-US</UILanguage><UserLocale>en-US</UserLocale>
    </component>
  </settings>
</unattend>
`)
	return b.String()
}

// buildMediaFiles is what the provisioning media carries besides the boot
// files: the build's answer file and the scripts and clone answer file it runs.
func buildMediaFiles(edition, password string) map[string][]byte {
	return map[string][]byte{
		"autounattend.xml": []byte(unattendXML(edition, password)),
		provisionName:      []byte(provisionScript),
		firstLogonName:     []byte(firstLogonScript),
		cloneUnattendName:  []byte(cloneUnattendXML(true)),
	}
}
