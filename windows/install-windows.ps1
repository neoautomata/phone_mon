#Requires -RunAsAdministrator
<#
.SYNOPSIS
    Idempotent Windows Administrator installer for PhoneMonService and phonemon-session-helper.
.DESCRIPTION
    Builds (or copies prebuilt) binaries, restricts C:\ProgramData\PhoneMon to SYSTEM and
    Administrators only, installs PhoneMonService under LocalSystem, and configures automatic
    restart on failure.
#>
[CmdletBinding()]
param(
    [string]$InstallDir = "C:\Program Files\PhoneMon",
    [string]$DataDir = "C:\ProgramData\PhoneMon"
)

$ErrorActionPreference = "Stop"
$RepoRoot = Split-Path -Parent $PSScriptRoot

foreach ($tool in @("go", "sc.exe", "icacls.exe")) {
    if (-not (Get-Command $tool -ErrorAction SilentlyContinue)) {
        throw "Required command '$tool' is not installed."
    }
}

New-Item -ItemType Directory -Force -Path $InstallDir | Out-Null
New-Item -ItemType Directory -Force -Path $DataDir | Out-Null

# Lock C:\ProgramData\PhoneMon to SYSTEM and Administrators only (standard users denied).
& icacls.exe $DataDir /inheritance:r /grant:r "SYSTEM:(OI)(CI)F" "Administrators:(OI)(CI)F" | Out-Null

Write-Host "Building phonemon-winservice.exe..."
Push-Location (Join-Path $RepoRoot "desktop")
try {
    $env:CGO_ENABLED = "0"
    & go build -trimpath -o (Join-Path $InstallDir "phonemon-winservice.exe") ./cmd/phonemon-winservice
} finally {
    Pop-Location
}

if (Get-Command cargo -ErrorAction SilentlyContinue) {
    Write-Host "Building phonemon-session-helper.exe..."
    Push-Location (Join-Path $RepoRoot "windows\session-helper")
    try {
        & cargo build --release
        Copy-Item -Force "target\release\phonemon-session-helper.exe" (Join-Path $InstallDir "phonemon-session-helper.exe")
    } finally {
        Pop-Location
    }
}

$binPath = "`"$InstallDir\phonemon-winservice.exe`" -config `"$DataDir\config.json`""
$existing = Get-Service -Name "PhoneMonService" -ErrorAction SilentlyContinue
if (-not $existing) {
    & sc.exe create PhoneMonService binPath= $binPath start= auto obj= LocalSystem DisplayName= "PhoneMon Desktop Monitoring Service" | Out-Null
} else {
    & sc.exe config PhoneMonService binPath= $binPath start= auto | Out-Null
}

# Configure automatic restart after 5 seconds on every failure.
& sc.exe failure PhoneMonService reset= 86400 actions= restart/5000/restart/5000/restart/5000 | Out-Null

Write-Host ""
Write-Host "PhoneMon Windows service is installed."
Write-Host "Next steps:"
Write-Host "  1. Pair each monitored standard-user account (never add parent/admin accounts):"
Write-Host "     & `"$InstallDir\phonemon-winservice.exe`" pair -user <child> -device-id <pc-child> -cert-pem `"$DataDir\client.crt`" -key-pem `"$DataDir\client.key`" -pair-uri `"phonemon://pair?...`""
Write-Host "  2. Start the service:"
Write-Host "     Start-Service PhoneMonService"
