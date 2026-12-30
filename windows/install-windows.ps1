#Requires -RunAsAdministrator
<#
.SYNOPSIS
    Idempotent Windows Administrator installer for PhoneMonService.
.DESCRIPTION
    Supports both Windows x64 (amd64) and Windows on ARM (arm64). Safe to re-run on
    already-paired PCs: uses local pre-compiled binaries when present (or builds from source),
    preserves C:\ProgramData\PhoneMon config, certs, keys, and database, locks ACLs to SYSTEM
    and Administrators, updates PhoneMonService, and starts it when already configured.
#>
[CmdletBinding()]
param(
    [string]$InstallDir = "C:\Program Files\PhoneMon",
    [string]$DataDir = "C:\ProgramData\PhoneMon",
    [ValidateSet("auto", "amd64", "arm64")]
    [string]$Arch = "auto",
    [switch]$NoPrompt
)

$ErrorActionPreference = "Stop"
$RepoRoot = Split-Path -Parent $PSScriptRoot

function Assert-NoReparsePoints {
    param([Parameter(Mandatory = $true)][string]$TargetPath)
    $fullPath = [System.IO.Path]::GetFullPath($TargetPath)
    $pathRoot = [System.IO.Path]::GetPathRoot($fullPath)
    $normalized = $fullPath
    if (-not [string]::IsNullOrEmpty($pathRoot) -and $normalized.Length -gt $pathRoot.Length) {
        $normalized = $normalized.TrimEnd('\', '/')
    }

    $ancestor = [System.IO.Path]::GetDirectoryName($normalized)
    while (-not [string]::IsNullOrEmpty($ancestor)) {
        if (Test-Path -LiteralPath $ancestor) {
            $ancestorItem = Get-Item -LiteralPath $ancestor -Force
            if ($ancestorItem.Attributes -band [System.IO.FileAttributes]::ReparsePoint) {
                throw "Refusing to traverse reparse point: $ancestor"
            }
        }
        $ancestor = [System.IO.Path]::GetDirectoryName($ancestor)
    }

    if (-not (Test-Path -LiteralPath $TargetPath)) {
        return
    }
    $rootItem = Get-Item -LiteralPath $TargetPath -Force
    if ($rootItem.Attributes -band [System.IO.FileAttributes]::ReparsePoint) {
        throw "Refusing to operate on reparse point: $TargetPath"
    }
    if ($rootItem.PSIsContainer) {
        Get-ChildItem -LiteralPath $TargetPath -Force -Recurse -ErrorAction Stop | ForEach-Object {
            if ($_.Attributes -band [System.IO.FileAttributes]::ReparsePoint) {
                throw "Refusing to operate on reparse point: $($_.FullName)"
            }
        }
    }
}

if ($Arch -eq "auto") {
    $osArch = [System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture.ToString().ToLowerInvariant()
    switch ($osArch) {
        "arm64" { $Arch = "arm64" }
        "x64"   { $Arch = "amd64" }
        default { throw "Unsupported Windows OS architecture: $osArch. Specify -Arch amd64 or -Arch arm64." }
    }
}

Write-Host "Target Windows architecture: $Arch"

$prebuiltService = Join-Path $PSScriptRoot "phonemon-winservice.exe"
$usePrebuilt = Test-Path -LiteralPath $prebuiltService -PathType Leaf

if ($usePrebuilt) {
    Assert-NoReparsePoints -TargetPath $prebuiltService
    foreach ($tool in @("sc.exe", "icacls.exe")) {
        if (-not (Get-Command $tool -ErrorAction SilentlyContinue)) {
            throw "Required command '$tool' is not installed."
        }
    }
} else {
    foreach ($tool in @("go", "sc.exe", "icacls.exe")) {
        if (-not (Get-Command $tool -ErrorAction SilentlyContinue)) {
            throw "Required command '$tool' is not installed (and no pre-compiled phonemon-winservice.exe found in '$PSScriptRoot')."
        }
    }
}

Assert-NoReparsePoints -TargetPath $InstallDir
Assert-NoReparsePoints -TargetPath $DataDir
New-Item -ItemType Directory -Force -Path $InstallDir | Out-Null
New-Item -ItemType Directory -Force -Path $DataDir | Out-Null
Assert-NoReparsePoints -TargetPath $InstallDir
Assert-NoReparsePoints -TargetPath $DataDir

function Lock-DirectoryTreeTopDown {
    param([Parameter(Mandatory = $true)][string]$DirPath)
    Get-ChildItem -LiteralPath $DirPath -Force -ErrorAction Stop | ForEach-Object {
        $childPath = $_.FullName
        if ($_.Attributes -band [System.IO.FileAttributes]::ReparsePoint) {
            throw "Refusing to operate on reparse point: $childPath"
        }
        & icacls.exe $childPath /setowner "*S-1-5-32-544" /L | Out-Null
        if ($LASTEXITCODE -ne 0) { throw "icacls.exe failed to set owner on $childPath with exit code $LASTEXITCODE." }
        & icacls.exe $childPath /reset /L | Out-Null
        if ($LASTEXITCODE -ne 0) { throw "icacls.exe failed to reset ACL on $childPath with exit code $LASTEXITCODE." }
        if ($_.PSIsContainer) {
            $lockedItem = Get-Item -LiteralPath $childPath -Force
            if ($lockedItem.Attributes -band [System.IO.FileAttributes]::ReparsePoint) {
                throw "Refusing to traverse reparse point: $childPath"
            }
            Lock-DirectoryTreeTopDown -DirPath $childPath
        }
    }
}

# Assign DataDir ownership to Administrators and lock ACLs to SYSTEM and Administrators.
& icacls.exe $DataDir /setowner "*S-1-5-32-544" /L | Out-Null
if ($LASTEXITCODE -ne 0) { throw "icacls.exe failed to set DataDir owner with exit code $LASTEXITCODE." }
& icacls.exe $DataDir /inheritance:r /grant:r "*S-1-5-18:(OI)(CI)F" "*S-1-5-32-544:(OI)(CI)F" /L | Out-Null
if ($LASTEXITCODE -ne 0) { throw "icacls.exe failed to set DataDir ACL with exit code $LASTEXITCODE." }

# Check for reparse points again now that standard users cannot modify DataDir.
Assert-NoReparsePoints -TargetPath $DataDir

# Lock each child directory top-down before descending into its children.
Lock-DirectoryTreeTopDown -DirPath $DataDir

$existing = Get-Service -Name "PhoneMonService" -ErrorAction SilentlyContinue
$wasRunning = $existing -and ($existing.Status -eq "Running" -or $existing.Status -eq "StartPending")
if ($existing -and $existing.Status -ne "Stopped") {
    Write-Host "Stopping PhoneMonService before updating binaries..."
    Stop-Service -Name "PhoneMonService" -Force
    $existing.WaitForStatus("Stopped", [TimeSpan]::FromSeconds(30))
}

function Copy-BinaryIfDifferent {
    param(
        [Parameter(Mandatory = $true)][string]$SourcePath,
        [Parameter(Mandatory = $true)][string]$DestPath
    )
    $srcFull = [System.IO.Path]::GetFullPath($SourcePath)
    $dstFull = [System.IO.Path]::GetFullPath($DestPath)
    if ($srcFull.Equals($dstFull, [System.StringComparison]::OrdinalIgnoreCase)) {
        return
    }
    for ($attempt = 1; $attempt -le 5; $attempt++) {
        try {
            Copy-Item -Force -LiteralPath $SourcePath -Destination $DestPath
            Unblock-File -LiteralPath $DestPath -ErrorAction SilentlyContinue
            return
        } catch {
            if ($attempt -eq 5) { throw }
            Start-Sleep -Seconds 1
        }
    }
}

if ($usePrebuilt) {
    Write-Host "Installing pre-compiled phonemon-winservice.exe from $PSScriptRoot..."
    Copy-BinaryIfDifferent -SourcePath $prebuiltService -DestPath (Join-Path $InstallDir "phonemon-winservice.exe")
} else {
    function Get-BuildVersion {
        if (-not [string]::IsNullOrWhiteSpace($env:PHONEMON_VERSION)) {
            return $env:PHONEMON_VERSION.Trim()
        }
        $ts = [DateTime]::UtcNow.ToString("yyyy.MM.dd_HHmm")
        if (Get-Command git -ErrorAction SilentlyContinue) {
            try {
                $commit = (& git -C $RepoRoot rev-parse --short=7 HEAD 2>$null | Out-String).Trim()
                if ($LASTEXITCODE -eq 0 -and $commit -match '^[0-9a-fA-F]+$') {
                    return "$ts-$($commit.ToLowerInvariant())"
                }
            } catch {
                # Omit commit hash when git metadata is unavailable.
            }
        }
        return $ts
    }

    $BuildVersion = Get-BuildVersion
    if ($BuildVersion -notmatch '^[0-9A-Za-z._-]+$') {
        throw "BUILD_VERSION must match ^[0-9A-Za-z._-]+$."
    }

    Write-Host "Building phonemon-winservice.exe ($BuildVersion, GOOS=windows GOARCH=$Arch)..."
    Push-Location (Join-Path $RepoRoot "desktop")
    try {
        $env:CGO_ENABLED = "0"
        $env:GOOS = "windows"
        $env:GOARCH = $Arch
        & go build -trimpath -ldflags="-s -w -X phone_mon/desktop/internal/version.Version=$BuildVersion" -o (Join-Path $InstallDir "phonemon-winservice.exe") ./cmd/phonemon-winservice
        if ($LASTEXITCODE -ne 0) { throw "go build failed with exit code $LASTEXITCODE" }
    } finally {
        Pop-Location
    }
}

$binPath = "`"$InstallDir\phonemon-winservice.exe`" -config `"$DataDir\config.json`""
if (-not $existing) {
    New-Service -Name "PhoneMonService" -BinaryPathName $binPath -DisplayName "PhoneMon Desktop Monitoring Service" -StartupType Automatic | Out-Null
} else {
    $res = Invoke-CimMethod -Query "SELECT * FROM Win32_Service WHERE Name='PhoneMonService'" -MethodName Change -Arguments @{
        PathName  = $binPath
        StartMode = "Automatic"
    }
    if ($res.ReturnValue -ne 0) {
        throw "Win32_Service.Change failed with return code $($res.ReturnValue)"
    }
}

# Configure automatic restart after 5 seconds on every failure (including non-crash exits).
& sc.exe failure PhoneMonService reset= 86400 actions= restart/5000/restart/5000/restart/5000 | Out-Null
if ($LASTEXITCODE -ne 0) { throw "sc.exe failure failed with exit code $LASTEXITCODE" }
& sc.exe failureflag PhoneMonService 1 | Out-Null
if ($LASTEXITCODE -ne 0) { throw "sc.exe failureflag failed with exit code $LASTEXITCODE" }

$configPath = Join-Path $DataDir "config.json"
$configExists = Test-Path -LiteralPath $configPath -PathType Leaf
if ($wasRunning -or $configExists) {
    Write-Host "Starting PhoneMonService..."
    Start-Service -Name "PhoneMonService"
}

function Test-InteractiveConsole {
    if ($NoPrompt) {
        return $false
    }
    if (-not [Environment]::UserInteractive) {
        return $false
    }
    try {
        if ([Console]::IsInputRedirected) {
            return $false
        }
    } catch {
        # Ignore when the host has no console handle (for example PowerShell ISE).
    }
    return $true
}

function Read-PromptValue {
    param(
        [Parameter(Mandatory = $true)][string]$PromptText,
        [string]$DefaultValue = ""
    )
    $label = if ([string]::IsNullOrEmpty($DefaultValue)) {
        $PromptText
    } else {
        "$PromptText [$DefaultValue]"
    }
    $reply = Read-Host -Prompt $label
    if ($null -eq $reply) {
        return $null
    }
    $trimmed = $reply.Trim()
    if ([string]::IsNullOrEmpty($trimmed)) {
        return $DefaultValue
    }
    return $trimmed
}

function Read-PairOrExitChoice {
    param([Parameter(Mandatory = $true)][int]$PairedCount)
    $promptMsg = if ($PairedCount -eq 0) {
        "Pair a child account now? [p] Pair / [e] Exit [e]"
    } else {
        "Pair another child account? [p] Pair another / [e] Exit [e]"
    }

    while ($true) {
        $reply = Read-Host -Prompt $promptMsg
        if ($null -eq $reply) {
            return $false
        }
        $lower = $reply.Trim().ToLowerInvariant()
        switch ($lower) {
            { $_ -in @("p", "pair", "y", "yes") } { return $true }
            { $_ -in @("", "e", "exit", "n", "no") } { return $false }
            default { Write-Host "Enter 'p' to pair or 'e' to exit." }
        }
    }
}

function Invoke-InteractivePairing {
    param(
        [Parameter(Mandatory = $true)][string]$ServiceExe,
        [Parameter(Mandatory = $true)][string]$ConfigFile,
        [Parameter(Mandatory = $true)][string]$StateDir
    )

    $shortHost = $env:COMPUTERNAME
    if ([string]::IsNullOrWhiteSpace($shortHost)) {
        $shortHost = "windows"
    }

    $lastUrl = ""
    $lastCert = ""
    $lastKey = ""
    $lastCa = ""

    if (Test-Path -LiteralPath $ConfigFile -PathType Leaf) {
        try {
            $existingCfg = Get-Content -Raw -LiteralPath $ConfigFile | ConvertFrom-Json
            if ($existingCfg.ingest_url) { $lastUrl = [string]$existingCfg.ingest_url }
            if ($existingCfg.client_cert_pem) { $lastCert = [string]$existingCfg.client_cert_pem }
            if ($existingCfg.client_key_pem) { $lastKey = [string]$existingCfg.client_key_pem }
            if ($existingCfg.custom_ca_pem) { $lastCa = [string]$existingCfg.custom_ca_pem }
        } catch {
            # Ignore unreadable config and fall back to default paths.
        }
    }

    if ([string]::IsNullOrWhiteSpace($lastCert)) {
        $lastCert = Join-Path $StateDir "client.crt"
    }
    if ([string]::IsNullOrWhiteSpace($lastKey)) {
        $lastKey = Join-Path $StateDir "client.key"
    }
    $defaultCaPath = Join-Path $StateDir "ca.crt"
    if ([string]::IsNullOrWhiteSpace($lastCa) -and (Test-Path -LiteralPath $defaultCaPath -PathType Leaf)) {
        $lastCa = $defaultCaPath
    }

    $pairedCount = 0
    while (Read-PairOrExitChoice -PairedCount $pairedCount) {
        Write-Host ""
        Write-Host "Pair a child account (never add Administrator accounts):"

        $pairUser = Read-PromptValue -PromptText "Child Windows username"
        if ($null -eq $pairUser) { break }
        if ([string]::IsNullOrWhiteSpace($pairUser)) {
            Write-Host "Canceled: Child Windows username must not be empty."
            continue
        }

        $defaultDeviceId = [regex]::Replace("$shortHost-win-$pairUser", '[^a-zA-Z0-9._-]', '-')
        if ($defaultDeviceId.Length -gt 64) {
            $defaultDeviceId = $defaultDeviceId.Substring(0, 64)
        }
        $pairDeviceId = Read-PromptValue -PromptText "Device ID" -DefaultValue $defaultDeviceId
        if ($null -eq $pairDeviceId) { break }
        if ([string]::IsNullOrWhiteSpace($pairDeviceId)) {
            Write-Host "Canceled: Device ID must not be empty."
            continue
        }

        $defaultLabel = "$pairUser Windows PC"
        $pairLabel = Read-PromptValue -PromptText "Device label" -DefaultValue $defaultLabel
        if ($null -eq $pairLabel) { break }

        $urlPrompt = if ([string]::IsNullOrWhiteSpace($lastUrl)) {
            "Ingest URL (for example https://pm.example.com/ingest/v1)"
        } else {
            "Ingest URL"
        }
        $pairUrl = Read-PromptValue -PromptText $urlPrompt -DefaultValue $lastUrl
        if ($null -eq $pairUrl) { break }
        if ([string]::IsNullOrWhiteSpace($pairUrl)) {
            Write-Host "Canceled: Ingest URL must not be empty."
            continue
        }

        $pairToken = Read-PromptValue -PromptText "One-time pairing token"
        if ($null -eq $pairToken) { break }
        if ([string]::IsNullOrWhiteSpace($pairToken)) {
            Write-Host "Canceled: One-time pairing token must not be empty."
            continue
        }

        $pairCert = Read-PromptValue -PromptText "Client certificate PEM path" -DefaultValue $lastCert
        if ($null -eq $pairCert) { break }
        if ([string]::IsNullOrWhiteSpace($pairCert)) {
            Write-Host "Canceled: Client certificate PEM path must not be empty."
            continue
        }

        $pairKey = Read-PromptValue -PromptText "Client private key PEM path" -DefaultValue $lastKey
        if ($null -eq $pairKey) { break }
        if ([string]::IsNullOrWhiteSpace($pairKey)) {
            Write-Host "Canceled: Client private key PEM path must not be empty."
            continue
        }

        $caPrompt = if ([string]::IsNullOrWhiteSpace($lastCa)) {
            "Custom server CA PEM path (optional, press Enter to skip)"
        } else {
            "Custom server CA PEM path (enter '-' to clear)"
        }
        $pairCa = Read-PromptValue -PromptText $caPrompt -DefaultValue $lastCa
        if ($null -eq $pairCa) { break }
        if ($pairCa -eq "-") {
            $pairCa = ""
        }

        $pairArgs = @(
            "pair",
            "-config", $ConfigFile,
            "-state-dir", $StateDir,
            "-user", $pairUser,
            "-device-id", $pairDeviceId,
            "-label", $pairLabel,
            "-url", $pairUrl,
            "-token", $pairToken,
            "-cert-pem", $pairCert,
            "-key-pem", $pairKey
        )
        if (-not [string]::IsNullOrWhiteSpace($pairCa)) {
            $pairArgs += @("-ca-pem", $pairCa)
        }

        $prevEAP = $ErrorActionPreference
        $pairExit = 1
        try {
            $ErrorActionPreference = "Continue"
            & $ServiceExe @pairArgs | Out-Host
            $pairExit = $LASTEXITCODE
        } finally {
            $ErrorActionPreference = $prevEAP
        }

        if ($pairExit -eq 0) {
            $pairedCount++
            $lastUrl = $pairUrl
            $lastCert = $pairCert
            $lastKey = $pairKey
            $lastCa = $pairCa
            Write-Host ""
        } else {
            Write-Host "Pairing failed. Check the values above and try again."
            Write-Host ""
        }
    }

    return $pairedCount
}

Write-Host ""
Write-Host "PhoneMon Windows service ($Arch) is installed."
if ($configExists) {
    Write-Host "Existing pairing configuration preserved ($configPath)."
}

$installedExe = Join-Path $InstallDir "phonemon-winservice.exe"
$pairedCount = 0
if (Test-InteractiveConsole) {
    Write-Host ""
    $pairedCount = Invoke-InteractivePairing -ServiceExe $installedExe -ConfigFile $configPath -StateDir $DataDir
}

if ($pairedCount -gt 0) {
    $svc = Get-Service -Name "PhoneMonService" -ErrorAction Stop
    if ($svc.Status -eq "Running" -or $svc.Status -eq "StartPending") {
        Write-Host "Restarting PhoneMonService to load the updated pairing configuration..."
        Restart-Service -Name "PhoneMonService" -Force
    } else {
        Write-Host "Starting PhoneMonService..."
        Start-Service -Name "PhoneMonService"
    }
    Write-Host "Paired $pairedCount child account(s). Check status with: Get-Service PhoneMonService"
} elseif ($configExists) {
    Write-Host "Check status with: Get-Service PhoneMonService"
} else {
    Write-Host "Next steps:"
    Write-Host "  1. Pair each monitored standard-user account from Administrator PowerShell (never add parent/admin accounts):"
    Write-Host "     & `"$installedExe`" pair -user <child> -device-id <pc-child> -label `"<Device Name>`" -url `"https://<host>/ingest/v1`" -token `"<manual-token>`" -cert-pem `"$DataDir\client.crt`" -key-pem `"$DataDir\client.key`""
    Write-Host "  2. Start the service:"
    Write-Host "     Start-Service PhoneMonService"
}
