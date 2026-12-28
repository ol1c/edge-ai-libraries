#Requires -Version 5.1
[CmdletBinding(SupportsShouldProcess, ConfirmImpact = 'High', DefaultParameterSetName = 'MSI')]
param(
    [Parameter(ParameterSetName='Prototype')][switch]$Prototype,
    [Parameter(ParameterSetName='MSI')][switch]$KeepSetup,
    [Parameter(ParameterSetName='MSI', DontShow)][int]$WaitForClient
)

$ErrorActionPreference = 'Stop'
if ($env:OS -ne 'Windows_NT' -or !$env:LOCALAPPDATA) { throw 'Run this script on Windows.' }

function Get-SetupFiles($Directory, $ProductCode) {
    if (!$Directory -or $Directory -notmatch '^[A-Za-z]:\\' -or !(Test-Path -LiteralPath $Directory -PathType Container)) { return }
    $folder = Get-Item -LiteralPath $Directory -Force
    if (!$folder.Parent -or $folder.FullName -eq $HOME -or ($folder.Attributes -band [IO.FileAttributes]::ReparsePoint)) { return }
    $files = @(Get-ChildItem -LiteralPath $Directory -Force)
    if ($files.Count -ne 3 -or ($files | Where-Object { $_.PSIsContainer -or ($_.Attributes -band [IO.FileAttributes]::ReparsePoint) })) { return }
    if ('install-windows.ps1' -notin $files.Name -or 'uninstall-windows.ps1' -notin $files.Name) { return }
    $package = $files | Where-Object Name -Match '^metrics-manager-\d+\.\d+\.\d+-x64\.msi$'
    if (!$package) { return }

    $reader = New-Object -ComObject WindowsInstaller.Installer
    $database = $view = $record = $null
    try {
        $database = $reader.OpenDatabase($package.FullName, 0)
        $view = $database.OpenView('SELECT `Value` FROM `Property` WHERE `Property` = ''ProductCode''')
        [void]$view.Execute()
        $record = $view.Fetch()
        if ($record -and $record.StringData(1) -eq $ProductCode) { $files }
    } finally {
        foreach ($item in $record, $view, $database, $reader) {
            if ($null -ne $item) { [void][Runtime.InteropServices.Marshal]::ReleaseComObject($item) }
        }
    }
}

function Remove-AppData($Root, $Relative = '') {
    $path = if ($Relative) { Join-Path $Root $Relative } else { $Root }
    if (!(Test-Path -LiteralPath $path -PathType Container)) { return }
    $folder = Get-Item -LiteralPath $path -Force
    if ($folder.Attributes -band [IO.FileAttributes]::ReparsePoint) { return }
    foreach ($entry in Get-ChildItem -LiteralPath $path -Force) {
        if ($entry.Attributes -band [IO.FileAttributes]::ReparsePoint) { continue }
        $name = $entry.FullName.Substring($Root.Length + 1)
        if ($entry.PSIsContainer) {
            if ($name -match '^(logs|config(\\telegraf\.d)?|active(\\settings-\d+(\\telegraf\.d)?)?)$') {
                Remove-AppData $Root $name
            }
        } elseif ($name -match '^logs\\(collector\.lock|telegraf\.log|resume|startup-error\.txt|metrics-manager-install-[a-f0-9-]{36}\.log)$' -or
                  $name -match '^config\\tui-(dashboard|charts)\.json$' -or $name -eq 'active\current' -or
                  $name -match '^(config|active\\settings-\d+)\\(metrics-options\.conf|telegraf\.d\\[^\\]+\.conf(\.disabled)?)$') {
            [IO.File]::Delete($entry.FullName)
        }
    }
    if (!(Get-ChildItem -LiteralPath $path -Force)) { [IO.Directory]::Delete($path) }
}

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
    $app = Join-Path $env:LOCALAPPDATA 'MetricsManager'
    $action = "Stop installed processes, uninstall and delete settings, profiles, snapshots and logs in $app"
    $setupHashes = @{}
    if (!$KeepSetup) {
        try {
            $setup = $installer.ProductInfo($code, 'InstallSource')
            $setupFiles = @(Get-SetupFiles $setup $code)
            if ($setupFiles.Count -eq 3) {
                foreach ($file in $setupFiles) {
                    $setupHashes[$file.Name] = (Get-FileHash -LiteralPath $file.FullName -Algorithm SHA256).Hash
                }
                $action += "; after success delete $setup ($($setupFiles.Name -join ', '))"
            } else {
                Write-Warning "No matching local setup bundle found. Leaving installer source unchanged: $setup"
            }
        } catch {
            $setupHashes.Clear()
            Write-Warning "Cannot verify setup. Leaving installer source unchanged: $_"
        }
    }
    if (!$PSCmdlet.ShouldProcess("Metrics Manager $code", $action)) { return }
    if ($WaitForClient) {
        $client = Get-Process -Id $WaitForClient
        $ready = [Threading.EventWaitHandle]::OpenExisting("Local\MetricsManager-Uninstall-$WaitForClient")
        try {
            Write-Host 'Uninstall started. Wait for the completion message before closing this terminal.'
            [void]$ready.Set()
            if (!$client.WaitForExit(10000)) { throw 'Dashboard did not exit. Nothing removed.' }
        } finally { $ready.Dispose() }
    }
    $log = Join-Path $env:TEMP "metrics-manager-uninstall-$([guid]::NewGuid()).log"
    $process = Start-Process -FilePath "$env:SystemRoot\System32\msiexec.exe" -ArgumentList "/x $code /qn /norestart /L*v `"$log`"" -PassThru
    $process.WaitForExit()
    if ($process.ExitCode -notin 0,3010) { throw "Uninstall failed ($($process.ExitCode)). See $log" }
    if ($process.ExitCode -eq 3010) { Write-Warning 'Windows Installer requested a restart.' }
    $bin = Join-Path $env:LOCALAPPDATA 'MetricsManager\bin'
    $env:Path = (($env:Path -split ';') | Where-Object { $_ -ne $bin }) -join ';'
    try {
        Remove-AppData $app
        if (Test-Path -LiteralPath $app) { Write-Warning "Some files were not removed: $app" }
        if (!$process.ExitCode) { [IO.File]::Delete($log) }
    } catch { Write-Warning "Uninstall succeeded, but data cleanup was incomplete: $_" }
    if ($setupHashes.Count -eq 3) {
        try {
            $current = @(Get-SetupFiles $setup $code)
            if ($current.Count -ne 3) { throw 'Setup contents changed during uninstall.' }
            foreach ($file in $current) {
                if ($setupHashes[$file.Name] -ne (Get-FileHash -LiteralPath $file.FullName -Algorithm SHA256).Hash) {
                    throw 'Setup contents changed during uninstall.'
                }
            }
            foreach ($file in $current) { [IO.File]::Delete($file.FullName) }
            [IO.Directory]::Delete($setup)
            Write-Host "Setup removed: $setup"
        } catch {
            Write-Warning "Uninstall succeeded, but setup cleanup was incomplete: $_"
        }
    }
    Write-Host 'Metrics Manager removed.'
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