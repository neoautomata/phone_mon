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
    [string]$Arch = "auto"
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

$configExists = Test-Path -LiteralPath (Join-Path $DataDir "config.json") -PathType Leaf
if ($wasRunning -or $configExists) {
    Write-Host "Starting PhoneMonService..."
    Start-Service -Name "PhoneMonService"
}

Write-Host ""
Write-Host "PhoneMon Windows service ($Arch) is installed."
if ($configExists) {
    Write-Host "Existing pairing configuration preserved ($DataDir\config.json)."
    Write-Host "Check status with: Get-Service PhoneMonService"
} else {
    Write-Host "Next steps:"
    Write-Host "  1. Pair each monitored standard-user account from Administrator PowerShell (never add parent/admin accounts):"
    Write-Host "     & `"$InstallDir\phonemon-winservice.exe`" pair -user <child> -device-id <pc-child> -label `"<Device Name>`" -url `"https://<host>/ingest/v1`" -token `"<manual-token>`" -cert-pem `"$DataDir\client.crt`" -key-pem `"$DataDir\client.key`""
    Write-Host "  2. Start the service:"
    Write-Host "     Start-Service PhoneMonService"
}
