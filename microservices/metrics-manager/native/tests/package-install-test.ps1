#Requires -Version 5.1
[CmdletBinding()]
param(
    [Parameter(Mandatory)][string]$Package,
    [string]$UpgradePackage,
    [switch]$InstallInCleanProfile,
    [ValidateRange(10, 86400)][int]$Seconds = 60
)

$ErrorActionPreference = 'Stop'
$identity = [Security.Principal.WindowsPrincipal]::new([Security.Principal.WindowsIdentity]::GetCurrent())
$admin = $identity.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
$Package = (Resolve-Path -LiteralPath $Package).Path
if ($UpgradePackage) { $UpgradePackage = (Resolve-Path -LiteralPath $UpgradePackage).Path }
$native = Split-Path -Parent $PSScriptRoot
$install = Join-Path $native 'install-windows.ps1'
$uninstall = Join-Path $native 'uninstall-windows.ps1'
$endpoint = 'http://127.0.0.1:9273/metrics'
function Get-Listener {
    Get-NetTCPConnection -LocalPort 9273 -State Listen -ErrorAction SilentlyContinue
}
if (Get-Listener) { throw 'Port 9273 is busy. Stop the collector before testing.' }

$previous = $env:LOCALAPPDATA
$root = Join-Path $env:TEMP "MM test $([guid]::NewGuid())"
$app = Join-Path $root 'MetricsManager'
$registration = 'HKCU:\Software\MetricsManager'
$originalPath = [Environment]::GetEnvironmentVariable('Path','User')
if ($InstallInCleanProfile) {
    $app = Join-Path $previous 'MetricsManager'
    if ($admin -or (Test-Path $app) -or (Test-Path $registration) -or (Test-Path "$previous\MM-prototype") -or
        ($previous -ne [Environment]::GetFolderPath('LocalApplicationData'))) {
        throw 'MSI registration requires an isolated clean standard-user profile.'
    }
}
$settings = Join-Path $app 'config\metrics-options.conf'
$client = Join-Path $app 'bin\mm-tui.exe'
$plugin = Join-Path $app 'runtime\mm-plugin-windows.exe'
$dashboard = Join-Path $app 'config\tui-dashboard.json'
$charts = Join-Path $app 'config\tui-charts.json'
function Invoke-Client {
    & $client @args
    if ($LASTEXITCODE) { throw "mm-tui $args failed: $LASTEXITCODE" }
}
function Test-MissingClientRepair([bool]$Running) {
    $product = Get-ItemPropertyValue $registration -Name ProductCode
    $backup = Join-Path $root "client-$Running.exe"
    $log = Join-Path $root "repair-$Running.log"
    $expected = (Get-FileHash -LiteralPath $client).Hash
    Move-Item -LiteralPath $client -Destination $backup
    try {
        $repair = Start-Process "$env:SystemRoot\System32\msiexec.exe" -ArgumentList "/fa $product /qn /norestart /L*v `"$log`"" -PassThru
        $repair.WaitForExit()
        if ($repair.ExitCode) { throw "Missing client repair failed: $($repair.ExitCode)" }
        if ((Get-FileHash -LiteralPath $client).Hash -ne $expected) { throw 'Repair did not restore the original client.' }
        if ([bool](Get-Listener) -ne $Running) { throw 'Repair changed the collector state.' }
    } finally {
        if (!(Test-Path -LiteralPath $client)) { Move-Item -LiteralPath $backup -Destination $client }
    }
}
function Assert-UserPath {
    $saved = $env:Path
    try {
        $userPath = [Environment]::GetEnvironmentVariable('Path','User')
        $env:Path = [Environment]::GetEnvironmentVariable('Path','Machine') + ';' + $userPath
        if (@(($userPath -split ';') | Where-Object { $_.TrimEnd('\') -eq "$app\bin" }).Count -ne 1 -or
            (Get-Command mm-tui).Source -ne $client) { throw 'Expected one usable user PATH entry.' }
        $version = & mm-tui -version
        if ($LASTEXITCODE) { throw 'Could not launch mm-tui through PATH.' }
        Write-Host "User PATH: $version"
        return $version
    } finally { $env:Path = $saved }
}
New-Item -ItemType Directory -Path $root | Out-Null
try {
    if ($InstallInCleanProfile) {
        $setup = (New-Item -ItemType Directory -Path "$root\MetricsManager-Setup").FullName
        $installedPackage = if ($UpgradePackage) { $UpgradePackage } else { $Package }
        Copy-Item -LiteralPath $install,$uninstall,$installedPackage -Destination $setup
        $copy = Join-Path $setup (Split-Path $installedPackage -Leaf)
        if ($UpgradePackage) { $UpgradePackage = $copy } else { $Package = $copy }
        & $install -Package $Package
        $firstVersion = Assert-UserPath
        $firstCode = Get-ItemPropertyValue $registration -Name ProductCode
    } else {
        $extract = Start-Process "$env:SystemRoot\System32\msiexec.exe" -ArgumentList "/a `"$Package`" /qn TARGETDIR=`"$root`"" -PassThru -Wait
        if ($extract.ExitCode) { throw "MSI image extraction failed: $($extract.ExitCode)" }
        $env:LOCALAPPDATA = $root
        Invoke-Client -msi-action=install
    }
    if (!(Get-Listener)) { throw 'Collector did not start after installation.' }
    $server = Get-Process -Id (Get-Listener).OwningProcess
    if (!$server.Path.StartsWith("$app\", [StringComparison]::OrdinalIgnoreCase)) { throw 'Unexpected collector path.' }
    Invoke-Client -start
    $frame = Invoke-Client -once -width 120
    if ($server.Id -ne (Get-Listener).OwningProcess) { throw 'Duplicate start or transient collector.' }
    if (!($frame -match 'usage +total') -or !($frame -match 'used +[0-9]')) { throw 'Missing CPU or RAM.' }
    foreach ($path in $dashboard, $charts, $plugin, $client, $settings) {
        if (!(Test-Path -LiteralPath $path -PathType Leaf)) { throw "Missing $path" }
    }
    [IO.File]::WriteAllText($dashboard, '{"processes":{"maxDisplayed":5}}')
    [IO.File]::WriteAllText($charts, '{"historyDuration":"10m"}')
    $hashes = (Get-FileHash -LiteralPath $dashboard,$charts).Hash
    $options = (Get-Content -LiteralPath $settings) -replace '^(ENABLE_[A-Z_]+)=.*$', '$1=true'
    [IO.File]::WriteAllLines($settings, [string[]]$options)
    Copy-Item -LiteralPath "$native\packaging\windows\examples\internal.conf" -Destination "$app\config\telegraf.d\internal.conf"
    $null = Invoke-Client -once
    if ($server.WaitForExit(3000)) { throw 'Collector exited before reload.' }
    $pending = (Invoke-WebRequest -UseBasicParsing -Uri $endpoint -TimeoutSec 4).Content
    if ($pending -match '(?m)^(profile_internal_|windows_cpu_diagnostics_)') { throw 'Unapproved settings became active.' }
    Invoke-Client -reload
    $revision = Get-Content -Raw "$app\active\current"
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
    if ($metrics -notmatch '(?m)^profile_internal_' -or $metrics -notmatch '(?m)^windows_cpu_diagnostics_' -or
        $server.Id -ne (Get-Listener).OwningProcess) { throw 'Reload did not preserve the collector or apply options and profile.' }
    [IO.File]::WriteAllText($settings, 'ENABLE_NETWORK=invalid')
    try {
        $check = Start-Process -FilePath $client -ArgumentList '-reload' -NoNewWindow -PassThru -Wait `
            -RedirectStandardError "$root\diagnostics.txt" -RedirectStandardOutput "$root\frame.txt"
        if (!$check.ExitCode -or (Get-Content -Raw "$root\diagnostics.txt") -notmatch 'metrics-options.conf: line 1' -or
            (Get-Content -Raw "$app\active\current") -ne $revision) {
            throw 'Invalid configuration was not rejected with an actionable error.'
        }
        if ($server.WaitForExit(6000)) { throw 'Invalid settings stopped the collector.' }
        $retained = (Invoke-WebRequest -UseBasicParsing -Uri $endpoint -TimeoutSec 4).Content
        if ($retained -notmatch '(?m)^windows_cpu_diagnostics_' -or $server.Id -ne (Get-Listener).OwningProcess) {
            throw 'Invalid settings replaced the last working configuration.'
        }
    } finally { [IO.File]::WriteAllLines($settings, [string[]]$options) }
    $frame = & $client -endpoint $endpoint -once -width 140
    if ($LASTEXITCODE) { throw 'Dashboard failed with custom JSON.' }
    $frame | Select-String 'Windows CPU|Hottest CPU|CPU PMT|ACPI thermal|RAPL power|Per-CPU telemetry|Network |Storage |Filesystem|Disk I/O' | ForEach-Object { Write-Host ($_.Line -replace '[^ -~]', '').Trim() }
    if ($InstallInCleanProfile) {
        if ($UpgradePackage) {
            & $install -Package $UpgradePackage
            $secondVersion = Assert-UserPath
            if ($secondVersion -eq $firstVersion -or (Get-ItemPropertyValue $registration -Name ProductCode) -eq $firstCode) {
                throw 'Upgrade did not change version and product code.'
            }
        }
    } else {
        Invoke-Client -msi-action=prepare
        if (Get-Listener) { throw 'Prepare did not stop the collector.' }
        Invoke-Client -msi-action=resume
    }
    if (!(Get-Listener)) { throw 'Running collector was not restored.' }
    if ($InstallInCleanProfile) { Test-MissingClientRepair $true }
    [IO.File]::WriteAllText($settings, 'ENABLE_NETWORK=invalid')
    try { Invoke-Client -stop } finally { [IO.File]::WriteAllLines($settings, [string[]]$options) }
    Invoke-Client -stop
    if (Get-Listener) { throw 'Port still in use after stop.' }
    if ($InstallInCleanProfile) {
        Test-MissingClientRepair $false
        if ($UpgradePackage) { & $install -Package $UpgradePackage } else { & $install -Package $Package }
    } else {
        Invoke-Client -msi-action=prepare
        Invoke-Client -msi-action=resume
    }
    if (Get-Listener) { throw 'Maintenance restarted a stopped collector.' }
    if ((Get-Content -Raw "$app\active\current") -ne $revision) { throw 'Maintenance changed collector settings.' }
    Invoke-Client -reload
    if (Get-Listener) { throw 'Reload started a stopped collector.' }
    $revision = Get-Content -Raw "$app\active\current"
    [IO.File]::WriteAllText($settings, 'ENABLE_TURBOSTAT=false')
    $occupied = [Net.Sockets.TcpListener]::new([Net.IPAddress]::Loopback,9273)
    try {
        $occupied.Start()
        & $client -start
        if (!$LASTEXITCODE -or (Get-Listener).OwningProcess -ne $PID) { throw 'Foreign listener was not protected.' }
    } finally { $occupied.Stop() }
    $frame = Invoke-Client -once -width 120
    if ((Get-Content -Raw "$app\active\current") -ne $revision) { throw 'Cold start applied pending edits.' }
    if (!($frame -match 'usage +total') -or (Compare-Object $hashes (Get-FileHash -LiteralPath $dashboard,$charts).Hash)) { throw 'Upgrade failed or modified JSON.' }
    $collectorId = (Get-Listener).OwningProcess
    $plugins = @(Get-Process mm-plugin-windows | Where-Object { $_.Path -eq $plugin })
    if ($InstallInCleanProfile) {
        if ((Get-Command mm-tui).Source -ne $client) { throw 'Missing global dashboard.' }
        mm-tui --uninstall --what-if
        if ($LASTEXITCODE) { throw 'Uninstall preview failed.' }
        if (@(Get-ChildItem -LiteralPath $setup -Force).Count -ne 3) { throw 'Preview changed the setup files.' }
        if (!$collectorId -or (Get-Listener).OwningProcess -ne $collectorId -or $plugins.Count -ne 2 -or
            ($plugins | Where-Object HasExited) -or !(Test-Path $client)) { throw 'Uninstall preview changed the installation.' }
        $remove = New-Object Diagnostics.ProcessStartInfo $client, '--uninstall'
        $remove.UseShellExecute = $false
        $remove.RedirectStandardInput = $true
        $remove.RedirectStandardOutput = $true
        $uninstaller = [Diagnostics.Process]::Start($remove)
        $output = $uninstaller.StandardOutput.ReadToEndAsync()
        $uninstaller.StandardInput.WriteLine('Y')
        $uninstaller.StandardInput.Close()
        if (!$uninstaller.WaitForExit(30000) -or $uninstaller.ExitCode -or !$output.Wait(120000) -or
            !$output.Result.Contains('Metrics Manager removed.')) { throw 'Uninstall did not complete.' }
        if (Test-Path -LiteralPath $setup) { throw 'Setup directory was not removed.' }
        if (Test-Path -LiteralPath $app) { throw 'Application data was not removed.' }
        if (!(Test-Path -LiteralPath $installedPackage)) { throw 'Original test package was removed.' }
        if ((Test-Path $registration) -or (Test-Path $client) -or (Test-Path $plugin) -or
            ([string][Environment]::GetEnvironmentVariable('Path','User') -ne [string]$originalPath)) { throw 'Incomplete MSI removal or user PATH changed.' }
    } else {
        Invoke-Client -msi-action=remove
        foreach ($path in $dashboard, $charts, $settings) {
            if (!(Test-Path -LiteralPath $path)) { throw "Stop action removed $path" }
        }
    }
    if ($plugins | Where-Object { !$_.WaitForExit(5000) }) { throw 'Plugin still running after uninstall.' }
    if (Get-Listener) { throw 'Collector still running after removal.' }
    Write-Host "Package test passed. MSI registered and uninstalled: $InstallInCleanProfile. Elevated: $admin"
} finally {
    try {
        if ($InstallInCleanProfile) {
            if (Test-Path $registration) { & $uninstall -KeepSetup -Confirm:$false }
        } elseif (Test-Path -LiteralPath $client) {
            & $client -stop
        }
    } finally {
        $env:LOCALAPPDATA = $previous
        Remove-Item -LiteralPath $root -Recurse -Force
    }
}