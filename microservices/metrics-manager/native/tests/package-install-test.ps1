#Requires -Version 5.1
[CmdletBinding()]
param([ValidateRange(10, 86400)][int]$Seconds = 60)

$ErrorActionPreference = 'Stop'
$identity = [Security.Principal.WindowsPrincipal]::new([Security.Principal.WindowsIdentity]::GetCurrent())
$admin = $identity.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
if ($admin) { Write-Warning 'Elevated session: this run does not verify standard-user permissions.' }
$native = Split-Path -Parent $PSScriptRoot
$launcher = Join-Path $native 'start-windows.ps1'
$uninstall = Join-Path $native 'uninstall-windows.ps1'
$endpoint = 'http://127.0.0.1:9273/metrics'
function Get-Listener {
    Get-NetTCPConnection -LocalPort 9273 -State Listen -ErrorAction SilentlyContinue
}
if (Get-Listener) { throw 'Port 9273 is busy. Stop the collector before testing.' }

$previous = $env:LOCALAPPDATA
$root = Join-Path $env:TEMP "MM test $([guid]::NewGuid())"
$app = Join-Path $root 'MM-prototype'
$settings = Join-Path $app 'metrics-options.conf'
$client = Join-Path $app 'mm-tui.exe'
$plugin = Join-Path $app 'mm-plugin-windows.exe'
$dashboard = Join-Path $app 'tui-dashboard.json'
$charts = Join-Path $app 'tui-charts.json'
New-Item -ItemType Directory -Path $root | Out-Null
try {
    $env:LOCALAPPDATA = $root
    & $launcher
    $server = Get-Process -Id (Get-Listener).OwningProcess
    if (!$server.Path.StartsWith("$app\", [StringComparison]::OrdinalIgnoreCase)) { throw 'Unexpected collector path.' }
    try {
        & $launcher
        throw 'Duplicate start succeeded.'
    } catch {
        if ($_.Exception.Message -notlike 'Port 9273 is in use*') { throw }
    }
    $frame = & $launcher -Tui -Once
    if (!($frame -match 'usage +total') -or !($frame -match 'used +[0-9]')) { throw 'Missing CPU or RAM.' }
    foreach ($path in $dashboard, $charts, $plugin, $client, $settings) {
        if (!(Test-Path -LiteralPath $path -PathType Leaf)) { throw "Missing $path" }
    }
    [IO.File]::WriteAllText($dashboard, '{"processes":{"maxDisplayed":5}}')
    [IO.File]::WriteAllText($charts, '{"historyDuration":"10m"}')
    $hashes = (Get-FileHash -LiteralPath $dashboard,$charts).Hash
    $options = (Get-Content -LiteralPath $settings) -replace '^(ENABLE_[A-Z_]+)=.*$', '$1=true'
    [IO.File]::WriteAllLines($settings, [string[]]$options)
    $workers = @(Get-Process mm-plugin-windows | Where-Object { $_.Path -eq $plugin })
    if ($workers.Count -ne 2) { throw 'Expected hardware and profile plugins.' }
    $startCPU = ($workers | Measure-Object CPU -Sum).Sum
    $startHandles = ($workers | Measure-Object HandleCount -Sum).Sum
    $startMB = ($workers | Measure-Object WorkingSet64 -Sum).Sum / 1MB
    $peakMB = $startMB
    $last = 0L
    $fresh = 0
    $checkpoint = 10
    $clock = [Diagnostics.Stopwatch]::StartNew()
    while ($clock.Elapsed.TotalSeconds -lt $Seconds) {
        if ($server.WaitForExit(1000)) { throw 'Collector exited during sampling.' }
        foreach ($worker in $workers) {
            $worker.Refresh()
            if ($worker.HasExited) { throw 'Plugin exited during sampling.' }
        }
        $workingMB = ($workers | Measure-Object WorkingSet64 -Sum).Sum / 1MB
        $peakMB = [Math]::Max($peakMB, $workingMB)
        if ($clock.Elapsed.TotalSeconds -ge $checkpoint) {
            $handles = ($workers | Measure-Object HandleCount -Sum).Sum
            Write-Host ('{0:N0}s: {1:N1} MiB, {2} handles' -f $clock.Elapsed.TotalSeconds,$workingMB,$handles)
            $checkpoint += 30
        }
        $metrics = (Invoke-WebRequest -UseBasicParsing -Uri $endpoint -TimeoutSec 4).Content
        if ($metrics -match '(?m)^platform_logical_cpus\{[^}]*\} +\S+ +(\d+)') {
            $stamp = [long]$Matches[1]
            if ($stamp -gt $last) {
                if ($last -ne 0 -and $stamp - $last -gt 5000) { throw 'Hardware telemetry gap exceeded 5 seconds.' }
                $fresh++
                $last = $stamp
            }
        }
        if ($clock.Elapsed.TotalSeconds -gt 5 -and [DateTimeOffset]::UtcNow.ToUnixTimeMilliseconds() - $last -gt 5000) { throw 'Hardware samples expired.' }
    }
    $cpu = 100 * (($workers | Measure-Object CPU -Sum).Sum - $startCPU) / $clock.Elapsed.TotalSeconds / [Environment]::ProcessorCount
    $handles = ($workers | Measure-Object HandleCount -Sum).Sum - $startHandles
    $endMB = ($workers | Measure-Object WorkingSet64 -Sum).Sum / 1MB
    Write-Host ('Plugins: {0} fresh samples in {1:N1}s; CPU {2:N2}% of host; working set start/peak/end {3:N1}/{4:N1}/{5:N1} MiB; handle delta {6}' -f $fresh,$clock.Elapsed.TotalSeconds,$cpu,$startMB,$peakMB,$endMB,$handles)
    if ($fresh -lt $Seconds / 2) { throw 'Too few fresh plugin samples.' }
    $frame = & $client -endpoint $endpoint -once -width 140
    if ($LASTEXITCODE) { throw 'Dashboard failed with custom JSON.' }
    $frame | Select-String 'Windows CPU|Hottest CPU|CPU PMT|ACPI thermal|RAPL power|Per-CPU telemetry|Network |Storage |Filesystem|Disk I/O' | ForEach-Object { Write-Host ($_.Line -replace '[^ -~]', '').Trim() }
    & $launcher -Stop
    if (Get-Listener) { throw 'Port still in use after stop.' }
    & $launcher -Rebuild
    $frame = & $launcher -Tui -Rebuild -Once
    if (!($frame -match 'usage +total') -or (Compare-Object $hashes (Get-FileHash -LiteralPath $dashboard,$charts).Hash)) { throw 'Upgrade failed or modified JSON.' }
    $collectorId = (Get-Listener).OwningProcess
    $plugins = @(Get-Process mm-plugin-windows | Where-Object { $_.Path -eq $plugin })
    & $uninstall -WhatIf
    if (!$collectorId -or (Get-Listener).OwningProcess -ne $collectorId -or $plugins.Count -ne 2 -or
        ($plugins | Where-Object HasExited) -or !(Test-Path $client)) { throw 'Uninstall preview changed the installation.' }
    & $uninstall -Confirm:$false
    if ($plugins | Where-Object { !$_.WaitForExit(5000) }) { throw 'Plugin still running after uninstall.' }
    if ((Get-Listener) -or (Test-Path $client) -or (Test-Path $plugin) -or (Test-Path "$app\tools\go1.27.5\go") -or (Get-ChildItem $app -Filter telegraf.exe -Recurse)) { throw 'Incomplete removal.' }
    foreach ($path in $dashboard, $charts, $settings) {
        if (!(Test-Path -LiteralPath $path)) { throw "Uninstall removed $path" }
    }
    Write-Host "Installation test passed. Elevated: $admin"
} finally {
    try {
        $listener = Get-Listener
        if ($listener) {
            $owner = Get-Process -Id $listener.OwningProcess
            if ($owner.Path -and $owner.Path.StartsWith("$app\", [StringComparison]::OrdinalIgnoreCase)) { & $launcher -Stop }
        }
    } finally {
        $env:LOCALAPPDATA = $previous
        Remove-Item -LiteralPath $root -Recurse -Force
    }
}