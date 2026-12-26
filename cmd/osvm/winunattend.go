package main

import (
	"crypto/rand"
	_ "embed"
	"encoding/xml"
	"fmt"
	"math/big"
	"strings"
)

//go:embed winprovision.ps1
var provisionScript string

// provisionName is where the answer file finds the provisioning script: the
// root of the boot disk, whichever drive letter Windows gives that disk.
const provisionName = "osvm-provision.ps1"

//go:embed winfirstlogon.ps1
var firstLogonScript string

// firstLogonName is the wrapper's name on the provisioning media.
const firstLogonName = "osvm-firstlogon.ps1"

//go:embed winfirstlogon.cmd
var firstLogonLauncher string

// firstLogonLauncherName is the launcher's name on the provisioning media.
const firstLogonLauncherName = "osvm-firstlogon.cmd"

// firstLogonLauncherFile is the launcher as it goes on the media: cmd.exe
// wants CRLF line ends (with bare LF its label search can miss a label).
func firstLogonLauncherFile() []byte {
	return []byte(strings.ReplaceAll(strings.ReplaceAll(firstLogonLauncher, "\r\n", "\n"), "\n", "\r\n"))
}

// firstLogonCommand is what Windows runs at the first logon (Microsoft's
// FirstLogonCommands reference: it runs after logon, before the desktop, as
// the elevated administrator). The CommandLine is capped at 1024 characters
// (microsoft-windows-shell-setup-firstlogoncommands-synchronouscommand-
// commandline: "a string with a maximum length of 1024 characters"); the
// 1.5 KB inline wrapper of 980dfa3 exceeded it and Setup refused the answer
// file ("Windows could not complete the installation"). So it only finds
// the launcher on the media (winfirstlogon.cmd) and runs it. It looks for
// about two minutes, in case the media's drive appears late, and then says on
// COM1 that it found nothing: the PowerShell loop it replaces ended without a
// word. Written XML-escaped.
const firstLogonCommand = `cmd.exe /c (for /l %i in (1,1,24) do @(for %d in (C D E F G H I J K L) do ` +
	`@if exist %d:\` + firstLogonLauncherName + ` (call %d:\` + firstLogonLauncherName + ` &amp; exit)) &amp; ping -n 6 127.0.0.1 &gt;nul) ` +
	`&amp; &gt;\\.\COM1 echo OSVM: FAILED: no drive from C to L holds ` + firstLogonLauncherName

// firstLogonMarker is the first FirstLogonCommands entry: one cmd.exe line on
// COM1, no PowerShell involved.
const firstLogonMarker = `cmd.exe /c echo OSVM: firstlogon pass&gt;\\.\COM1`

// setupCompleteWriter runs in the specialize pass and writes a SetupComplete.cmd
// that puts "OSVM: setupcomplete" on COM1: Windows runs that file when OOBE has
// finished, so the line says whether OOBE got there. (The provisioning script
// later replaces the file with cloudbase-init's.) The redirect comes first so no
// space ends up in the device name; ^&gt; keeps the redirect for the file's text.
const setupCompleteWriter = `cmd.exe /c md %WINDIR%\Setup\Scripts &amp; &gt;%WINDIR%\Setup\Scripts\SetupComplete.cmd echo echo OSVM: setupcomplete^&gt;\\.\COM1`

// defenderExcludeRoot makes Defender skip C:\ on this throwaway build machine,
// set by Setup's specialize pass before any PowerShell runs. In run
// 46256498375 PowerShell answered "This script contains malicious content and
// has been blocked by your antivirus software" (ScriptContainedMaliciousContent)
// and the provisioning script never ran. The script used to ask for the same
// exclusion itself (Add-MpPreference -ExclusionPath C:\), a pattern that
// malware uses. Written XML-escaped (no characters to escape here).
const defenderExcludeRoot = `reg add "HKLM\SOFTWARE\Microsoft\Windows Defender\Exclusions\Paths" /v C:\ /t REG_DWORD /d 0 /f`

// labConfigBypass are the Windows 11 Setup hardware checks a CI builder does
// not need to pass: Setup itself is told so in WinPE, before it looks.
var labConfigBypass = []string{"BypassTPMCheck", "BypassSecureBootCheck", "BypassRAMCheck", "BypassCPUCheck", "BypassStorageCheck"}

// buildUser is the local administrator the build logs on as. On a client SKU
// the built-in Administrator is disabled, so (as in cloudbase's
// UnattendTemplate.xml, "needed on a client OS") the answer file creates a
// LocalAccount for the AutoLogon; provisioning deactivates it before sysprep.
const buildUser = "osvmbuild"

// genericProKey is Microsoft's published generic installation key for Windows
// 11 Pro. It only selects the edition and skips Setup's product-key page: it
// does not activate, and the system stays unactivated.
const genericProKeyValue = "VK7JG-NPHTM-C97JM-9MPGT-3V66T"

func genericProKey(edition string) string {
	if edition == "Windows 11 Pro" {
		return genericProKeyValue
	}
	return ""
}

func xmlEscape(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

// randomPassword returns n characters from an alphabet that needs no XML or
// shell quoting. The builder's Administrator password lives only in the answer
// file on a disk that is deleted after the build, and sysprep'd images get a
// fresh one from cloudbase-init.
func randomPassword(n int) (string, error) {
	const alphabet = "abcdefghijkmnopqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	b := make([]byte, n)
	for i := range b {
		k, err := rand.Int(rand.Reader, big.NewInt(int64(len(alphabet))))
		if err != nil {
			return "", err
		}
		b[i] = alphabet[k.Int64()]
	}
	return string(b), nil
}

// unattendXML is the answer file: it bypasses the Windows 11 hardware checks,
// partitions disk 0 (GPT: ESP, MSR, Windows), installs the named edition with
// no product key (the system stays unactivated), skips OOBE and its network
// requirement, logs Administrator on once and runs the provisioning script.
func unattendXML(edition, password string) string {
	return unattendXMLFor(edition, password, false)
}

// unattendXMLFor is unattendXML; specialized leaves out the specialize pass's
// SetupComplete.cmd writer: a specialized image never runs Setup again, and
// must not carry that file.
func unattendXMLFor(edition, password string, specialized bool) string {
	specialize := `        <RunSynchronousCommand wcm:action="add"><Order>3</Order><Path>` + setupCompleteWriter + `</Path></RunSynchronousCommand>
        <RunSynchronousCommand wcm:action="add"><Order>4</Order><Path>` + defenderExcludeRoot + `</Path></RunSynchronousCommand>      </RunSynchronous>`
	if specialized {
		specialize = `        <RunSynchronousCommand wcm:action="add"><Order>3</Order><Path>` + defenderExcludeRoot + `</Path></RunSynchronousCommand>
      </RunSynchronous>`
	}
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="utf-8"?>
<unattend xmlns="urn:schemas-microsoft-com:unattend" xmlns:wcm="http://schemas.microsoft.com/WMIConfig/2002/State">
  <settings pass="windowsPE">
    <component name="Microsoft-Windows-International-Core-WinPE" processorArchitecture="amd64" publicKeyToken="31bf3856ad364e35" language="neutral" versionScope="nonSxS">
      <SetupUILanguage><UILanguage>en-US</UILanguage></SetupUILanguage>
      <InputLocale>en-US</InputLocale><SystemLocale>en-US</SystemLocale><UILanguage>en-US</UILanguage><UserLocale>en-US</UserLocale>
    </component>
    <component name="Microsoft-Windows-Setup" processorArchitecture="amd64" publicKeyToken="31bf3856ad364e35" language="neutral" versionScope="nonSxS">
      <RunSynchronous>
`)
	for i, k := range labConfigBypass {
		fmt.Fprintf(&b, "        <RunSynchronousCommand wcm:action=\"add\"><Order>%d</Order><Path>reg add HKLM\\SYSTEM\\Setup\\LabConfig /v %s /t REG_DWORD /d 1 /f</Path></RunSynchronousCommand>\n", i+1, k)
	}
	b.WriteString(`      </RunSynchronous>
      <DiskConfiguration>
        <Disk wcm:action="add">
          <DiskID>0</DiskID>
          <WillWipeDisk>true</WillWipeDisk>
          <CreatePartitions>
            <CreatePartition wcm:action="add"><Order>1</Order><Type>EFI</Type><Size>100</Size></CreatePartition>
            <CreatePartition wcm:action="add"><Order>2</Order><Type>MSR</Type><Size>16</Size></CreatePartition>
            <CreatePartition wcm:action="add"><Order>3</Order><Type>Primary</Type><Extend>true</Extend></CreatePartition>
          </CreatePartitions>
          <ModifyPartitions>
            <ModifyPartition wcm:action="add"><Order>1</Order><PartitionID>1</PartitionID><Format>FAT32</Format><Label>System</Label></ModifyPartition>
            <ModifyPartition wcm:action="add"><Order>2</Order><PartitionID>2</PartitionID></ModifyPartition>
            <ModifyPartition wcm:action="add"><Order>3</Order><PartitionID>3</PartitionID><Format>NTFS</Format><Label>Windows</Label><Letter>C</Letter></ModifyPartition>
          </ModifyPartitions>
        </Disk>
      </DiskConfiguration>
      <ImageInstall>
        <OSImage>
          <InstallFrom><MetaData wcm:action="add"><Key>/IMAGE/NAME</Key><Value>`)
	b.WriteString(xmlEscape(edition))
	b.WriteString(`</Value></MetaData></InstallFrom>
          <InstallTo><DiskID>0</DiskID><PartitionID>3</PartitionID></InstallTo>
        </OSImage>
      </ImageInstall>
      <UserData>
        <AcceptEula>true</AcceptEula>
        <ProductKey><Key>` + genericProKey(edition) + `</Key><WillShowUI>Never</WillShowUI></ProductKey>
      </UserData>
    </component>
  </settings>
  <settings pass="specialize">
    <component name="Microsoft-Windows-Deployment" processorArchitecture="amd64" publicKeyToken="31bf3856ad364e35" language="neutral" versionScope="nonSxS">
      <RunSynchronous>
        <RunSynchronousCommand wcm:action="add"><Order>1</Order><Path>reg add HKLM\SOFTWARE\Microsoft\Windows\CurrentVersion\OOBE /v BypassNRO /t REG_DWORD /d 1 /f</Path></RunSynchronousCommand>
        <RunSynchronousCommand wcm:action="add"><Order>2</Order><Path>cmd.exe /c echo OSVM: specialize pass&gt;\\.\COM1</Path></RunSynchronousCommand>
` + specialize + `
    </component>
  </settings>
  <settings pass="oobeSystem">
    <component name="Microsoft-Windows-Shell-Setup" processorArchitecture="amd64" publicKeyToken="31bf3856ad364e35" language="neutral" versionScope="nonSxS">
      <OOBE>
        <HideEULAPage>true</HideEULAPage>
        <HideLocalAccountScreen>true</HideLocalAccountScreen>
        <HideOnlineAccountScreens>true</HideOnlineAccountScreens>
        <HideWirelessSetupInOOBE>true</HideWirelessSetupInOOBE>
        <ProtectYourPC>3</ProtectYourPC>
        <SkipMachineOOBE>true</SkipMachineOOBE>
        <SkipUserOOBE>true</SkipUserOOBE>
      </OOBE>
      <TimeZone>UTC</TimeZone>
      <UserAccounts>
        <AdministratorPassword><Value>`)
	b.WriteString(xmlEscape(password))
	b.WriteString(`</Value><PlainText>true</PlainText></AdministratorPassword>
        <LocalAccounts>
          <LocalAccount wcm:action="add">
            <Password><Value>`)
	b.WriteString(xmlEscape(password))
	b.WriteString(`</Value><PlainText>true</PlainText></Password>
            <Name>` + buildUser + `</Name>
            <Group>Administrators</Group>
          </LocalAccount>
        </LocalAccounts>
      </UserAccounts>
      <AutoLogon>
        <Enabled>true</Enabled>
        <LogonCount>3</LogonCount>
        <Username>` + buildUser + `</Username>
        <Password><Value>`)
	b.WriteString(xmlEscape(password))
	b.WriteString(`</Value><PlainText>true</PlainText></Password>
      </AutoLogon>
      <FirstLogonCommands>
        <SynchronousCommand wcm:action="add"><Order>1</Order><Description>osvm first-logon marker</Description><CommandLine>` + firstLogonMarker + `</CommandLine></SynchronousCommand>
        <SynchronousCommand wcm:action="add"><Order>2</Order><Description>osvm provisioning</Description><CommandLine>` + firstLogonCommand + `</CommandLine></SynchronousCommand>
      </FirstLogonCommands>
    </component>
  </settings>
</unattend>
`)
	return b.String()
}
