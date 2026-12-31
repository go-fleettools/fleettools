# Run on every clone by cloudbase-init's LocalScriptsPlugin, just before the
# userdata (the runner). OpenStack Nova gives an os_type=windows guest a hardware
# clock in the HOST's local time while this image is in UTC, so a clone boots
# hours off; a machine outside a domain asks NTP only once a week. The Actions
# runner gives up when its clock is minutes off. So: MEASURE, set, measure again.
# The script sets the clock itself: asked to resync, w32time answered "completed
# successfully" 20 times and took four minutes to move a clock one hour off.
# Exit 0 = measured within the limit of the configured NTP server, 1 = not
# (cloudbase-init logs the code and goes on). The build runs it once too.
# Every wait is bounded, on a Stopwatch: the clock itself jumps here.
$ErrorActionPreference = 'Stop'
$limit = 5.0
$budget = 300
# the largest correction w32time itself makes outside a domain
$largest = 54000
# beside cloudbase-init's own log: every file of THIS directory is executed
$log = Join-Path (Split-Path -Parent $PSScriptRoot) 'log\osvm-clock-sync.log'
$watch = [Diagnostics.Stopwatch]::StartNew()
function Note($m) {
    $line = "$([DateTime]::UtcNow.ToString('s'))Z +$([int]$watch.Elapsed.TotalSeconds)s $m"
    try { Add-Content -Path $log -Value $line } catch { }
}
function Invoke-W32tm($arguments) {
    $i = New-Object Diagnostics.ProcessStartInfo
    $i.FileName = "$env:windir\System32\w32tm.exe"
    $i.Arguments = $arguments
    $i.UseShellExecute = $false
    $i.CreateNoWindow = $true
    $i.RedirectStandardOutput = $true
    $p = [Diagnostics.Process]::Start($i)
    # a few lines, far below the pipe buffer: reading after the exit cannot block
    if (-not $p.WaitForExit(20000)) {
        try { $p.Kill() } catch { }
        return 'no answer in 20 s'
    }
    return $p.StandardOutput.ReadToEnd()
}
# The offset in seconds against the NTP server, or $null when it was not measured.
function Get-Offset($server) {
    $out = Invoke-W32tm "/stripchart /computer:$server /dataonly /samples:1"
    $m = [regex]::Match($out, ',\s*([+-]\d+)[.,](\d+)s')
    if (-not $m.Success) {
        Note "no offset from ${server}: $(($out -replace '\s+', ' ').Trim())"
        return $null
    }
    return [double]::Parse("$($m.Groups[1].Value).$($m.Groups[2].Value)", [Globalization.CultureInfo]::InvariantCulture)
}
# w32time is stopped while the clock is set, so that it cannot apply a sample
# taken before. Not the cmdlets: they wait for the new state without a limit.
# Neither function fails the script: the measured offset is the verdict.
function Stop-TimeService {
    try {
        $s = Get-Service -Name w32time
        if ($s.Status -eq 'Stopped') { return }
        if ($s.Status -eq 'StartPending') { $s.WaitForStatus('Running', [TimeSpan]::FromSeconds(30)) }
        if ($s.Status -ne 'StopPending') { $s.Stop() }
        $s.WaitForStatus('Stopped', [TimeSpan]::FromSeconds(30))
    } catch { Note "w32time not stopped: $_" }
}
function Start-TimeService {
    try {
        $s = Get-Service -Name w32time
        if ($s.Status -eq 'Running') { return }
        if ($s.Status -ne 'StartPending') { $s.Start() }
        $s.WaitForStatus('Running', [TimeSpan]::FromSeconds(30))
    } catch { Note "w32time not started: $_" }
}
$code = 1
try {
    Note 'clock sync started'
    $peers = (Get-ItemProperty -Path 'HKLM:\SYSTEM\CurrentControlSet\Services\W32Time\Parameters' -Name NtpServer).NtpServer
    $server = (($peers -split '\s+')[0] -split ',')[0]
    if ($server -notmatch '^[A-Za-z0-9.:-]+$') { throw "unusable NTP server '$server'" }
    Stop-TimeService
    $last = $null
    $moved = 0.0
    while ($watch.Elapsed.TotalSeconds -lt $budget) {
        $offset = Get-Offset $server
        if ($null -ne $offset) {
            Note "offset $offset s against $server"
            if ([Math]::Abs($offset) -le $limit) {
                Note 'clock OK'
                $code = 0
                break
            }
            # one answer may be wrong: judge the clock on two that agree
            if ($null -ne $last -and [Math]::Abs($offset - $last) -le 1) {
                # the limit is on the SUM: a server that asks again after each
                # correction must not walk the clock away step by step
                if ([Math]::Abs($moved + $offset) -gt $largest) { throw "the clock is $offset s off after moving $moved s, more than the $largest s this script corrects" }
                Set-Date -Adjust ([TimeSpan]::FromSeconds($offset)) | Out-Null
                $moved += $offset
                Note "clock set by $offset s"
                $last = $null
            } else { $last = $offset }
        }
        Start-Sleep -Seconds 2
    }
    if ($code -ne 0) { throw "the clock was not measured within $limit s of $server in $budget s" }
}
catch {
    Note "FAILED: $_"
}
Start-TimeService
exit $code
