#Requires -RunAsAdministrator
<#
.SYNOPSIS
    Idempotent Windows Administrator installer for PhoneMonService and phonemon-session-helper.
.DESCRIPTION
    Supports both Windows x64 (amd64) and Windows on ARM (arm64). Builds binaries for the
    target architecture, restricts C:\ProgramData\PhoneMon to SYSTEM and Administrators only,
    installs PhoneMonService under LocalSystem, and configures automatic restart on failure.
#>
[CmdletBinding()]
param(
    [string]$InstallDir = "C:\Program Files\PhoneMon",
    [string]$DataDir = "C:\ProgramData\PhoneMon",
    [ValidateSet("auto", "amd64", "arm64")]
    [string]$Arch = "auto"
)

$ErrorActionPreference = "Stop"
$RepoRoot = Split-Path -Parent $PSScriptRoot

function Assert-NoReparsePoints {
    param([Parameter(Mandatory = $true)][string]$TargetPath)
    if (-not (Test-Path -LiteralPath $TargetPath)) {
        return
    }
    $rootItem = Get-Item -LiteralPath $TargetPath -Force
    if ($rootItem.Attributes -band [System.IO.FileAttributes]::ReparsePoint) {
        throw "Refusing to modify ACLs on reparse point: $TargetPath"
    }
    Get-ChildItem -LiteralPath $TargetPath -Force -Recurse -ErrorAction Stop | ForEach-Object {
        if ($_.Attributes -band [System.IO.FileAttributes]::ReparsePoint) {
            throw "Refusing to modify ACLs on reparse point: $($_.FullName)"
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

$rustTarget = if ($Arch -eq "arm64") { "aarch64-pc-windows-msvc" } else { "x86_64-pc-windows-msvc" }
Write-Host "Target Windows architecture: $Arch (Rust target: $rustTarget)"

$prebuiltService = Join-Path $PSScriptRoot "phonemon-winservice.exe"
$prebuiltHelper = Join-Path $PSScriptRoot "phonemon-session-helper.exe"
$usePrebuilt = Test-Path -LiteralPath $prebuiltService -PathType Leaf

if ($usePrebuilt) {
    Assert-NoReparsePoints -TargetPath $prebuiltService
    if (Test-Path -LiteralPath $prebuiltHelper -PathType Leaf) {
        Assert-NoReparsePoints -TargetPath $prebuiltHelper
    }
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

Assert-NoReparsePoints -TargetPath $DataDir
New-Item -ItemType Directory -Force -Path $InstallDir | Out-Null
New-Item -ItemType Directory -Force -Path $DataDir | Out-Null
Assert-NoReparsePoints -TargetPath $DataDir

# Lock C:\ProgramData\PhoneMon to SYSTEM and Administrators only (deny standard users).
& icacls.exe $DataDir /inheritance:r /grant:r "SYSTEM:(OI)(CI)F" "Administrators:(OI)(CI)F" | Out-Null
if ($LASTEXITCODE -ne 0) { throw "icacls.exe failed with exit code $LASTEXITCODE" }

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
    Copy-Item -Force -LiteralPath $SourcePath -Destination $DestPath
}

if ($usePrebuilt) {
    Write-Host "Installing pre-compiled phonemon-winservice.exe from $PSScriptRoot..."
    Copy-BinaryIfDifferent -SourcePath $prebuiltService -DestPath (Join-Path $InstallDir "phonemon-winservice.exe")
    if (Test-Path -LiteralPath $prebuiltHelper -PathType Leaf) {
        Write-Host "Installing pre-compiled phonemon-session-helper.exe from $PSScriptRoot..."
        Copy-BinaryIfDifferent -SourcePath $prebuiltHelper -DestPath (Join-Path $InstallDir "phonemon-session-helper.exe")
    }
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

    if (Get-Command cargo -ErrorAction SilentlyContinue) {
        Write-Host "Building phonemon-session-helper.exe ($BuildVersion, $rustTarget)..."
        Push-Location (Join-Path $RepoRoot "windows\session-helper")
        try {
            $env:PHONEMON_VERSION = $BuildVersion
            & cargo build --release --target $rustTarget
            if ($LASTEXITCODE -ne 0) { throw "cargo build failed with exit code $LASTEXITCODE" }
            Copy-Item -Force "target\$rustTarget\release\phonemon-session-helper.exe" (Join-Path $InstallDir "phonemon-session-helper.exe")
        } finally {
            Pop-Location
        }
    } else {
        Write-Warning "cargo is not installed. Skipping phonemon-session-helper.exe build. Install Rust with target $rustTarget to build the session helper."
    }
}

$binPath = "`"$InstallDir\phonemon-winservice.exe`" -config `"$DataDir\config.json`""
if (-not $existing) {
    New-Service -Name "PhoneMonService" -BinaryPathName $binPath -DisplayName "PhoneMon Desktop Monitoring Service" -StartupType Automatic | Out-Null
} else {
    $escapedBinPath = $binPath.Replace('"', '\"')
    & sc.exe config PhoneMonService binPath= $escapedBinPath start= auto | Out-Null
    if ($LASTEXITCODE -ne 0) { throw "sc.exe config failed with exit code $LASTEXITCODE" }
}

# Configure automatic restart after 5 seconds on every failure.
& sc.exe failure PhoneMonService reset= 86400 actions= restart/5000/restart/5000/restart/5000 | Out-Null
if ($LASTEXITCODE -ne 0) { throw "sc.exe failure failed with exit code $LASTEXITCODE" }

if ($wasRunning) {
    Write-Host "Restarting PhoneMonService..."
    Start-Service -Name "PhoneMonService"
}

Write-Host ""
Write-Host "PhoneMon Windows service ($Arch) is installed."
Write-Host "Next steps:"
Write-Host "  1. Pair each monitored standard-user account from Administrator PowerShell (never add parent/admin accounts):"
Write-Host "     & `"$InstallDir\phonemon-winservice.exe`" pair -user <child> -device-id <pc-child> -label `"<Device Name>`" -url `"https://<host>/ingest/v1`" -token `"<manual-token>`" -cert-pem `"$DataDir\client.crt`" -key-pem `"$DataDir\client.key`""
Write-Host "  2. Start the service:"
Write-Host "     Start-Service PhoneMonService"
