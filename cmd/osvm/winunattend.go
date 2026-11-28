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

// firstLogonCommand is what Windows runs at the first logon (Microsoft's
// FirstLogonCommands reference: it runs after logon, before the desktop, as
// the elevated administrator, and a command's window is the command's own).
// It opens a visible console (-WindowStyle Normal) and writes every step to
// COM1 through `cmd /c echo ...>\\.\COM1`, the form that reached the host from
// the specialize pass in run 46121232483 (PowerShell's own COM1 write is not
// used: it was never shown to work). A first command (firstLogonMarker) does
// the same before PowerShell starts, so a PowerShell that fails to launch is
// told apart from a first-logon pass that never ran. Written XML-escaped.
const firstLogonCommand = `powershell.exe -NoProfile -ExecutionPolicy Bypass -WindowStyle Normal -Command "` +
	`function Com($m) { Write-Host $m; $m = $m -replace '[&amp;|&lt;&gt;^%]', ' '; try { cmd.exe /c ('echo OSVM: ' + $m + '&gt;\\.\COM1') | Out-Null } catch { } }; ` +
	`Com 'firstlogon command started'; $found = $false; ` +
	`foreach ($d in Get-PSDrive -PSProvider FileSystem) { Com ('drive ' + $d.Root); $p = Join-Path $d.Root '` + provisionName + `'; ` +
	`if (Test-Path $p) { $found = $true; Com ('running ' + $p); ` +
	`try { Copy-Item $p C:\` + provisionName + ` -Force; $o = (&amp; powershell.exe -NoProfile -ExecutionPolicy Bypass -File C:\` + provisionName + ` 2&gt;&amp;1 | Out-String); $rc = $LASTEXITCODE; ` +
	`Com ('provisioning script exit code ' + $rc); foreach ($l in (($o -split [char]10) | Select-Object -Last 12)) { Com ('script: ' + $l.Trim()) }; ` +
	`if (Test-Path C:\osvm-provision.log) { foreach ($l in (Get-Content C:\osvm-provision.log -Tail 6)) { Com ('log: ' + $l) } } else { Com 'no C:\osvm-provision.log: the script never reached its first line' } } ` +
	`catch { Com ('FAILED: provisioning script threw: ' + $_) }; break } }; ` +
	`if (-not $found) { Com ('FAILED: ` + provisionName + ` is on no drive') } else { Com 'provisioning script returned' }"`

// firstLogonMarker is the first FirstLogonCommands entry: one cmd.exe line on
// COM1, no PowerShell involved.
const firstLogonMarker = `cmd.exe /c echo OSVM: firstlogon pass&gt;\\.\COM1`

// setupCompleteWriter runs in the specialize pass and writes a SetupComplete.cmd
// that puts "OSVM: setupcomplete" on COM1: Windows runs that file when OOBE has
// finished, so the line says whether OOBE got there. (The provisioning script
// later replaces the file with cloudbase-init's.) The redirect comes first so no
// space ends up in the device name; ^&gt; keeps the redirect for the file's text.
const setupCompleteWriter = `cmd.exe /c md %WINDIR%\Setup\Scripts &amp; &gt;%WINDIR%\Setup\Scripts\SetupComplete.cmd echo echo OSVM: setupcomplete^&gt;\\.\COM1`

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
        <RunSynchronousCommand wcm:action="add"><Order>3</Order><Path>` + setupCompleteWriter + `</Path></RunSynchronousCommand>
      </RunSynchronous>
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
