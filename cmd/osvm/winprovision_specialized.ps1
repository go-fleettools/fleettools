# osvm image build windows --specialized: first-logon provisioning, run once by
# autounattend.xml. Progress goes to COM1 so `osvm` can read it from the Nova
# console log. The image is NOT generalized: no Windows Setup runs on a clone,
# so the machine name is a placeholder that an offline editor replaces in the
# SYSTEM hive of the cloned volume. This script installs the tools, prepares the
# hive, reboots once and resumes in C:\osvm-verify.ps1 (RunOnce), which checks the
# placeholders after the reboot, prints the marker and powers the machine off.
# On any failure the machine stays up (no marker, no shutdown) so the build times
# out, never publishing a half-built image.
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

# Every ControlSet00N of the SYSTEM hive: an offline editor may write any of
# them, and the one a clone boots from is chosen by Select\Current.
function Get-ControlSets {
    @(Get-ChildItem -Path 'HKLM:\SYSTEM' | Where-Object { $_.PSChildName -match '^ControlSet\d{3}$' } | ForEach-Object { $_.PSChildName })
}

try {
    Say 'provision start (specialized image: no generalize)'
    $work = 'C:\osvm-work'
    New-Item -ItemType Directory -Force -Path $work | Out-Null

    # A CI machine is not a desktop: no sleep, no automatic updates (an update
    # between install and the final shutdown changes the image under test).
    powercfg /change standby-timeout-ac 0 | Out-Null
    powercfg /change monitor-timeout-ac 0 | Out-Null
    reg add 'HKLM\SOFTWARE\Policies\Microsoft\Windows\WindowsUpdate\AU' /v NoAutoUpdate /t REG_DWORD /d 1 /f | Out-Null
    reg add 'HKLM\SOFTWARE\Policies\Microsoft\WindowsStore' /v AutoDownload /t REG_DWORD /d 2 /f | Out-Null
    # (the Defender exclusion and policy are set by the answer file's specialize
    # pass: asking for them from here is what AMSI blocked the script for)

    Say 'git'
    # pinned: Git for Windows v2.56.1.windows.2, SHA-256 from the release's asset
    # digest (github.com/git-for-windows/git/releases/tag/v2.56.1.windows.2); a
    # new release is adopted by changing this version and hash
    $gitSha = '4666c08263a3d9e2b2631cc27a4b4b4fac67ce9815470b8fe10219dc09bd8b1f'
    Fetch 'https://github.com/git-for-windows/git/releases/download/v2.56.1.windows.2/Git-2.56.1.2-64-bit.exe' "$work\git.exe"
    $got = (Get-FileHash -Algorithm SHA256 "$work\git.exe").Hash.ToLower()
    if ($got -ne $gitSha) { throw "git sha256 $got is not the pinned $gitSha" }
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

    Say 'actions runner'
    # GARM's install script skips its download and extraction when this directory
    # exists, and checks nothing in it: an incomplete one would break every clone,
    # so the content is asserted here and again by the verify phase.
    # pinned: SHA-256 from the release's asset digest
    # (github.com/actions/runner/releases/tag/v2.339.1). GitHub stops giving jobs
    # to a runner not updated within 63 days of a newer release: adopt the new
    # version and hash here and rebuild the image before that.
    $runnerVersion = '2.339.1'
    $runnerSha = 'f9db00513c1fd98332b2a58c3a4ddc9598074e90f729f465c71a3057048ec54d'
    $runner = 'C:\actions-runner'
    Fetch "https://github.com/actions/runner/releases/download/v$runnerVersion/actions-runner-win-x64-$runnerVersion.zip" "$work\runner.zip"
    $got = (Get-FileHash -Algorithm SHA256 "$work\runner.zip").Hash.ToLower()
    if ($got -ne $runnerSha) { throw "actions runner sha256 $got is not the pinned $runnerSha" }
    if (Test-Path $runner) { throw "$runner exists before the runner is installed" }
    Add-Type -AssemblyName System.IO.Compression.FileSystem
    [IO.Compression.ZipFile]::ExtractToDirectory("$work\runner.zip", $runner)
    $got = ((& "$runner\bin\Runner.Listener.exe" --version) -join ' ').Trim()
    if ($LASTEXITCODE -ne 0) { throw "Runner.Listener.exe --version exited $LASTEXITCODE" }
    if ($got -ne $runnerVersion) { throw "the actions runner says version '$got', want $runnerVersion" }
    # that run wrote a diagnostic log, which must not ship in every clone
    Remove-Item -Recurse -Force "$runner\_diag" -ErrorAction SilentlyContinue
    Say "actions runner $got in $runner"

    # No Windows Setup runs on a clone, so SetupComplete.cmd would never fire:
    # the image ships the service AUTOMATIC (set by the verify phase) and cloudbase-init re-runs its plugins when it
    # sees a new instance id. The machine name is set offline, so the list below
    # has no SetHostNamePlugin (it would rename and reboot). debug=false: debug
    # plus the COM1 log would print the multipart userdata (a runner registration
    # token) on the Nova console log.
    $plugins = '@@PLUGINS@@'
    # LocalScriptsPlugin runs every file of this directory, and none when the
    # option is unset (its default): the clock script goes there, alone.
    $scripts = "$cb\LocalScripts"
    New-Item -ItemType Directory -Force -Path $scripts, "$cb\log" | Out-Null
    $clock = @'
@@CLOCKSYNC@@
'@
    Set-Content -Path "$scripts\osvm-clock-sync.ps1" -Value $clock -Encoding Ascii
    Say 'clock sync script written'
    foreach ($name in 'cloudbase-init.conf', 'cloudbase-init-unattend.conf') {
        $conf = "$cb\conf\$name"
        if (-not (Test-Path $conf)) {
            if ($name -eq 'cloudbase-init.conf') { throw "$name is missing" }
            continue
        }
        $text = [IO.File]::ReadAllText($conf)
        $text = [regex]::Replace($text, '(?m)^[ \t]*(plugins|debug|local_scripts_path)[ \t]*=.*\r?\n?', '')
        if ($text -notmatch '(?m)^\[DEFAULT\][ \t]*\r?$') { throw "$name has no [DEFAULT] section" }
        $text = [regex]::Replace($text, '(?m)^\[DEFAULT\][ \t]*\r?\n?', "[DEFAULT]`r`ndebug=false`r`nplugins=$plugins`r`nlocal_scripts_path=$scripts`r`n")
        [IO.File]::WriteAllText($conf, $text)
        $back = [IO.File]::ReadAllText($conf)
        if ($back -notmatch '(?m)^debug=false\s*$') { throw "${name}: debug=false was not written" }
        if ($back -notmatch '(?m)^plugins=') { throw "${name}: plugins= was not written" }
        if ($back -notmatch "(?m)^local_scripts_path=$([regex]::Escape($scripts))\s*$") { throw "${name}: local_scripts_path= was not written" }
        if ($back -match '(?i)SetHostNamePlugin') { throw "$name still names SetHostNamePlugin" }
        Say "${name}: plugins list set, debug off"
    }
    # MANUAL until the verify phase: cloudbase-init logs to COM1 and holds the
    # port exclusively while it runs, so an Automatic service would start at the
    # verify boot and swallow the marker. The verify phase sets it Automatic,
    # asserts it, and only then writes the marker.
    Set-Service -Name cloudbase-init -StartupType Manual
    Stop-Service -Name cloudbase-init -Force -ErrorAction SilentlyContinue
    $svc = Get-Service cloudbase-init
    if ($svc.StartType -ne 'Manual') { throw "cloudbase-init is $($svc.StartType), want Manual until the verify phase" }
    if ($svc.Status -eq 'Running') { throw 'cloudbase-init is still running' }
    $sc = "$env:windir\Setup\Scripts\SetupComplete.cmd"
    Remove-Item -Force $sc -ErrorAction SilentlyContinue
    if (Test-Path $sc) { throw 'a SetupComplete.cmd is present' }
    Say 'cloudbase-init Manual until the verify phase, no SetupComplete.cmd'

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

    # Fast Startup off and no hibernation: a clone must boot cold, so the hive
    # an offline editor changed is the one Windows reads (a hybrid shutdown would
    # resume a saved kernel session and ignore the edit).
    powercfg /h off | Out-Null
    foreach ($cs in Get-ControlSets) {
        New-ItemProperty -Path "HKLM:\SYSTEM\$cs\Control\Session Manager\Power" -Name HiberbootEnabled -PropertyType DWord -Value 0 -Force | Out-Null
    }
    Say 'Fast Startup off (HiberbootEnabled=0), hibernation off'

    # NetBIOS over TCP/IP off for NICs that do not exist yet: a clone gets a new
    # interface GUID, so a per-interface NetbiosOptions written now would not
    # follow it. The NetBT driver itself is disabled (Start=4) in every
    # ControlSet; the existing interfaces also get NetbiosOptions=2.
    foreach ($cs in Get-ControlSets) {
        New-ItemProperty -Path "HKLM:\SYSTEM\$cs\Services\NetBT" -Name Start -PropertyType DWord -Value 4 -Force | Out-Null
        $ifs = "HKLM:\SYSTEM\$cs\Services\NetBT\Parameters\Interfaces"
        if (Test-Path $ifs) {
            Get-ChildItem -Path $ifs | ForEach-Object { New-ItemProperty -Path $_.PSPath -Name NetbiosOptions -PropertyType DWord -Value 2 -Force | Out-Null }
        }
    }
    Say 'NetBIOS over TCP/IP off (NetBT Start=4)'

    # Placeholders of the final length, in EVERY ControlSet: an offline editor
    # overwrites the values in place and cannot grow a REG_SZ past its recorded
    # size without the hive allocator, so the build reserves the room.
    $cn = '@@COMPUTERNAME@@'
    $hn = '@@HOSTNAME@@'
    foreach ($cs in Get-ControlSets) {
        New-ItemProperty -Path "HKLM:\SYSTEM\$cs\Control\ComputerName\ComputerName" -Name ComputerName -PropertyType String -Value $cn -Force | Out-Null
        $tp = "HKLM:\SYSTEM\$cs\Services\Tcpip\Parameters"
        New-ItemProperty -Path $tp -Name Hostname -PropertyType String -Value $hn -Force | Out-Null
        New-ItemProperty -Path $tp -Name 'NV Hostname' -PropertyType String -Value $hn -Force | Out-Null
    }
    Say 'placeholders written in every ControlSet'

    # Reboot once; the verification resumes at the next logon (the answer file's
    # AutoLogon allows three) and re-reads the values from the hive Windows wrote back.
    $verify = @'
@@VERIFY@@
'@
    Set-Content -Path C:\osvm-verify.ps1 -Value $verify -Encoding Ascii
    New-ItemProperty -Path 'HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion\RunOnce' -Name osvmverify -PropertyType String -Value 'powershell.exe -NoProfile -ExecutionPolicy Bypass -File C:\osvm-verify.ps1' -Force | Out-Null
    Say 'rebooting once to verify the placeholders'
    Start-Sleep 5
    # Not the PowerShell cmdlet: the reboot of run 53065503845 ended in "One or more
    # errors occurred." on an image whose every other step had passed.
    # 1115: a shutdown is already in progress, so the request is granted.
    # Through cmd, so that a refusal written on stderr is text here, never an error
    # record that could end the script before the next try.
    for ($try = 1; $true; $try++) {
        $out = cmd.exe /c 'shutdown.exe /r /f /t 0 2>&1'
        $code = $LASTEXITCODE
        if ($code -eq 0 -or $code -eq 1115) { break }
        if ($try -ge 6) { throw "shutdown /r exited $code on each of $try tries: $out" }
        # the host keeps its longer bound for a reboot on the first words of this line
        Say "shutdown /r exited $code on try $try; trying again in 10 s: $out"
        Start-Sleep 10
    }
    Start-Sleep 600
    throw 'the machine did not restart'
}
catch {
    # The host stops reading at this line, so the causes go on it: an aggregate
    # exception's own message names none of them. Bounded: cmd drops a command
    # line over 8191 characters, and this line with it.
    $why = "$_ (line $($_.InvocationInfo.ScriptLineNumber))"
    $all = @($_.Exception)
    for ($i = 0; $i -lt $all.Count -and $i -lt 10; $i++) {
        $e = $all[$i]
        $why += "; $($e.GetType().FullName): $($e.Message)"
        if ($e -is [AggregateException]) { $all += @($e.InnerExceptions) }
        elseif ($null -ne $e.InnerException) { $all += $e.InnerException }
    }
    if ($why.Length -gt 2000) { $why = $why.Substring(0, 2000) }
    Say "FAILED: $why"
}
