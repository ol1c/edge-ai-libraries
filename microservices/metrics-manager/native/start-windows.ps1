#Requires -Version 5.1
[CmdletBinding()]
param(
    [switch]$Tui,
    [switch]$Rebuild,
    [switch]$Once
)

$ErrorActionPreference = 'Stop'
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

if ($Tui) {
    $client = Build-Program 'mm-tui'
    $options = @()
    if ($Once) { $options = @('-once', '-width', '120') }
    & $client @options
    if ($LASTEXITCODE -ne 0) { throw 'mm-tui failed. Check the collector terminal.' }
    return
}

$listener = Get-NetTCPConnection -State Listen -LocalPort 9273 -ErrorAction SilentlyContinue
if ($listener) {
    throw "Port 9273 is in use (PID $($listener.OwningProcess)). If Metrics Manager is running, use -Tui."
}
$config = Join-Path $windows 'telegraf-windows.conf'
if (!(Test-Path -LiteralPath $config -PathType Leaf)) { throw "Missing $config" }
$versions = Get-Content -LiteralPath (Join-Path $PSScriptRoot '..\versions.env')
$version = [string](($versions -match '^TELEGRAF_VERSION=') -replace '^TELEGRAF_VERSION=', '')
if ($version -ne '1.40.3') { throw 'Update the Windows Telegraf archive checksum for the new version.' }
$telegraf = Join-Path $app "telegraf-$version\telegraf.exe"
if (!(Test-Path -LiteralPath $telegraf -PathType Leaf)) {
    Install-Archive "https://dl.influxdata.com/telegraf/releases/telegraf-${version}_windows_amd64.zip" `
        '273867d9bb070625b8fc8627f3189899b1221c2c6540dd98f6e526108a89c9c3' $app "telegraf-$version/telegraf.exe"
}

$previousPlugin = $env:MM_WINDOWS_PLUGIN
try {
    $env:MM_WINDOWS_PLUGIN = Build-Program 'mm-plugin-windows'
    Write-Host 'Metrics: http://127.0.0.1:9273/metrics | Ctrl+C to stop'
    Write-Host "Dashboard in another terminal: & '$PSCommandPath' -Tui"
    & $telegraf --config $config
    if ($LASTEXITCODE -ne 0) { throw "Telegraf exited with code $LASTEXITCODE." }
} finally {
    $env:MM_WINDOWS_PLUGIN = $previousPlugin
}