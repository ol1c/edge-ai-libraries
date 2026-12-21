#Requires -Version 5.1
[CmdletBinding(SupportsShouldProcess, ConfirmImpact = 'High')]
param()

$ErrorActionPreference = 'Stop'
if ($env:OS -ne 'Windows_NT' -or !$env:LOCALAPPDATA) { throw 'Run this script on Windows.' }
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
$active = Get-Process -Name telegraf,mm-tui,mm-plugin-windows,go -ErrorAction SilentlyContinue | Where-Object {
    $_.Path -and $_.Path.StartsWith("$app\", [StringComparison]::OrdinalIgnoreCase)
}
if ($active -and !$WhatIfPreference) { throw 'Close the dashboard (q), stop the background collector (start-windows.ps1 -Stop) and finish any prototype builds first.' }
if (!$PSCmdlet.ShouldProcess(($targets.FullName -join ', '), 'Remove Metrics Manager console binaries and bundled Go SDK')) { return }
foreach ($target in $targets) {
    Remove-Item -LiteralPath $target.FullName -Force -Recurse:$target.PSIsContainer -Confirm:$false
}
foreach ($relative in 'telegraf-1.40.3', 'tools\go1.27.5', 'tools', 'telegraf.d', '.') {
    $path = Join-Path $app $relative
    if ((Test-Path -LiteralPath $path -PathType Container) -and !(Get-ChildItem -LiteralPath $path -Force)) {
        [IO.Directory]::Delete($path)
    }
}