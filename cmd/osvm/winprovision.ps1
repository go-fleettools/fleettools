# osvm image-build-windows: first-logon provisioning, run once by autounattend.xml.
# Progress goes to COM1 so `osvm` can read it from the Nova console log; the
# last step prints the marker and generalizes the image. On any failure the
# machine stays up (no marker, no sysprep) so the build times out, never
# publishing a half-built image.
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
[Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12

function Say($m) {
    Add-Content -Path C:\osvm-provision.log -Value $m
    Write-Host $m
    # cmd /c ">\\.\COM1 echo ...": same device as the form that reached the host from the specialize
    # pass of run 46121232483 (the first-logon command writes the same way);
    # shell metacharacters are blanked so a message cannot inject a command
    # (redirection first: a message ending in a digit would read as a handle)
    $c = $m -replace '[&|<>^%"]', ' ' -replace '[\r\n]', ' '
    try { cmd.exe /c ">\\.\COM1 echo OSVM: $c" | Out-Null } catch { }
}

# Rest: a REST call with the same retries as Fetch. Run 46290231186 died
# on the first, unretried call (api.github.com) with "The underlying connection
# was closed" four minutes after "git": the guest network is not ready or flaky
# for a while after logon, and one failure ended a two-hour build.
function Rest($url, $headers) {
    for ($i = 1; $i -le 10; $i++) {
        try {
            if ($headers) { return Invoke-RestMethod -UseBasicParsing -Uri $url -Headers $headers }
            return Invoke-RestMethod -UseBasicParsing -Uri $url
        } catch { Say "request retry $i of ${url}: $_"; Start-Sleep 15 }
    }
    throw "request failed: $url"
}

function Fetch($url, $out) {
    for ($i = 1; $i -le 10; $i++) {
        try { Invoke-WebRequest -UseBasicParsing -Uri $url -OutFile $out; return } catch { Say "download retry $i of ${url}: $_"; Start-Sleep 5 }
    }
    throw "download failed: $url"
}

# Wait for an installer while telling the host every minute that it is still
# running: the host bounds the console's silence (run 46270302698 ended at the
# 20-minute bound inside a slow Go install, with the disk still growing).
function Wait-Process-Say($p, $what) {
    $n = 0
    while (-not $p.WaitForExit(60000)) { $n++; Say "$what still running after $n min" }
    $p.WaitForExit()
}

function Install-Exe($path, $argList) {
    $p = Start-Process -FilePath $path -ArgumentList $argList -PassThru
    Wait-Process-Say $p (Split-Path $path -Leaf)
    if ($p.ExitCode -ne 0) { throw "$path exited $($p.ExitCode)" }
}

function Install-Msi($path, $props) {
    $log = "C:\osvm-msi-$([IO.Path]::GetFileNameWithoutExtension($path)).log"
    $p = Start-Process -FilePath msiexec.exe -ArgumentList (@('/i', "`"$path`"", '/qn', '/norestart', '/l*v', "`"$log`"") + $props) -PassThru
    Wait-Process-Say $p (Split-Path $path -Leaf)
    if ($p.ExitCode -ne 0 -and $p.ExitCode -ne 3010) { throw "msiexec $path exited $($p.ExitCode), see $log" }
}

try {
    Say 'provision start'
    $work = 'C:\osvm-work'
    New-Item -ItemType Directory -Force -Path $work | Out-Null

    # A CI machine is not a desktop: no sleep, no automatic updates (a Store or
    # Windows update between install and sysprep makes generalize fail).
    powercfg /change standby-timeout-ac 0 | Out-Null
    powercfg /change monitor-timeout-ac 0 | Out-Null
    reg add 'HKLM\SOFTWARE\Policies\Microsoft\Windows\WindowsUpdate\AU' /v NoAutoUpdate /t REG_DWORD /d 1 /f | Out-Null
    reg add 'HKLM\SOFTWARE\Policies\Microsoft\WindowsStore' /v AutoDownload /t REG_DWORD /d 2 /f | Out-Null
    # (the Defender exclusion and policy are set by the answer file's specialize
    # pass: asking for them from here is what AMSI blocked the script for)

    Say 'git'
    $rel = Rest 'https://api.github.com/repos/git-for-windows/git/releases/latest' @{ 'User-Agent' = 'osvm' }
    $asset = $rel.assets | Where-Object { $_.name -match '^Git-[0-9.]+-64-bit\.exe$' } | Select-Object -First 1
    if (-not $asset) { throw 'no Git for Windows 64-bit installer in the latest release' }
    Fetch $asset.browser_download_url "$work\git.exe"
    Install-Exe "$work\git.exe" '/VERYSILENT /NORESTART /SUPPRESSMSGBOXES /NOCANCEL /SP-'

    Say 'go'
    $rels = Rest 'https://go.dev/dl/?mode=json' $null
    $file = ($rels | Where-Object { $_.stable } | Select-Object -First 1).files | Where-Object { $_.os -eq 'windows' -and $_.arch -eq 'amd64' -and $_.kind -eq 'installer' } | Select-Object -First 1
    if (-not $file) { throw 'no Go windows-amd64 installer in the newest stable release' }
    Fetch "https://go.dev/dl/$($file.filename)" "$work\$($file.filename)"
    $got = (Get-FileHash -Algorithm SHA256 "$work\$($file.filename)").Hash.ToLower()
    if ($got -ne $file.sha256) { throw "go sha256 $got is not the published $($file.sha256)" }
    Install-Msi "$work\$($file.filename)" @()

    Say 'cloudbase-init'
    # pinned: a new stable release is adopted by changing this version and hash
    $cbSha = '0e7fa42e0cbc0ce7657f85730b0c6cc7afc4087a3639df0ff51a721a0be19bd5'
    Fetch 'https://cloudbase.it/downloads/CloudbaseInitSetup_1_1_8_x64.msi' "$work\cloudbase-init.msi"
    $got = (Get-FileHash -Algorithm SHA256 "$work\cloudbase-init.msi").Hash.ToLower()
    if ($got -ne $cbSha) { throw "cloudbase-init sha256 $got is not the pinned $cbSha" }
    Install-Msi "$work\cloudbase-init.msi" @('USERNAME=Administrator', 'LOGGINGSERIALPORTNAME=COM1')

    $env:Path = [Environment]::GetEnvironmentVariable('Path', 'Machine')
    Say ((& git --version) -join ' ')
    Say ((& go version) -join ' ')
    $cb = 'C:\Program Files\Cloudbase Solutions\Cloudbase-Init'
    if (-not (Test-Path "$cb\conf\Unattend.xml")) { throw 'cloudbase-init Unattend.xml is missing' }
    if (-not (Get-Service cloudbase-init -ErrorAction SilentlyContinue)) { throw 'cloudbase-init service is missing' }

    # debug=true plus the COM1 log would print the multipart userdata (a runner
    # registration token) on the Nova console log: the installer's debug is turned off.
    $conf = "$cb\conf\cloudbase-init.conf"
    if (-not (Test-Path $conf)) { throw 'cloudbase-init.conf is missing' }
    $confText = [IO.File]::ReadAllText($conf)
    $confText = [regex]::Replace($confText, '(?m)^\s*debug\s*=.*$', 'debug=false')
    if ($confText -notmatch '(?m)^debug=false\s*$') { $confText = $confText.TrimEnd() + "`r`ndebug=false`r`n" }
    [IO.File]::WriteAllText($conf, $confText)
    if ((Get-Content -Raw $conf) -match '(?mi)^\s*debug\s*=\s*true') { throw 'cloudbase-init debug is still on' }
    Say 'cloudbase-init debug off'

    # cloudbase's Logon.ps1 runs this before sysprep: it sets the service to
    # start on demand and writes SetupComplete.cmd, so the service starts only
    # once Windows Setup has completed on the deployed instance.
    & cmd.exe /c "`"$cb\bin\SetSetupComplete.cmd`""
    if ($LASTEXITCODE -ne 0) { throw "SetSetupComplete.cmd exited $LASTEXITCODE" }
    if (-not (Test-Path "$env:windir\Setup\Scripts\SetupComplete.cmd")) { throw 'SetupComplete.cmd was not written' }
    Say 'SetSetupComplete.cmd ran'
    # Put a COM1 line first in SetupComplete.cmd: the clone gate reads it to know
    # that a clone's OOBE reached Setup's last step.
    $sc = "$env:windir\Setup\Scripts\SetupComplete.cmd"
    $scBody = Get-Content -Raw $sc
    Set-Content -Path $sc -Value ("echo OSVM: clone-setupcomplete>\\.\COM1`r`n" + $scBody) -Encoding Ascii
    if (-not ((Get-Content -Raw $sc).StartsWith('echo OSVM: clone-setupcomplete'))) { throw 'SetupComplete.cmd marker was not written' }
    Say 'SetupComplete.cmd marker written'

    # virtio drivers (when the virtio-win CD is attached): staged in the driver
    # store so a virtio NIC or disk can be switched on later; best effort.
    try {
        $vol = Get-Volume | Where-Object { $_.FileSystemLabel -like 'virtio-win*' } | Select-Object -First 1
        if ($vol) {
            $n = 0
            Get-ChildItem -Path "$($vol.DriveLetter):\" -Recurse -Filter '*.inf' | Where-Object { $_.FullName -match '\\w11\\amd64\\' } | ForEach-Object { pnputil /add-driver $_.FullName /install | Out-Null; $n++ }
            Say "virtio drivers staged: $n inf files"
        } else { Say 'no virtio-win CD attached' }
    } catch { Say "virtio staging failed (not fatal): $_" }

    # A fresh firmware (a new instance has an empty NVRAM) boots only the
    # removable-media path of the ESP: give it Windows Boot Manager there.
    $esp = 'S:'
    mountvol $esp /S
    if (-not (Test-Path "$esp\EFI\Microsoft\Boot\bootmgfw.efi")) { throw 'bootmgfw.efi is not on the ESP' }
    New-Item -ItemType Directory -Force -Path "$esp\EFI\Boot" | Out-Null
    Copy-Item "$esp\EFI\Microsoft\Boot\bootmgfw.efi" "$esp\EFI\Boot\bootx64.efi" -Force
    mountvol $esp /D
    Say 'ESP fallback boot path written'

    Remove-Item -Recurse -Force $work

    # The answer file's specialize pass excluded all of C:\ from Defender so this
    # script could run; the published image must not keep that. Remove it
    # (never ask Defender for an exclusion from here: AMSI) and verify before the marker.
    # Registry cmdlets, no native stderr: under 'Stop' on PowerShell 5.1 a redirected
    # reg.exe error line terminates the script exactly when the removal worked.
    $k = 'HKLM:\SOFTWARE\Microsoft\Windows Defender\Exclusions\Paths'
    Remove-MpPreference -ExclusionPath 'C:\'
    Remove-ItemProperty -Path $k -Name 'C:\' -ErrorAction SilentlyContinue
    if ((Get-MpPreference).ExclusionPath -contains 'C:\') { throw 'Defender still excludes C:\ (Get-MpPreference)' }
    if ($null -ne (Get-ItemProperty -Path $k -Name 'C:\' -ErrorAction SilentlyContinue)) { throw 'Defender still excludes C:\ (registry)' }
    Say 'Defender exclusion of C:\ removed'
    Say 'OSVM-IMAGE-BUILD-OK'
    Start-Sleep 20
    net user osvmbuild /active:no | Out-Null
    # Generalize removes every provisioned Appx package one by one (run 46305394801:
    # 22:15 to past 22:25 and still removing), so wait for it, with a heartbeat,
    # up to 90 minutes: the machine powers off by itself when it is done.
    # The answer file is copied to a path without spaces so that no argument
    # needs a quote (run 46662461965: sysprep could not parse /unattend:"C:\Program Files\...").
    $ua = 'C:\Windows\Temp\osvm-unattend.xml'
    # osvm's clone answer file (cloudbase's Unattend.xml plus the OOBE skips and
    # VMModeOptimizations), not cloudbase's copy. Sysprep may ignore /unattend
    # under /mode:vm, so the same file is also registered where Setup looks for
    # an answer file on the first boot of every clone (HKLM\System\Setup\UnattendFile).
    if (-not (Test-Path C:\osvm-clone-unattend.xml)) { throw 'C:\osvm-clone-unattend.xml is missing (the first-logon wrapper copies it)' }
    Copy-Item C:\osvm-clone-unattend.xml $ua -Force
    Set-ItemProperty -Path 'HKLM:\System\Setup' -Name UnattendFile -Value $ua -Type String
    if ((Get-ItemProperty -Path 'HKLM:\System\Setup' -Name UnattendFile).UnattendFile -ne $ua) { throw 'HKLM\System\Setup\UnattendFile was not set' }
    Say "UnattendFile registered: $ua"
    $spArgs = "/generalize /oobe /mode:vm /shutdown /unattend:$ua"
    Say "sysprep arguments: $spArgs"
    $sp = Start-Process -FilePath "$env:windir\System32\Sysprep\sysprep.exe" -ArgumentList $spArgs -PassThru
    $n = 0
    while (-not $sp.WaitForExit(60000)) {
        $n++
        Say "sysprep still running after $n min"
        # sysprep shows a modal dialog and stays alive after a parse error.
        $serr = 'C:\Windows\System32\Sysprep\Panther\setuperr.log'
        if ((Test-Path $serr) -and (Select-String -Path $serr -Pattern 'Unable to parse' -Quiet)) { throw 'sysprep could not parse its command line' }
        if ($n -ge 90) { throw 'sysprep still running after 90 min' }
    }
    Start-Sleep 600
    throw "sysprep exited $($sp.ExitCode) without shutting down"
}
catch {
    Say "FAILED: $_"
    foreach ($log in 'C:\Windows\System32\Sysprep\Panther\setuperr.log', 'C:\Windows\System32\Sysprep\Panther\setupact.log') {
        if (Test-Path $log) { Get-Content $log -Tail 25 | ForEach-Object { Say "$([IO.Path]::GetFileName($log)): $_" } }
    }
}
