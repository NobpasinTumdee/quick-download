# Native Messaging lifecycle spike (Phase 1)

A throwaway MV3 extension and host that answer two questions before the real host
was written:

- (a) Does the service worker stay alive while a `connectNative` port is open?
- (b) What happens to the host process when the port closes or the browser exits?

The results and what the v2 host does about them are in
[`docs/PROGRESS.md`](../../docs/PROGRESS.md#phase-1-spike-results). Nothing here is
shipped.

## Run it

```powershell
cd spike\nm-lifecycle\host
$env:GOARCH = 'amd64'; go build -o $env:TEMP\qd-spike\spike-host.exe .
..\register.ps1 -ExePath $env:TEMP\qd-spike\spike-host.exe
Set-Content $env:TEMP\qd-spike\scenario.txt 'silent=420 then=disconnect' -Encoding ascii
```

`scenario.txt` controls what the host does after the extension says hello:
`silent=<seconds>`, then `disconnect` (ask the worker to call `port.disconnect()`),
`closeWindows` (ask it to close every window) or `none`.

Start a browser with a throwaway profile and load `spike\nm-lifecycle\extension` as an
unpacked extension (`edge://extensions` or `chrome://extensions`, Developer mode, then
Load unpacked). Recent Chrome versions ignore `--load-extension`, so load it by hand there.
The extension ID must be `nmahobpgenfmcmaghaoijpckmhlmpamc`; it comes from the `"key"`
in the manifest.

Everything is logged to `lifecycle.log` next to the exe: the host's parent process,
whether it is in a job object, each message, stdin EOF, and a heartbeat from a child
process that stands in for yt-dlp.

Clean up afterwards:

```powershell
..\unregister.ps1
Get-Process spike-host -ErrorAction SilentlyContinue | Stop-Process -Force
```
