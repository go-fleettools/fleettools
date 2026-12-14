# osvm image-build-windows --specialized, second phase (RunOnce after the reboot).
$ErrorActionPreference = 'Stop'
function Say($m) {
    Add-Content -Path C:\osvm-provision.log -Value $m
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

    Say 'OSVM-IMAGE-BUILD-OK'
    Start-Sleep 20
    net user osvmbuild /active:no | Out-Null
    shutdown /s /t 0
    Start-Sleep 600
    throw 'the machine did not shut down'
}
catch {
    Say "FAILED: $_"
}
