<#
.SYNOPSIS
    Registers the lifecycle spike host for Chrome and Edge (HKCU, no admin).
    Undo with unregister.ps1.
.PARAMETER ExePath
    Absolute path of the built spike-host.exe.
#>
param([Parameter(Mandatory = $true)][string]$ExePath)

$ErrorActionPreference = 'Stop'
$name = 'com.quickdownload.spike'
$id = 'nmahobpgenfmcmaghaoijpckmhlmpamc'   # derived from the "key" in extension\manifest.json

$manifest = Join-Path (Split-Path $ExePath) "$name.json"
@{
    name            = $name
    description     = 'QD lifecycle spike'
    path            = $ExePath
    type            = 'stdio'
    allowed_origins = @("chrome-extension://$id/")
} | ConvertTo-Json | Set-Content -Path $manifest -Encoding ascii

foreach ($root in 'HKCU:\Software\Google\Chrome\NativeMessagingHosts', 'HKCU:\Software\Microsoft\Edge\NativeMessagingHosts') {
    $key = Join-Path $root $name
    New-Item -Path $key -Force | Out-Null
    Set-ItemProperty -Path $key -Name '(default)' -Value $manifest
    Write-Host "registered $key -> $manifest"
}
