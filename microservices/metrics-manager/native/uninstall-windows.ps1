#Requires -Version 5.1
[CmdletBinding(SupportsShouldProcess, ConfirmImpact = 'High')]
param([switch]$Prototype)

$ErrorActionPreference = 'Stop'
if ($env:OS -ne 'Windows_NT' -or !$env:LOCALAPPDATA) { throw 'Run this script on Windows.' }
if (!$Prototype) {
    if ($env:PROCESSOR_ARCHITECTURE -ne 'AMD64') { throw 'Run in x64 PowerShell on Windows.' }
    $key = 'HKCU:\Software\MetricsManager'
    if (!(Test-Path -LiteralPath $key)) {
        Write-Host 'Metrics Manager MSI is not installed. Use -Prototype only to remove the legacy build.'
        return
    }
    $product = Get-ItemPropertyValue -LiteralPath $key -Name ProductCode
    $code = [guid]::ParseExact($product, 'B').ToString('B').ToUpperInvariant()
    $installer = New-Object -ComObject WindowsInstaller.Installer
    if ($installer.ProductInfo($code, 'ProductName') -ne 'Metrics Manager') {
        throw 'Unexpected Windows Installer registration. Nothing removed.'
    }
    if (!$PSCmdlet.ShouldProcess("Metrics Manager $code", 'Stop installed processes and uninstall; keep user settings')) { return }
    $log = Join-Path $env:TEMP "metrics-manager-uninstall-$([guid]::NewGuid()).log"
    $process = Start-Process -FilePath "$env:SystemRoot\System32\msiexec.exe" -ArgumentList "/x $code /qn /norestart /L*v `"$log`"" -PassThru
    $process.WaitForExit()
    if ($process.ExitCode -notin 0,3010) { throw "Uninstall failed ($($process.ExitCode)). See $log" }
    if ($process.ExitCode -eq 3010) { Write-Warning 'Windows Installer requested a restart.' }
    $bin = Join-Path $env:LOCALAPPDATA 'MetricsManager\bin'
    $env:Path = (($env:Path -split ';') | Where-Object { $_ -ne $bin }) -join ';'
    Write-Host "Metrics Manager removed. User configuration retained. Installer log: $log"
    return
}
$app = Join-Path $env:LOCALAPPDATA 'MM-prototype'
if (!(Test-Path -LiteralPath $app)) { return }

function Assert-RegularPath($Path) {
    if ((Get-Item -Force -LiteralPath $Path).Attributes -band [IO.FileAttributes]::ReparsePoint) {
        throw "Refusing to remove a linked path: $Path"
    }
}

Assert-RegularPath $app
$targets = foreach ($relative in 'mm-tui.exe', 'mm-tui.exe~', 'mm-plugin-windows.exe', 'mm-plugin-windows.exe~', 'telegraf-1.40.3\telegraf.exe', 'tools\go1.27.5\go') {
    $path = $app
    foreach ($part in $relative.Split('\')) {
        $path = Join-Path $path $part
        if (!(Test-Path -LiteralPath $path)) { break }
        Assert-RegularPath $path
    }
    if (Test-Path -LiteralPath $path) {
        $item = Get-Item -Force -LiteralPath $path
        if ($item.PSIsContainer -ne ($part -eq 'go')) { throw "Unexpected file type: $path" }
        if ($item.PSIsContainer) {
            Get-ChildItem -LiteralPath $path -Force -Recurse -Attributes ReparsePoint | ForEach-Object { Assert-RegularPath $_.FullName }
        }
        $item
    }
}
if (!$targets) { return }
$executables = foreach ($target in $targets) {
    if ($target.PSIsContainer) { Join-Path $target.FullName 'bin\go.exe' }
    else { $target.FullName }
}
function Get-InstallationProcess {
    Get-Process -Name telegraf,mm-tui,mm-plugin-windows,go -ErrorAction SilentlyContinue |
        Where-Object { $_.Path -and $_.Path -in $executables } |
        Sort-Object { $_.ProcessName -ne 'telegraf' }
}

$active = @(Get-InstallationProcess)
$action = 'Remove Metrics Manager console binaries and bundled Go SDK'
if ($active) {
    $names = $active | ForEach-Object { "$($_.ProcessName) (PID $($_.Id))" }
    $action = "Stop $($names -join ', '), then remove Metrics Manager console binaries and bundled Go SDK"
}
if (!$PSCmdlet.ShouldProcess(($targets.FullName -join ', '), $action)) { return }
foreach ($process in $active) {
    if ($process.HasExited) { continue }
    Write-Host "Stopping $($process.ProcessName) (PID $($process.Id))..."
    try {
        $process.Kill()
    } catch {
        if (!$process.HasExited) { throw }
    }
    if (!$process.WaitForExit(5000)) { throw "PID $($process.Id) is still running. No files removed." }
}
if (Get-InstallationProcess) { throw 'Metrics Manager processes are still running. No files removed. Retry uninstall.' }
foreach ($target in $targets) {
    Remove-Item -LiteralPath $target.FullName -Force -Recurse:$target.PSIsContainer -Confirm:$false
}
foreach ($relative in 'telegraf-1.40.3', 'tools\go1.27.5', 'tools', 'telegraf.d', '.') {
    $path = Join-Path $app $relative
    if ((Test-Path -LiteralPath $path -PathType Container) -and !(Get-ChildItem -LiteralPath $path -Force)) {
        [IO.Directory]::Delete($path)
    }
}