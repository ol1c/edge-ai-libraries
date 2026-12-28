#Requires -Version 5.1
[CmdletBinding()]
param(
    [Parameter(Mandatory)][ValidatePattern('^\d+\.\d+\.\d+$')][string]$Version,
    [string]$WixBin,
    [string]$Go,
    [string]$TelegrafArchive,
    [string]$OutputDirectory = (Get-Location).Path
)

$ErrorActionPreference = 'Stop'
if ($env:PROCESSOR_ARCHITECTURE -ne 'AMD64') { throw 'Build in x64 PowerShell on Windows.' }
Get-Command -CommandType Application -Name 'curl.exe', 'tar.exe' | Out-Null

$paths = foreach ($scope in 'Process', 'Machine', 'User') {
    foreach ($entry in [Environment]::GetEnvironmentVariable('Path', $scope) -split ';') {
        $directory = $entry.Trim().Trim('"')
        if ($directory -match '^[A-Za-z]:[\\/]') { $directory }
    }
}
$goCommand = if ($Go) { $Go } else { 'go' }
$goPath = (Get-Command -Name $goCommand -CommandType Application -ErrorAction SilentlyContinue | Select-Object -First 1).Source
if (!$goPath -and !$Go) {
    $goDirs = @($paths) + @("$env:ProgramFiles\Go\bin", "$env:LOCALAPPDATA\Programs\Go\bin")
    foreach ($dir in $goDirs) {
        if (Test-Path -LiteralPath "$dir\go.exe" -PathType Leaf) {
            $goPath = "$dir\go.exe"
            break
        }
    }
}
if (!$goPath) { throw "Cannot find '$goCommand'. Install Go 1.25 or later, add go to PATH or specify -Go with the path to go.exe." }
$Go = $goPath

$wixDirs = if ($WixBin) {
    $WixBin
} else {
    $paths
    foreach ($scope in 'Process', 'User', 'Machine') {
        $wixRoot = [Environment]::GetEnvironmentVariable('WIX', $scope)
        if ($wixRoot) { "$wixRoot\bin" }
    }
    "${env:ProgramFiles(x86)}\WiX Toolset v3.14\bin"
    "$env:ProgramFiles\WiX Toolset v3.14\bin"
    "$HOME\WiX314"
}
$WixBin = $wixDirs | Where-Object {
    (Test-Path -LiteralPath "$_\candle.exe" -PathType Leaf) -and (Test-Path -LiteralPath "$_\light.exe" -PathType Leaf)
} | Select-Object -First 1
if (!$WixBin) { throw 'WiX 3 not found. Add its bin directory to PATH, set WIX or specify -WixBin containing both candle.exe and light.exe.' }
Write-Verbose "Go: $Go; WiX: $WixBin"
$native = (Resolve-Path "$PSScriptRoot\..\..").Path
$component = Split-Path $native
$versions = Get-Content "$component\versions.env" | ConvertFrom-StringData
$telegraf = ($versions | Where-Object TELEGRAF_VERSION).TELEGRAF_VERSION
if ($telegraf -ne '1.40.3') { throw 'Update the Windows archive checksum for the pinned Telegraf version.' }
$target = & $Go env GOOS GOARCH
if ($LASTEXITCODE -or ($target -join '/') -ne 'windows/amd64') { throw 'Go must target windows/amd64.' }
$stage = Join-Path $env:TEMP "mm-build-$([guid]::NewGuid())"
$output = (New-Item -ItemType Directory -Force -Path $OutputDirectory).FullName
$msi = Join-Path $output "metrics-manager-$Version-x64.msi"
New-Item -ItemType Directory -Path $stage | Out-Null
try {
    if (!$TelegrafArchive) {
        $TelegrafArchive = Join-Path $stage 'telegraf.zip'
        & curl.exe -fsSL --retry 2 "https://dl.influxdata.com/telegraf/releases/telegraf-${telegraf}_windows_amd64.zip" -o $TelegrafArchive
        if ($LASTEXITCODE) { throw 'Telegraf download failed.' }
    }
    if ((Get-FileHash -LiteralPath $TelegrafArchive -Algorithm SHA256).Hash -ne '273867d9bb070625b8fc8627f3189899b1221c2c6540dd98f6e526108a89c9c3') {
        throw 'Windows Telegraf SHA-256 mismatch.'
    }
    & tar.exe -xf $TelegrafArchive -C $stage "telegraf-$telegraf/telegraf.exe"
    if ($LASTEXITCODE) { throw 'Telegraf extraction failed.' }
    Move-Item -LiteralPath "$stage\telegraf-$telegraf\telegraf.exe" -Destination $stage
    foreach ($name in 'mm-plugin-windows','mm-tui') {
        & $Go build -C $native -mod=readonly -trimpath -ldflags "-X main.version=$Version" -o "$stage\$name.exe" "./cmd/$name"
        if ($LASTEXITCODE) { throw "Build failed: $name" }
    }
    Copy-Item -LiteralPath "$component\..\..\LICENSE" -Destination "$stage\LICENSE.txt"
    Copy-Item -LiteralPath "$native\uninstall-windows.ps1" -Destination $stage
    $notice = Join-Path $stage 'third-party.txt'
    & curl.exe -fsSL --retry 2 "https://raw.githubusercontent.com/influxdata/telegraf/v$telegraf/LICENSE" -o $notice
    if ($LASTEXITCODE) { throw 'Telegraf license download failed.' }
    $modules = & $Go list -C $native -mod=readonly -deps -f '{{with .Module}}{{if .Version}}{{.Path}} {{.Version}}{{end}}{{end}}' ./cmd/mm-tui ./cmd/mm-plugin-windows
    if ($LASTEXITCODE) { throw 'Module listing failed.' }
    Add-Content -LiteralPath $notice -Encoding UTF8 -Value "`nTelegraf $telegraf (https://github.com/influxdata/telegraf)`nGo modules:"
    $modules | Sort-Object -Unique | Add-Content -LiteralPath $notice -Encoding UTF8
    Copy-Item -LiteralPath "$PSScriptRoot\telegraf-windows.conf", "$PSScriptRoot\metrics-options.conf", "$native\packaging\etc\tui-dashboard.json", "$native\packaging\etc\tui-charts.json" -Destination $stage
    & "$WixBin\candle.exe" -nologo -arch x64 "-dVersion=$Version" "-dStage=$stage" -out "$stage\package.wixobj" "$PSScriptRoot\package.wxs"
    if ($LASTEXITCODE) { throw 'WiX compilation failed.' }
    & "$WixBin\light.exe" -nologo -spdb -out $msi "$stage\package.wixobj"
    if ($LASTEXITCODE) { throw 'WiX linking failed.' }
    Get-Item -LiteralPath $msi
} finally {
    Remove-Item -LiteralPath $stage -Recurse -Force
}