#Requires -Version 5.1
[CmdletBinding()]
param(
    [switch]$Tui,
    [switch]$Rebuild,
    [switch]$Once,
    [switch]$Stop
)

$ErrorActionPreference = 'Stop'
if ($Stop -and ($Tui -or $Rebuild -or $Once)) { throw 'Use -Stop by itself.' }
if ($Once -and !$Tui) { throw 'Use -Tui with -Once.' }
if ($env:OS -ne 'Windows_NT' -or $env:PROCESSOR_ARCHITECTURE -ne 'AMD64') {
    throw 'Run this script in x64 PowerShell on Windows.'
}

$app = Join-Path $env:LOCALAPPDATA 'MM-prototype'
$windows = Join-Path $PSScriptRoot 'packaging\windows'

function Install-Archive($Url, $Sha256, $Destination, $Member) {
    $archive = Join-Path $env:TEMP ([guid]::NewGuid().ToString() + '.zip')
    try {
        Write-Host "Downloading $Url"
        & curl.exe -fsSL --retry 2 $Url -o $archive
        if ($LASTEXITCODE -ne 0) { throw "Download failed: $Url" }
        if ((Get-FileHash -LiteralPath $archive -Algorithm SHA256).Hash -ne $Sha256) {
            throw "SHA-256 mismatch: $Url"
        }
        New-Item -ItemType Directory -Force -Path $Destination | Out-Null
        & tar.exe -xf $archive -C $Destination $Member
        if ($LASTEXITCODE -ne 0) { throw "Extraction failed: $Url" }
    } finally {
        Remove-Item -LiteralPath $archive -Force -ErrorAction SilentlyContinue
    }
}

function Build-Program($Name) {
    $binary = Join-Path $app "$Name.exe"
    if ($Rebuild -or !(Test-Path -LiteralPath $binary -PathType Leaf)) {
        $tools = Join-Path $app 'tools\go1.27.5'
        $go = Join-Path $tools 'go\bin\go.exe'
        if (!(Test-Path -LiteralPath $go -PathType Leaf)) {
            Install-Archive 'https://go.dev/dl/go1.27.5.windows-amd64.zip' `
                'd32fac0b088b92c35df5c230fd5e8a71f3b68c5196c5c53dd349cbcb989e1847' $tools 'go'
        }
        Write-Host "Building $Name..."
        & $go build -C $PSScriptRoot -mod=readonly -o $binary "./cmd/$Name"
        if ($LASTEXITCODE -ne 0) { throw "$Name build failed." }
    }
    return $binary
}

function Initialize-Tui {
    $clientPath = Build-Program 'mm-tui'
    foreach ($name in 'tui-dashboard.json', 'tui-charts.json') {
        $destination = Join-Path $app $name
        if (!(Test-Path -LiteralPath $destination)) {
            [IO.File]::Copy((Join-Path $PSScriptRoot "packaging\etc\$name"), $destination, $false)
        }
    }
    return $clientPath
}

function Sync-MetricsOptions {
    $source = Join-Path $windows 'metrics-options.conf'
    $settings = Join-Path $app 'metrics-options.conf'
    if (!(Test-Path -LiteralPath $settings)) {
        [IO.File]::Copy($source, $settings, $false)
    } elseif ($Tui -and (Get-FileHash -LiteralPath $source).Hash -ne (Get-FileHash -LiteralPath $settings).Hash) {
        $temp = Join-Path $app ([IO.Path]::GetRandomFileName())
        try {
            [IO.File]::Copy($source, $temp, $false)
            [IO.File]::Replace($temp, $settings, [System.Management.Automation.Language.NullString]::Value)
        } finally {
            Remove-Item -LiteralPath $temp -ErrorAction SilentlyContinue
        }
    }
    if ($Tui) { Write-Host "Metrics options source: $source" }
    Write-Host "Metrics options: $settings"
}

function Wait-Collector($Collector) {
    $endpoint = 'http://127.0.0.1:9273/metrics'
    $timer = [Diagnostics.Stopwatch]::StartNew()
    $reason = 'Waiting for CPU and memory samples.'
    while ($true) {
        if ($Collector.HasExited) {
            throw "Collector PID $($Collector.Id) exited before metrics became available. $collectorLog"
        }
        try {
            $response = Invoke-WebRequest -UseBasicParsing -Uri $endpoint -TimeoutSec 2 -MaximumRedirection 0
            if ($response.Content -match '(?m)^cpu_usage_idle[{ ]' -and $response.Content -match '(?m)^mem_total[{ ]') {
                break
            }
        } catch {
            $reason = $_.Exception.Message
        }
        if ($timer.Elapsed.TotalSeconds -ge 15) {
            throw "No CPU/RAM metrics at $endpoint. $reason Check the collector on port 9273. $collectorLog"
        }
        [void]$Collector.WaitForExit(250)
    }
}

function Show-Dashboard {
    $options = @()
    if ($Once) { $options = @('-once', '-width', '120') }
    & $client @options
    if ($LASTEXITCODE -ne 0) { throw "mm-tui failed. Check the collector. $collectorLog" }
}

$collectorLog = ''
$config = Join-Path $windows 'telegraf-windows.conf'
$arguments = "--config `"$config`""
$versions = Get-Content -LiteralPath (Join-Path $PSScriptRoot '..\versions.env')
$version = [string](($versions -match '^TELEGRAF_VERSION=') -replace '^TELEGRAF_VERSION=', '')
$telegraf = Join-Path $app "telegraf-$version\telegraf.exe"
$listener = Get-NetTCPConnection -State Listen -LocalPort 9273 -ErrorAction SilentlyContinue
$local = $listener | Where-Object { $_.LocalAddress -in '127.0.0.1','0.0.0.0','::' } | Select-Object -First 1
if ($Stop) {
    if (!$local) {
        Write-Host 'No local collector listening on port 9273.'
        return
    }
    $existing = Get-Process -Id $local.OwningProcess
    try {
        $command = Get-CimInstance Win32_Process -Filter "ProcessId = $($existing.Id)"
        if ($existing.Path -ne $telegraf -or !$command.CommandLine -or
            !$command.CommandLine.TrimEnd().EndsWith(" $arguments", [StringComparison]::OrdinalIgnoreCase)) {
            throw "PID $($existing.Id) does not match this Metrics Manager installation and configuration. Not stopping it."
        }
        $plugins = Get-CimInstance Win32_Process -Filter "ParentProcessId = $($existing.Id) AND Name = 'mm-plugin-windows.exe'" |
            ForEach-Object { Get-Process -Id $_.ProcessId -ErrorAction SilentlyContinue }
        $existing.Kill()
        $existing.WaitForExit()
        foreach ($plugin in $plugins) {
            if (!$plugin.WaitForExit(5000)) { Write-Warning "Plugin PID $($plugin.Id) is still exiting." }
            $plugin.Dispose()
        }
        Write-Host "Stopped metrics-manager-telegraf (PID $($existing.Id))."
    } finally { $existing.Dispose() }
    return
}
if ($Tui -and $Rebuild -and (Get-Process -Name mm-tui -ErrorAction SilentlyContinue | Where-Object { $_.Path -eq (Join-Path $app 'mm-tui.exe') })) {
    throw 'Close the running dashboard with q before rebuilding mm-tui.'
}
if ($listener) {
    if ($Tui -and $local) {
        if ($Rebuild) {
            Write-Warning 'Collector already running. Rebuilding only mm-tui. Stop the collector first to rebuild both programs.'
        }
        $client = Initialize-Tui
        $existing = Get-Process -Id $local.OwningProcess
        try { Wait-Collector $existing } finally { $existing.Dispose() }
        Sync-MetricsOptions
        Show-Dashboard
        return
    }
    throw "Port 9273 is in use (PID $($listener.OwningProcess)). If Metrics Manager is running, use -Tui."
}
if (!(Test-Path -LiteralPath $config -PathType Leaf)) { throw "Missing $config" }
if ($version -ne '1.40.3') { throw 'Update the Windows Telegraf archive checksum for the new version.' }
if (!(Test-Path -LiteralPath $telegraf -PathType Leaf)) {
    Install-Archive "https://dl.influxdata.com/telegraf/releases/telegraf-${version}_windows_amd64.zip" `
        '273867d9bb070625b8fc8627f3189899b1221c2c6540dd98f6e526108a89c9c3' $app "telegraf-$version/telegraf.exe"
}

$previousPlugin = $env:MM_WINDOWS_PLUGIN
$collector = $null
$completed = $false
try {
    $env:MM_WINDOWS_PLUGIN = Build-Program 'mm-plugin-windows'
    if ($Tui) { $client = Initialize-Tui }
    $profiles = Join-Path $app 'telegraf.d'
    New-Item -ItemType Directory -Force -Path $profiles | Out-Null
    Sync-MetricsOptions
    Write-Host "Optional input profiles: $profiles"
    $collectorLog = Join-Path $app 'telegraf.log'
    if ($Tui) { $collectorLog = Join-Path $app "telegraf-tui-$([guid]::NewGuid()).log" }
    Write-Host "Starting metrics-manager-telegraf. Log: $collectorLog"
    $collector = Start-Process -FilePath $telegraf -ArgumentList $arguments `
        -WindowStyle Hidden -RedirectStandardError $collectorLog -PassThru
    Wait-Collector $collector
    if ($Tui) {
        Show-Dashboard
    } else {
        Write-Host "Ready: http://127.0.0.1:9273/metrics (PID $($collector.Id))"
        Write-Host "Stop: & '$PSCommandPath' -Stop"
    }
    $completed = $true
} finally {
    $env:MM_WINDOWS_PLUGIN = $previousPlugin
    if ($collector) {
        if (($Tui -or !$completed) -and !$collector.HasExited) {
            $collector.Kill()
            $collector.WaitForExit()
        }
        $collector.Dispose()
        if ($Tui -and $completed) { Remove-Item -LiteralPath $collectorLog -ErrorAction SilentlyContinue }
    }
}