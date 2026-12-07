# osvm first-logon wrapper. The answer file's FirstLogonCommands CommandLine is
# capped at 1024 characters (Microsoft's reference), so the logic lives here, on
# the provisioning media next to osvm-provision.ps1, and the answer file only
# finds and runs this file.
function Com($m) {
    Write-Host $m
    $m = $m -replace '[&|<>^%"]', ' ' -replace '[\r\n]', ' '
    try { cmd.exe /c ('>\\.\COM1 echo OSVM: ' + $m) | Out-Null } catch { }
}
Com 'firstlogon wrapper started'
$p = Join-Path $PSScriptRoot 'osvm-provision.ps1'
if (-not (Test-Path $p)) { Com ('FAILED: ' + $p + ' not found'); exit 1 }
Com ('running ' + $p)
try {
    # the clone answer file (sysprep's /unattend) rides on the same media
    $cu = Join-Path $PSScriptRoot 'osvm-clone-unattend.xml'
    if (-not (Test-Path $cu)) { Com ('FAILED: ' + $cu + ' not found'); exit 1 }
    Copy-Item $cu C:\osvm-clone-unattend.xml -Force
    Copy-Item $p C:\osvm-provision.ps1 -Force
    $o = (& powershell.exe -NoProfile -ExecutionPolicy Bypass -File C:\osvm-provision.ps1 2>&1 | Out-String)
    $rc = $LASTEXITCODE
    Com ('provisioning script exit code ' + $rc)
    if ($rc -ne 0) { Com ('FAILED: provisioning script exit code ' + $rc) }
    foreach ($l in (($o -split [char]10) | Select-Object -Last 12)) { Com ('script: ' + $l.Trim()) }
    if (Test-Path C:\osvm-provision.log) {
        foreach ($l in (Get-Content C:\osvm-provision.log -Tail 6)) { Com ('log: ' + $l) }
    } else {
        Com 'no C:\osvm-provision.log: the script never reached its first line'
    }
} catch {
    Com ('FAILED: provisioning script threw: ' + $_)
}
Com 'provisioning script returned'
