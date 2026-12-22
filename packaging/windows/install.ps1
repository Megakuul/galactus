<#
.SYNOPSIS
Install the Galactus node helper for the current Windows user.

.DESCRIPTION
Read this before running it; every step says what it does, and every step
is safe to repeat. Run it in a normal (not elevated) PowerShell as the user
whose compute the node lends. Jobs on Windows run natively as that user,
without isolation, limited by a Job Object (decision D5).

    powershell -ExecutionPolicy Bypass -File install.ps1 -Binary .\galactus-node-windows-amd64.exe
    powershell -ExecutionPolicy Bypass -File install.ps1 -Url https://.../galactus-node-windows-amd64.exe -Sha256 <hex>

What it does:
  1. verifies the binary's SHA-256 (a download without a checksum is refused)
     and removes the downloaded-from-the-internet mark (see SmartScreen below)
  2. places it in %LOCALAPPDATA%\Galactus and adds that to your user PATH
  3. registers the scheduled task "Galactus node": at your logon, in your
     desktop session, hidden, restarted when it exits. A task and not a
     service, because services run in session 0 and cannot show windows or
     take screenshots, which GUI tests need (docs/spikes/windows-vm.md).
  4. optionally installs Scoop (-InstallScoop) and adds a Microsoft Defender
     exclusion for the workspaces (-AddDefenderExclusion; asks for admin)
  5. prints the enrol command (or enrols, with -NodeUrl and -Token)

SmartScreen. Release binaries are not code-signed. A browser marks a
download with the Mark of the Web, and Windows SmartScreen then shows
"Windows protected your PC" when the file is opened from Explorer. This
script checks the checksum first and then removes the mark (Unblock-File):
from then on you vouch for the file, on the strength of the checksum shown
by your own control plane or release. If Smart App Control is on (Windows
11), it blocks unsigned programs outright and has no per-program exception;
the helper then cannot run until Smart App Control is turned off. Microsoft
Defender sometimes flags unsigned Go programs heuristically; if it
quarantines galactus-node.exe, check the checksum again before restoring it.

Undo with uninstall.ps1 next to this file.

.PARAMETER Binary
Path of the helper binary to install (add -Sha256 to check it as well).

.PARAMETER Url
HTTPS URL to download the helper from. Requires -Sha256.

.PARAMETER Sha256
Expected SHA-256 of the binary, 64 hex digits.

.PARAMETER NodeUrl
With -Token: enrol right away, e.g. https://galactus.example.org:8421.

.PARAMETER Token
One-time enrolment token from the web UI (Nodes, Enrol).

.PARAMETER InstallScoop
Install Scoop for this user now, with its official installer. Projects
declare their Windows toolchain in scoopfile.json; without this switch the
helper installs Scoop itself the first time a job needs it.

.PARAMETER AddDefenderExclusion
Exclude the helper's workspace directory from Microsoft Defender real-time
scanning. Asks for administrator rights. Trade-off: builds read and write
many small files and are often several times slower while Defender scans
each of them; with the exclusion, Defender no longer scans anything agents
build or download into the workspaces.
#>
# Write-Host is deliberate: this is an interactive installer that talks to
# the person running it, and its messages are not pipeline output.
[Diagnostics.CodeAnalysis.SuppressMessageAttribute('PSAvoidUsingWriteHost', '')]
[CmdletBinding()]
param(
    [string]$Binary,
    [string]$Url,
    [string]$Sha256,
    [string]$NodeUrl,
    [string]$Token,
    [switch]$InstallScoop,
    [switch]$AddDefenderExclusion
)

Set-StrictMode -Version 2.0
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'  # Invoke-WebRequest is very slow with the progress bar

$TaskName = 'Galactus node'
$InstallDir = Join-Path $env:LOCALAPPDATA 'Galactus'
$Exe = Join-Path $InstallDir 'galactus-node.exe'
$Runner = Join-Path $InstallDir 'run-node.ps1'
$LogDir = Join-Path $InstallDir 'logs'
# The helper's own default state directory (enrolment, workspaces).
$StateDir = Join-Path $env:LOCALAPPDATA 'galactus-node'
$WorkDir = Join-Path $StateDir 'work'
$Notes = New-Object System.Collections.Generic.List[string]

function Step([string]$m) { Write-Host ''; Write-Host "==> $m" }
function Say([string]$m) { Write-Host $m }

# The script the scheduled task runs. Written to $Runner. It keeps the
# helper running (restart 15 s after any exit, as on Linux and macOS) and
# appends its output to logs\galactus-node.log: the helper logs to stderr,
# and a hidden process has nowhere else to write. cmd.exe does the
# redirection because Start-Process can only overwrite a file, not append.
$RunnerScript = @'
# run-node.ps1: started hidden at logon by the "Galactus node" scheduled
# task (packaging/windows/install.ps1). Keeps galactus-node.exe running and
# appends its log to logs\galactus-node.log next to this file.
$ErrorActionPreference = 'Continue'
$exe = Join-Path $PSScriptRoot 'galactus-node.exe'
$logDir = Join-Path $PSScriptRoot 'logs'
New-Item -ItemType Directory -Force -Path $logDir | Out-Null
$log = Join-Path $logDir 'galactus-node.log'
while ($true) {
    # Keep about 20 MB of logs: the current file and one older one.
    if ((Test-Path $log) -and ((Get-Item $log).Length -gt 10MB)) {
        Move-Item -Force $log "$log.1"
    }
    $p = Start-Process -FilePath "$env:ComSpec" -WindowStyle Hidden -Wait -PassThru `
        -ArgumentList "/d /s /c `"`"$exe`" run >> `"$log`" 2>&1`""
    Add-Content -Path $log -Value ("{0} run-node.ps1: galactus-node exited with code {1}; starting it again in 15 s" -f (Get-Date -Format s), $p.ExitCode)
    Start-Sleep -Seconds 15
}
'@

# --- 1. checks ---------------------------------------------------------------
Step 'Checking this PC'
$principal = New-Object Security.Principal.WindowsPrincipal([Security.Principal.WindowsIdentity]::GetCurrent())
if ($principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
    throw 'Run this in a normal, not elevated, PowerShell: the helper and its jobs must run as you with your normal rights. The Defender step asks for administrator rights by itself.'
}
$arch = $env:PROCESSOR_ARCHITECTURE
if ($env:PROCESSOR_ARCHITEW6432) { $arch = $env:PROCESSOR_ARCHITEW6432 }  # 32-bit PowerShell on 64-bit Windows
switch ($arch) {
    'AMD64' { $want = 'windows-amd64' }
    'ARM64' { $want = 'windows-arm64' }
    default { throw "Unsupported CPU architecture $arch" }
}
$who = "$env:USERDOMAIN\$env:USERNAME"
Say "user $who, Windows $([Environment]::OSVersion.Version), binary needed: galactus-node-$want.exe"

# --- 2. the binary -----------------------------------------------------------
Step 'Verifying the helper binary'
if ($Sha256) {
    $Sha256 = $Sha256.Trim().ToLowerInvariant()
    if ($Sha256 -notmatch '^[0-9a-f]{64}$') { throw '-Sha256 must be 64 hex digits' }
}
if ($Url -and $Binary) { throw 'Give either -Binary or -Url, not both' }
if ($Url -and -not $Sha256) { throw '-Url needs -Sha256: nothing is downloaded without a checksum to check it against' }
if ($Url -and -not $Url.StartsWith('https://')) { throw '-Url must be an https:// URL' }

$tmp = Join-Path ([IO.Path]::GetTempPath()) ('galactus-node-' + [guid]::NewGuid().ToString('N') + '.exe')
try {
    if ($Url) {
        Say "downloading $Url"
        # Windows PowerShell 5.1 may default to TLS 1.0.
        [Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12
        Invoke-WebRequest -UseBasicParsing -Uri $Url -OutFile $tmp
    } elseif ($Binary) {
        if (-not (Test-Path -LiteralPath $Binary -PathType Leaf)) { throw "$Binary does not exist" }
        Copy-Item -LiteralPath $Binary -Destination $tmp
    } elseif (Test-Path -LiteralPath $Exe) {
        Say "no -Binary or -Url given: keeping $Exe"
        Copy-Item -LiteralPath $Exe -Destination $tmp
    } else {
        throw 'Give -Binary PATH or -Url URL -Sha256 HEX (Get-Help .\install.ps1 -Full)'
    }

    $actual = (Get-FileHash -Algorithm SHA256 -LiteralPath $tmp).Hash.ToLowerInvariant()
    if ($Sha256) {
        if ($actual -ne $Sha256) { throw "Checksum mismatch: expected $Sha256, got $actual. Do not install this file." }
        Say "sha256 ok: $actual"
    } else {
        Say "no -Sha256 given for a local file: not checked (sha256: $actual)"
    }
    # SmartScreen: see the description at the top.
    Unblock-File -LiteralPath $tmp
    $version = & $tmp version 2>$null
    if ($LASTEXITCODE -ne 0 -or -not $version) {
        throw "The binary does not run here. Is it galactus-node-$want.exe? If Windows blocked it, see SmartScreen and Smart App Control in Get-Help .\install.ps1 -Full."
    }
    Say "helper version $version"

    # --- 2b. install ---------------------------------------------------------
    Step "Installing to $InstallDir"
    New-Item -ItemType Directory -Force -Path $InstallDir, $LogDir | Out-Null
    # A running .exe cannot be overwritten on Windows: stop the task and the
    # helper first. Stopping kills it without a graceful shutdown; its jobs,
    # held in a Job Object, end with it.
    if (Get-ScheduledTask -TaskName $TaskName -ErrorAction SilentlyContinue) {
        Stop-ScheduledTask -TaskName $TaskName -ErrorAction SilentlyContinue
    }
    Get-Process -Name galactus-node -ErrorAction SilentlyContinue |
        Where-Object { $_.Path -eq $Exe } |
        Stop-Process -Force -ErrorAction SilentlyContinue
    Start-Sleep -Milliseconds 500
    Copy-Item -LiteralPath $tmp -Destination $Exe -Force
    Say "installed $Exe"
} finally {
    Remove-Item -LiteralPath $tmp -Force -ErrorAction SilentlyContinue
}
Set-Content -LiteralPath $Runner -Value $RunnerScript -Encoding UTF8
Say "wrote $Runner"

# User PATH, read and written raw from the registry: the .NET API returns
# it with %VARIABLES% expanded and would write them back expanded.
$envKey = Get-Item -Path 'HKCU:\Environment'
$userPath = [string]$envKey.GetValue('Path', '', 'DoNotExpandEnvironmentNames')
$parts = @($userPath -split ';' | Where-Object { $_ -ne '' })
if ($parts -notcontains $InstallDir) {
    $newPath = (@($parts) + $InstallDir) -join ';'
    $key = [Microsoft.Win32.Registry]::CurrentUser.OpenSubKey('Environment', $true)
    $key.SetValue('Path', $newPath, [Microsoft.Win32.RegistryValueKind]::ExpandString)
    $key.Close()
    # Setting any user variable through .NET broadcasts WM_SETTINGCHANGE,
    # so new terminals see the new PATH without logging off.
    [Environment]::SetEnvironmentVariable('GALACTUS_PATH_REFRESH', '1', 'User')
    [Environment]::SetEnvironmentVariable('GALACTUS_PATH_REFRESH', $null, 'User')
    Say "added $InstallDir to your user PATH (new terminals see it)"
} else {
    Say "$InstallDir is already on your user PATH"
}

# --- 3. the scheduled task ---------------------------------------------------
Step "Registering the scheduled task '$TaskName'"
# powershell.exe -WindowStyle Hidden: a console window may flash for a
# moment at logon before it hides; nothing else is shown.
$action = New-ScheduledTaskAction -Execute 'powershell.exe' `
    -Argument "-NoProfile -NonInteractive -ExecutionPolicy Bypass -WindowStyle Hidden -File `"$Runner`"" `
    -WorkingDirectory $InstallDir
$trigger = New-ScheduledTaskTrigger -AtLogOn -User $who
# Interactive: runs in your desktop session (windows, screenshots), only
# while you are logged on, with your normal (Limited, not elevated) rights.
$taskPrincipal = New-ScheduledTaskPrincipal -UserId $who -LogonType Interactive -RunLevel Limited
# Task Scheduler defaults that would get in the way of a long-running
# helper: a 72 h time limit, no start on battery, stop on battery, and
# priority 7 (below normal CPU and low I/O priority, which slows builds).
# RestartCount/RestartInterval restart the task if run-node.ps1 itself
# fails; run-node.ps1 restarts the helper.
$settings = New-ScheduledTaskSettingsSet `
    -ExecutionTimeLimit ([TimeSpan]::Zero) `
    -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries `
    -RestartCount 999 -RestartInterval (New-TimeSpan -Minutes 1) `
    -MultipleInstances IgnoreNew -StartWhenAvailable -Priority 5 -Hidden
Register-ScheduledTask -TaskName $TaskName -Action $action -Trigger $trigger `
    -Principal $taskPrincipal -Settings $settings -Force `
    -Description 'Galactus node helper (packaging/windows/install.ps1): lends this PC to a Galactus control plane.' | Out-Null
Start-ScheduledTask -TaskName $TaskName
Say "registered and started; it starts at every logon of $who"

# --- 4. optional: Scoop, Defender --------------------------------------------
if ($InstallScoop) {
    Step 'Installing Scoop'
    if (Get-Command scoop -ErrorAction SilentlyContinue) {
        Say 'Scoop is already installed'
    } else {
        # The official installer, downloaded to a file first so that you can
        # read it; it installs per user and needs no administrator rights.
        $scoopInstaller = Join-Path ([IO.Path]::GetTempPath()) 'install-scoop.ps1'
        [Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12
        Invoke-WebRequest -UseBasicParsing -Uri 'https://get.scoop.sh' -OutFile $scoopInstaller
        Say "downloaded the Scoop installer to $scoopInstaller (sha256 $((Get-FileHash -Algorithm SHA256 -LiteralPath $scoopInstaller).Hash.ToLowerInvariant()))"
        & powershell.exe -NoProfile -ExecutionPolicy Bypass -File $scoopInstaller
        if ($LASTEXITCODE -ne 0) { throw 'The Scoop installer failed; see its output above.' }
        Remove-Item -LiteralPath $scoopInstaller -Force -ErrorAction SilentlyContinue
    }
    $Notes.Add('To use scoop in your own terminals, PowerShell must allow local scripts: Set-ExecutionPolicy -Scope CurrentUser RemoteSigned (the helper itself does not need this).')
}

if ($AddDefenderExclusion) {
    Step 'Microsoft Defender exclusion'
    Say "Excluding $WorkDir from real-time scanning."
    Say 'Trade-off: builds create and read many small files and are often several times slower while Defender scans each one. With the exclusion, Defender does not scan what agents build or download into the workspaces.'
    New-Item -ItemType Directory -Force -Path $WorkDir | Out-Null
    # Elevation runs as an administrator, possibly another account, whose
    # %LOCALAPPDATA% differs: pass the literal path, inside an encoded
    # command so that spaces and quotes in it survive the command line.
    $cmd = "Add-MpPreference -ExclusionPath '" + $WorkDir.Replace("'", "''") + "'"
    $encoded = [Convert]::ToBase64String([Text.Encoding]::Unicode.GetBytes($cmd))
    $p = Start-Process -FilePath 'powershell.exe' -Verb RunAs -Wait -PassThru `
        -ArgumentList "-NoProfile -ExecutionPolicy Bypass -EncodedCommand $encoded"
    if ($p.ExitCode -eq 0) { Say 'exclusion added' } else { $Notes.Add("Adding the Defender exclusion failed (exit $($p.ExitCode)). As administrator: $cmd") }
}

# --- 5. enrolment ------------------------------------------------------------
$enrolled = Test-Path -LiteralPath (Join-Path $StateDir 'node.json')
if (-not $enrolled -and $NodeUrl -and $Token) {
    Step 'Enrolling'
    & $Exe enrol --url $NodeUrl --token $Token
    $enrolled = ($LASTEXITCODE -eq 0)
}

Step 'Done'
if ($Notes.Count -gt 0) {
    Say 'Still to do:'
    foreach ($n in $Notes) { Say "  - $n" }
    Say ''
}
if (-not $enrolled) {
    $u = if ($NodeUrl) { $NodeUrl } else { 'https://<your-galactus-host>:8421' }
    Say 'Enrol this PC once, with a token from the web UI (Nodes, Enrol), in a new terminal:'
    Say ''
    Say "  galactus-node enrol --url $u --token <token>"
    Say ''
    Say 'The task restarts the helper within 15 seconds and it connects.'
} else {
    Say 'This PC is enrolled.'
}
Say @"

Screenshots of GUI tests need your consent on this PC first:
  galactus-node config --allow-screenshots

Limits on Windows are enforced by a Job Object (CPU rate and memory) for
each job; jobs run as you, unisolated.

Check it:
  galactus-node status                enrolment, connection, how jobs run
  galactus-node probe                 the full capability report (JSON)
  Get-ScheduledTask '$TaskName' | Get-ScheduledTaskInfo
  Get-Content -Wait '$LogDir\galactus-node.log'
"@
