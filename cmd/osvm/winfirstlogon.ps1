# osvm first-logon wrapper. osvm-firstlogon.cmd copies it from the provisioning
# media to C:\, next to osvm-provision.ps1, and runs it there. Deleting this
# file comes first: its absence tells the launcher that the wrapper has started.
Remove-Item -Force $PSCommandPath
function Com($m) {
    Write-Host $m
    $m = $m -replace '[&|<>^%"]', ' ' -replace '[\r\n]', ' '
    try { cmd.exe /c ('>\\.\COM1 echo OSVM: ' + $m) | Out-Null } catch { }
}
if (Test-Path $PSCommandPath) { Com ('FAILED: the wrapper could not delete ' + $PSCommandPath); exit 1 }
Com 'firstlogon wrapper started'
$p = Join-Path $PSScriptRoot 'osvm-provision.ps1'
if (-not (Test-Path $p)) { Com ('FAILED: ' + $p + ' not found'); exit 1 }
Com ('running ' + $p)
try {
    $o = (& powershell.exe -NoProfile -ExecutionPolicy Bypass -File $p 2>&1 | Out-String)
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
