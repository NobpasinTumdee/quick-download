<#
.SYNOPSIS
    Builds qd-host (v2) and registers it for Chrome, Edge and Brave
    (current user only, no admin). Development use until the Phase 3 installer.

.DESCRIPTION
    The v2 extension has a fixed id (from the "key" in extension\manifest.json),
    so there is no id to copy: the host manifest always allows exactly
    chrome-extension://kkdneijeaicbncecdhfjolkodalniecl/ and nothing else.
    The host is also built to refuse any other caller itself.

    The v1 host (com.downloader.app) is left registered; v1 keeps working.
    Undo with: .\register-v2.ps1 -Unregister

.PARAMETER SkipBuild
    Register an existing bin\qd-host.exe without running "go build".

.PARAMETER Unregister
    Remove the registry keys and the host manifest.
#>
[CmdletBinding()]
param(
    [switch]$SkipBuild,
    [switch]$Unregister
)

$ErrorActionPreference = 'Stop'

$HostName    = 'com.quickdownload.host'
$ExtensionId = 'kkdneijeaicbncecdhfjolkodalniecl'
$Origin      = "chrome-extension://$ExtensionId/"
$RepoRoot    = Split-Path -Parent $PSScriptRoot
$BinDir      = Join-Path $RepoRoot 'bin'
$ExePath     = Join-Path $BinDir 'qd-host.exe'
$Manifest    = Join-Path $BinDir "$HostName.json"

$RegistryRoots = @(
    'HKCU:\Software\Google\Chrome\NativeMessagingHosts',
    'HKCU:\Software\Microsoft\Edge\NativeMessagingHosts',
    'HKCU:\Software\BraveSoftware\Brave-Browser\NativeMessagingHosts'
)

if ($Unregister) {
    foreach ($root in $RegistryRoots) {
        $key = Join-Path $root $HostName
        if (Test-Path $key) { Remove-Item $key -Force; Write-Host "removed $key" }
    }
    if (Test-Path $Manifest) { Remove-Item $Manifest -Force; Write-Host "removed $Manifest" }
    return
}

if (-not $SkipBuild) {
    if (-not (Get-Command go -ErrorAction SilentlyContinue)) {
        throw 'Go is not on PATH. Install Go or rerun with -SkipBuild.'
    }
    New-Item -ItemType Directory -Force $BinDir | Out-Null
    Write-Host '==> Building qd-host.exe' -ForegroundColor Cyan
    Push-Location (Join-Path $RepoRoot 'backend')
    try {
        $env:GOOS = 'windows'; $env:GOARCH = 'amd64'
        $commit = (git rev-parse --short HEAD 2>$null)
        $Version = if ($commit) { "2.0.0-dev+$commit" } else { "2.0.0-dev" }
        go build -trimpath -ldflags "-s -w -X main.expectedOrigin=$Origin -X main.version=$Version" -o $ExePath ./cmd/qd-host
        if ($LASTEXITCODE -ne 0) {
            throw "go build failed. If qd-host.exe is running, close the browser (or wait for it to exit) and retry."
        }
    } finally {
        Pop-Location
    }
}

if (-not (Test-Path $ExePath)) { throw "$ExePath not found." }

[ordered]@{
    name            = $HostName
    description     = 'Quick Download engine'
    path            = $ExePath
    type            = 'stdio'
    allowed_origins = @($Origin)
} | ConvertTo-Json | Set-Content -Path $Manifest -Encoding UTF8

foreach ($root in $RegistryRoots) {
    $key = Join-Path $root $HostName
    New-Item -Path $key -Force | Out-Null
    Set-ItemProperty -Path $key -Name '(default)' -Value $Manifest
    Write-Host "registered $key" -ForegroundColor Green
}
Write-Host "Host manifest: $Manifest"
Write-Host "Allowed origin: $Origin"
Write-Host 'yt-dlp.exe and ffmpeg.exe are looked up next to qd-host.exe (bin\) first.'
