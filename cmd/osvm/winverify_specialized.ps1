# osvm image build windows --specialized, second phase (RunOnce after the reboot).
$ErrorActionPreference = 'Stop'
function Say($m) {
    if (-not $script:nolog) { Add-Content -Path C:\osvm-provision.log -Value $m }
    Write-Host $m
    $c = $m -replace '[&|<>^%"]', ' ' -replace '[\r\n]', ' '
    try { cmd.exe /c ">\\.\COM1 echo OSVM: $c" | Out-Null } catch { }
}
try {
    Say 'verify start (after the reboot)'
    $cn = '@@COMPUTERNAME@@'
    $hn = '@@HOSTNAME@@'
    $sets = @(Get-ChildItem -Path 'HKLM:\SYSTEM' | Where-Object { $_.PSChildName -match '^ControlSet\d{3}$' } | ForEach-Object { $_.PSChildName })
    if ($sets.Count -lt 1) { throw 'no ControlSet in the SYSTEM hive' }
    foreach ($cs in $sets) {
        $a = (Get-ItemProperty -Path "HKLM:\SYSTEM\$cs\Control\ComputerName\ComputerName" -Name ComputerName).ComputerName
        $tp = "HKLM:\SYSTEM\$cs\Services\Tcpip\Parameters"
        $b = (Get-ItemProperty -Path $tp -Name Hostname).Hostname
        $c = (Get-ItemProperty -Path $tp -Name 'NV Hostname').'NV Hostname'
        if ($a.Length -lt $cn.Length) { throw "$cs ComputerName is $($a.Length) characters, want $($cn.Length)" }
        if ($b.Length -lt $hn.Length) { throw "$cs Hostname is $($b.Length) characters, want $($hn.Length)" }
        if ($c.Length -lt $hn.Length) { throw "$cs NV Hostname is $($c.Length) characters, want $($hn.Length)" }
        $h = (Get-ItemProperty -Path "HKLM:\SYSTEM\$cs\Control\Session Manager\Power" -Name HiberbootEnabled).HiberbootEnabled
        if ($h -ne 0) { throw "$cs HiberbootEnabled is $h" }
    }
    Say "placeholders verified in $($sets.Count) ControlSets"

    # The refusal condition of the offline editor: a generalized image.
    foreach ($v in 'SystemSetupInProgress', 'OOBEInProgress', 'SetupType') {
        $got = (Get-ItemProperty -Path 'HKLM:\SYSTEM\Setup' -Name $v -ErrorAction SilentlyContinue).$v
        if ($null -ne $got -and $got -ne 0) { throw "HKLM\SYSTEM\Setup $v is $got, want 0" }
    }
    Say 'HKLM SYSTEM Setup keys are 0'

    # A clone boots with the host's local time and this script corrects it.
    # The directory must hold it alone, since every file runs.
    $cb = 'C:\Program Files\Cloudbase Solutions\Cloudbase-Init'
    $scripts = "$cb\LocalScripts"
    $found = @(Get-ChildItem -Path $scripts -Force | ForEach-Object { $_.Name })
    if ($found.Count -ne 1 -or $found[0] -ne 'osvm-clock-sync.ps1') { throw "$scripts holds '$($found -join ', ')', want osvm-clock-sync.ps1 alone" }
    # Run it here, once: a script that Windows cannot run must not ship. Its
    # verdict is only reported, since the build network may block NTP. The host
    # ends the build on two words, one for a failure and one for success: the
    # copied log must hold neither.
    $clockLog = "$cb\log\osvm-clock-sync.log"
    Remove-Item -Force -ErrorAction SilentlyContinue $clockLog
    powershell.exe -NoProfile -ExecutionPolicy Bypass -File "$scripts\osvm-clock-sync.ps1" | Out-Null
    $code = $LASTEXITCODE
    $lines = @(Get-Content -Path $clockLog -ErrorAction SilentlyContinue)
    foreach ($l in $lines) { Say "clock: $($l -replace 'FAILED:', 'not measured:' -replace 'OSVM-IMAGE-BUILD', 'build marker')" }
    if ($lines.Count -lt 2 -or $lines[0] -notmatch 'clock sync started$') { throw "the clock sync script did not run (exit $code, $($lines.Count) log lines)" }
    if ($code -ne 0 -and $code -ne 1) { throw "the clock sync script exited $code, want 0 or 1" }
    # every clone starts its own log
    Remove-Item -Force $clockLog
    Say "clock sync script in place, ran with exit $code (0 = clock measured OK, 1 = not measured OK on the build network)"

    # GARM takes this directory as it is: it must be complete, and hold no
    # registration or log of a runner that already ran.
    $runner = 'C:\actions-runner'
    foreach ($f in 'config.cmd', 'run.cmd', 'bin\Runner.Listener.exe', 'bin\Runner.Worker.exe', 'bin\RunnerService.exe', 'externals') {
        if (-not (Test-Path "$runner\$f")) { throw "$runner\$f is missing" }
    }
    foreach ($f in '.runner', '.credentials', '.credentials_rsaparams', '.service', '_diag', '_work') {
        if (Test-Path "$runner\$f") { throw "$runner\$f is present: the image must hold an unregistered runner" }
    }
    Say 'actions runner complete and unregistered'

    # No generalize pass runs, so nothing else disarms the build login: disable the
    # build account and remove the AutoLogon the answer file armed (the
    # plaintext DefaultPassword is the Administrator password). Each step is
    # ASSERTED; any failure throws before the marker, so no image is published.
    net user osvmbuild /active:no | Out-Null
    if ($LASTEXITCODE -ne 0) { throw "net user osvmbuild /active:no exited $LASTEXITCODE" }
    if ((Get-LocalUser -Name osvmbuild).Enabled) { throw 'the osvmbuild account is still enabled' }
    Say 'osvmbuild account disabled'
    $wl = 'HKLM:\SOFTWARE\Microsoft\Windows NT\CurrentVersion\Winlogon'
    Set-ItemProperty -Path $wl -Name AutoAdminLogon -Value '0'
    foreach ($v in 'DefaultPassword', 'AutoLogonCount') {
        Remove-ItemProperty -Path $wl -Name $v -ErrorAction SilentlyContinue
    }
    if ((Get-ItemProperty -Path $wl -Name DefaultUserName -ErrorAction SilentlyContinue).DefaultUserName -eq 'osvmbuild') {
        Remove-ItemProperty -Path $wl -Name DefaultUserName
    }
    $wlp = Get-ItemProperty -Path $wl
    if ($wlp.AutoAdminLogon -ne '0') { throw "Winlogon AutoAdminLogon is $($wlp.AutoAdminLogon), want 0" }
    foreach ($v in 'DefaultPassword', 'AutoLogonCount') {
        if ($null -ne $wlp.$v) { throw "Winlogon $v is still present" }
    }
    if ($wlp.DefaultUserName -eq 'osvmbuild') { throw 'Winlogon DefaultUserName still names osvmbuild' }
    Say 'AutoLogon disarmed (AutoAdminLogon 0, no DefaultPassword, no AutoLogonCount)'

    # Build leftovers: the log of this build, the msi logs and this very script
    # must not ship in every clone. Say stops writing the log first.
    $script:nolog = $true
    Remove-Item -Force -ErrorAction SilentlyContinue C:\osvm-provision.log, C:\osvm-verify.ps1
    Get-ChildItem -Path C:\ -Filter 'osvm-msi-*.log' -Force | Remove-Item -Force -ErrorAction SilentlyContinue
    foreach ($p in 'C:\osvm-provision.log', 'C:\osvm-verify.ps1') {
        if (Test-Path $p) { throw "$p is still present" }
    }
    if (@(Get-ChildItem -Path C:\ -Filter 'osvm-msi-*.log' -Force).Count -ne 0) { throw 'an osvm-msi log is still present' }
    Say 'build leftovers removed'

    # Clones must run cloudbase-init at boot (no Windows Setup runs on them, so
    # nothing else would start it). It stayed Manual until now so it could not
    # hold COM1 during this boot; set it Automatic last, without starting it.
    Set-Service -Name cloudbase-init -StartupType Automatic
    if ((Get-Service cloudbase-init).StartType -ne 'Automatic') { throw 'cloudbase-init is not an Automatic service' }
    Say 'cloudbase-init Automatic'

    Say 'OSVM-IMAGE-BUILD-OK'
    Start-Sleep 20
    shutdown /s /t 0
    Start-Sleep 600
    throw 'the machine did not shut down'
}
catch {
    # The host stops reading at this line, so the causes go on it. Bounded: cmd
    # drops a command line over 8191 characters, and this line with it.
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
