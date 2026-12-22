<#
.SYNOPSIS
Remove the Galactus node helper that install.ps1 set up for this user.

.DESCRIPTION
    powershell -ExecutionPolicy Bypass -File uninstall.ps1 [-Purge] [-RemoveDefenderExclusion]

Removes the scheduled task "Galactus node", stops the helper, deletes
%LOCALAPPDATA%\Galactus (binary, run-node.ps1, logs) and removes it from
your user PATH. Scoop and the toolchains it installed are left alone
(remove them with `scoop uninstall scoop` if nothing else uses them).

The node stays listed on the control plane until you delete it in the web
UI (Nodes).

.PARAMETER Purge
Also delete %LOCALAPPDATA%\galactus-node: the enrolment and all workspaces.

.PARAMETER RemoveDefenderExclusion
Also remove the Defender exclusion of the workspaces (asks for admin).
#>
# Write-Host is deliberate: this is an interactive installer that talks to
# the person running it, and its messages are not pipeline output.
[Diagnostics.CodeAnalysis.SuppressMessageAttribute('PSAvoidUsingWriteHost', '')]
[CmdletBinding()]
param(
    [switch]$Purge,
    [switch]$RemoveDefenderExclusion
)

Set-StrictMode -Version 2.0
$ErrorActionPreference = 'Stop'

$TaskName = 'Galactus node'
$InstallDir = Join-Path $env:LOCALAPPDATA 'Galactus'
$Exe = Join-Path $InstallDir 'galactus-node.exe'
$StateDir = Join-Path $env:LOCALAPPDATA 'galactus-node'
$WorkDir = Join-Path $StateDir 'work'

# The task first: otherwise run-node.ps1 starts the helper again.
if (Get-ScheduledTask -TaskName $TaskName -ErrorAction SilentlyContinue) {
    Stop-ScheduledTask -TaskName $TaskName -ErrorAction SilentlyContinue
    Unregister-ScheduledTask -TaskName $TaskName -Confirm:$false
    Write-Host "removed the scheduled task '$TaskName'"
}
Get-Process -Name galactus-node -ErrorAction SilentlyContinue |
    Where-Object { $_.Path -eq $Exe } |
    Stop-Process -Force -ErrorAction SilentlyContinue
# run-node.ps1 may outlive the task's stop for a moment.
Get-CimInstance Win32_Process -Filter "Name = 'powershell.exe'" -ErrorAction SilentlyContinue |
    Where-Object { $_.CommandLine -and $_.CommandLine.Contains('run-node.ps1') } |
    ForEach-Object { Stop-Process -Id $_.ProcessId -Force -ErrorAction SilentlyContinue }
Start-Sleep -Milliseconds 500

if (Test-Path -LiteralPath $InstallDir) {
    Remove-Item -LiteralPath $InstallDir -Recurse -Force
    Write-Host "removed $InstallDir"
}

$envKey = Get-Item -Path 'HKCU:\Environment'
$userPath = [string]$envKey.GetValue('Path', '', 'DoNotExpandEnvironmentNames')
$parts = @($userPath -split ';' | Where-Object { $_ -ne '' })
if ($parts -contains $InstallDir) {
    $newPath = @($parts | Where-Object { $_ -ne $InstallDir }) -join ';'
    $key = [Microsoft.Win32.Registry]::CurrentUser.OpenSubKey('Environment', $true)
    $key.SetValue('Path', $newPath, [Microsoft.Win32.RegistryValueKind]::ExpandString)
    $key.Close()
    [Environment]::SetEnvironmentVariable('GALACTUS_PATH_REFRESH', '1', 'User')
    [Environment]::SetEnvironmentVariable('GALACTUS_PATH_REFRESH', $null, 'User')
    Write-Host "removed $InstallDir from your user PATH"
}

if ($Purge -and (Test-Path -LiteralPath $StateDir)) {
    Remove-Item -LiteralPath $StateDir -Recurse -Force
    Write-Host "removed $StateDir (enrolment, workspaces)"
} elseif (Test-Path -LiteralPath $StateDir) {
    Write-Host "kept $StateDir (enrolment and workspaces; -Purge deletes it)"
}

if ($RemoveDefenderExclusion) {
    $cmd = "Remove-MpPreference -ExclusionPath '" + $WorkDir.Replace("'", "''") + "'"
    $encoded = [Convert]::ToBase64String([Text.Encoding]::Unicode.GetBytes($cmd))
    $p = Start-Process -FilePath 'powershell.exe' -Verb RunAs -Wait -PassThru `
        -ArgumentList "-NoProfile -ExecutionPolicy Bypass -EncodedCommand $encoded"
    if ($p.ExitCode -eq 0) { Write-Host 'removed the Defender exclusion' } else { Write-Host "As administrator: $cmd" }
}
Write-Host 'Delete the node in the web UI (Nodes) if it should not come back.'
