#Requires -Version 5.1
[CmdletBinding()]
param(
    [ValidatePattern('^\d+\.\d+\.\d+$')][string]$Version = '0.1.3',
    [string]$OutputDirectory = "$HOME\MetricsManager-Setup",
    [string]$WixBin,
    [string]$Go,
    [string]$TelegrafArchive
)

$ErrorActionPreference = 'Stop'
if ($env:OS -ne 'Windows_NT' -or $env:PROCESSOR_ARCHITECTURE -ne 'AMD64') { throw 'Run in x64 PowerShell on Windows.' }
if (Test-Path -LiteralPath $OutputDirectory) {
    if (!(Test-Path -LiteralPath $OutputDirectory -PathType Container) -or (Get-ChildItem -LiteralPath $OutputDirectory -Force)) {
        throw "Choose an empty -OutputDirectory. For another MSI only, run packaging\windows\build-msi.ps1."
    }
}
$scripts = Get-Item -LiteralPath "$PSScriptRoot\install-windows.ps1", "$PSScriptRoot\uninstall-windows.ps1"
& "$PSScriptRoot\packaging\windows\build-msi.ps1" -Version $Version -OutputDirectory $OutputDirectory `
    -WixBin $WixBin -Go $Go -TelegrafArchive $TelegrafArchive
$setup = (Resolve-Path -LiteralPath $OutputDirectory).Path
Copy-Item -LiteralPath $scripts.FullName -Destination $setup
Write-Host "Setup files ready in $setup. To install, run: & `"$setup\install-windows.ps1`""