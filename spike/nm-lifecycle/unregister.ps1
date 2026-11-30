$name = 'com.quickdownload.spike'
foreach ($root in 'HKCU:\Software\Google\Chrome\NativeMessagingHosts', 'HKCU:\Software\Microsoft\Edge\NativeMessagingHosts') {
    $key = Join-Path $root $name
    if (Test-Path $key) { Remove-Item $key -Recurse -Force; Write-Host "removed $key" }
}
