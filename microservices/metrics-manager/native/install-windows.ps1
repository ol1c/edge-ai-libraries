#Requires -Version 5.1
[CmdletBinding(SupportsShouldProcess)]
param([Parameter(Position=0)][string]$Package)

$ErrorActionPreference = 'Stop'
if ($env:OS -ne 'Windows_NT' -or $env:PROCESSOR_ARCHITECTURE -ne 'AMD64') { throw 'Run in x64 PowerShell on Windows.' }
if (!$Package) {
    $packages = @(Get-ChildItem -LiteralPath $PSScriptRoot -File -Filter 'metrics-manager-*-x64.msi')
    if ($packages.Count -ne 1) { throw 'Specify -Package with the path to one Metrics Manager x64 MSI.' }
    $Package = $packages[0].FullName
}
$file = Get-Item -LiteralPath $Package
if ($file.PSIsContainer -or $file.Extension -ne '.msi') { throw 'Expected a Windows Installer package.' }
$app = Join-Path $env:LOCALAPPDATA 'MetricsManager'
$log = Join-Path $env:TEMP "metrics-manager-install-$([guid]::NewGuid()).log"
if (!$PSCmdlet.ShouldProcess($file.FullName, 'Install or update Metrics Manager for the current user')) { return }
$process = Start-Process -FilePath "$env:SystemRoot\System32\msiexec.exe" -ArgumentList "/i `"$($file.FullName)`" /qn /norestart /L*v `"$log`"" -PassThru
$process.WaitForExit()
if ($process.ExitCode -notin 0,3010) { throw "Installation failed ($($process.ExitCode)). See $log" }
if ($process.ExitCode -eq 3010) { Write-Warning 'Windows Installer requested a restart.' }
$bin = Join-Path $app 'bin'
if (!(Test-Path -LiteralPath "$bin\mm-tui.exe" -PathType Leaf)) { throw "Dashboard missing after installation. See $log" }
if ($bin -notin ($env:Path -split ';')) { $env:Path += ";$bin" }
Write-Host "Metrics Manager installed. Run mm-tui. Configuration: $app\config"
Write-Host "Installer log: $log"
$failure = Join-Path $app 'logs\startup-error.txt'
if (Test-Path -LiteralPath $failure) { Write-Warning (Get-Content -LiteralPath $failure -Raw) }