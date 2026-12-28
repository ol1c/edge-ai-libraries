#Requires -Version 5.1
[CmdletBinding(SupportsShouldProcess, DefaultParameterSetName='Directory')]
param(
    [Parameter(ParameterSetName='Directory')][ValidateNotNullOrEmpty()][string]$PackageDirectory = $PSScriptRoot,
    [Parameter(ParameterSetName='File', Position=0, Mandatory)][ValidateNotNullOrEmpty()][string]$Package
)

$ErrorActionPreference = 'Stop'
if ($env:OS -ne 'Windows_NT' -or $env:PROCESSOR_ARCHITECTURE -ne 'AMD64') { throw 'Run in x64 PowerShell on Windows.' }
if ($PSCmdlet.ParameterSetName -eq 'Directory') {
    if (!(Test-Path -LiteralPath $PackageDirectory -PathType Container)) { throw "Package directory not found: $PackageDirectory" }
    $packages = @(Get-ChildItem -LiteralPath $PackageDirectory -File -Filter 'metrics-manager-*-x64.msi')
    if ($packages.Count -ne 1) { throw "Found $($packages.Count) Metrics Manager x64 packages in $PackageDirectory. Specify one MSI with -Package." }
    $Package = $packages[0].FullName
}
$file = Get-Item -LiteralPath $Package
if ($file.PSIsContainer -or $file.Extension -ne '.msi') { throw 'Expected a Windows Installer package.' }
$app = Join-Path $env:LOCALAPPDATA 'MetricsManager'
Write-Verbose "Selected package: $($file.FullName)"
$listeners = Get-NetTCPConnection -LocalPort 9273 -State Listen -ErrorAction SilentlyContinue |
    Where-Object { $_.LocalAddress -in '127.0.0.1','0.0.0.0','::' }
foreach ($listener in $listeners) {
    $owner = Get-Process -Id $listener.OwningProcess -ErrorAction SilentlyContinue
    if ($owner -and $owner.Path -eq "$app\runtime\telegraf.exe") {
        Write-Verbose 'The installed collector is listening on port 9273.'
    } else {
        Write-Warning "Port 9273 is listening (PID $($listener.OwningProcess)). Installation will continue, but collector startup may fail. Once the port is free, run mm-tui -start."
    }
}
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
if (Test-Path -LiteralPath "$app\logs" -PathType Container) {
    try {
        $log = (Move-Item -LiteralPath $log -Destination "$app\logs" -PassThru -ErrorAction Stop).FullName
    } catch { Write-Warning "Could not move installer log: $_" }
}
Write-Host "Installer log: $log"
$failure = Join-Path $app 'logs\startup-error.txt'
if (Test-Path -LiteralPath $failure) { Write-Warning (Get-Content -LiteralPath $failure -Raw) }