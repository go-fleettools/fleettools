# Run on every clone by cloudbase-init's LocalScriptsPlugin, just before the
# userdata (the runner). OpenStack Nova gives an os_type=windows guest a hardware
# clock in the HOST's local time while this image is in UTC, so a clone boots
# hours off; a machine outside a domain asks NTP only once a week. The Actions
# runner gives up when its clock is minutes off. So: ask now, then MEASURE.
# Exit 0 = measured within the limit of the configured NTP server, 1 = not
# (cloudbase-init logs the code and goes on). The build runs it once too.
# Every wait is bounded, on a Stopwatch: the clock itself jumps here.
$ErrorActionPreference = 'Stop'
$limit = 5.0
$budget = 300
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
try {
    Note 'clock sync started'
    # not the cmdlet: it waits for the running state without a limit
    $time = Get-Service -Name w32time
    if ($time.Status -eq 'Stopped') { $time.Start() }
    $time.WaitForStatus('Running', [TimeSpan]::FromSeconds(30))
    $peers = (Get-ItemProperty -Path 'HKLM:\SYSTEM\CurrentControlSet\Services\W32Time\Parameters' -Name NtpServer).NtpServer
    $server = (($peers -split '\s+')[0] -split ',')[0]
    if ($server -notmatch '^[A-Za-z0-9.:-]+$') { throw "unusable NTP server '$server'" }
    while ($watch.Elapsed.TotalSeconds -lt $budget) {
        $offset = Get-Offset $server
        if ($null -ne $offset) {
            Note "offset $offset s against $server"
            if ([Math]::Abs($offset) -le $limit) {
                Note 'clock OK'
                exit 0
            }
        }
        # /nowait: the measurement above is the verdict, not this command
        Note "resync: $(((Invoke-W32tm '/resync /rediscover /nowait') -replace '\s+', ' ').Trim())"
        Start-Sleep -Seconds 10
    }
    throw "the clock was not measured within $limit s of $server in $budget s"
}
catch {
    Note "FAILED: $_"
    exit 1
}
