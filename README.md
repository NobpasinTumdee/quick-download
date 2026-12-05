# Quick Download

An IDM-style downloader for Chrome, Edge and Brave on Windows. A Manifest V3
extension finds the media on a page. A small Go program, `qd-host`, downloads it
over several parallel connections and hands streams and site pages to `yt-dlp`
and `ffmpeg`.

- **No server and nothing left running.** The browser starts `qd-host` through
  Native Messaging when there is something to do, and it exits when idle. Only the
  extension with the fixed ID `kkdneijeaicbncecdhfjolkodalniecl` may start it.
- **It saves only into folders you approved** (default `Downloads\QuickDownload`).
- **Cookies are sent only for domains you allow** (default Instagram and Facebook).
  yt-dlp gets them as a temporary `cookies.txt` that only you can read, deleted
  when the job ends.
- **Downloads resume after a browser restart**, with an honest note about what
  Resume will do.
- **Full-size previews in the Detected view**: hover an item for a larger preview,
  click it for a lightbox (← → to browse, Esc to close), and switch between Cards
  and a Grid of tiles. Direct MP4/WebM videos play muted on hover. Previews never
  send your cookies.
- **Updates itself**: yt-dlp daily (checked against its SHA2-256SUMS), and
  Quick Download from signed GitHub releases (minisign), installed only when nothing
  is downloading, with rollback. See `docs/RELEASING.md`.
- **YouTube's JavaScript runtime on demand**: current yt-dlp needs Deno for YouTube;
  the first YouTube download fetches the pinned, hash-checked build (~43 MB) once.
- **Player recorder (experimental, off by default)**: when nothing else finds the
  file, record what a page's video player buffers while you play it. Refuses DRM.
- English and Thai.

It handles single, user-initiated downloads only: no bulk scraping. DRM-protected
media is reported, never circumvented.

## Install

1. Download `QuickDownload-Setup-<version>.exe` from the
   [latest release](https://github.com/NobpasinTumdee/quick-download/releases/latest).
2. Run it. It needs no admin rights and installs to `%LOCALAPPDATA%\QuickDownload`,
   with yt-dlp and an LGPL ffmpeg included.
3. The setup guide opens (Thai/English). In `chrome://extensions` (or
   `edge://extensions`, `brave://extensions`) switch on **Developer mode**, choose
   **Load unpacked** and select `%LOCALAPPDATA%\QuickDownload\extension`.
4. Pin Quick Download from the puzzle-piece menu. The popup chip should read
   "v2 engine (qd-host …)".

Later versions install themselves: the host checks GitHub Releases daily, verifies
the minisign signature, swaps files only when nothing is downloading, and the
extension reloads into the new version.

Windows SmartScreen may warn that the installer is unrecognised: it is not
Authenticode-signed. Choose **More info → Run anyway**, or check it first:

```powershell
minisign -Vm SHA256SUMS -p release\minisign.pub   # signature: key 739598E1FC8683C6
(Get-FileHash QuickDownload-Setup-<version>.exe).Hash   # compare with SHA256SUMS
```

Uninstall from **Settings → Apps**. It removes everything Quick Download put on the
computer: the program folder with its logs, journal, settings, tools, Deno and caches,
the partial files of unfinished downloads (only those its journal names, only in
approved folders), and the browser registrations. **Files you downloaded are never
touched.** The browser keeps the extension and its settings until you remove it in
`chrome://extensions` (the uninstaller reminds you).

## Build a release

```powershell
node release\build.mjs        # verifies tools.lock.json hashes, builds, runs Inno Setup
```

Output in `build\out`: the installer, `qd-host-<v>.exe`, `extension-<v>.zip` and
`SHA256SUMS`. You need Inno Setup 6 for the installer (or pass `--no-installer`).

## Install (development)

You need Go 1.22+, Node 18+ and Windows 10/11.

```powershell
cd extension; npm install; npm run build; cd ..
powershell -File host\register-v2.ps1
```

`register-v2.ps1` builds `bin\qd-host.exe` and registers `com.quickdownload.host`
for Chrome, Edge and Brave (in HKCU, so no admin rights are needed).

1. Put `yt-dlp.exe` and `ffmpeg.exe` in `bin\`.
2. Open `chrome://extensions` and switch on **Developer mode**.
3. Choose **Load unpacked** and select `extension\dist` (the build output: no sources, no
   `node_modules`). After each `npm run build`, press the reload button on the card.

The popup chip should then read "v2 engine (qd-host …)".

## Layout

| Path | What |
|---|---|
| `extension/` | The MV3 extension (TypeScript, no bundler). `npm test` runs its tests. |
| `backend/cmd/qd-host` | The Native Messaging host. |
| `backend/internal/downloader` | The chunked HTTP engine and the yt-dlp runner. |
| `backend/internal/cookiefile` | Private `cookies.txt`. |
| `backend/internal/journal` | The job journal. |
| `backend/internal/saveroots` | Approved folders. |
| `backend/internal/procjob` | The kill-on-close job object. |
| `backend/internal/nativemsg` | Message framing. |
| `backend/internal/updater` | yt-dlp and self-updates (staged, swapped when idle, rollback). |
| `backend/internal/minisign` | minisign signatures in Go; `cmd/qd-sign` signs releases. |
| `backend/internal/jsruntime` | Fetches the pinned Deno for YouTube on first use. |
| `backend/cmd/qd-measure` | Measures idle/download memory and the idle exit (dev only). |
| `.github/workflows/` | CI, signed draft releases, weekly tool bumps, the minimal LGPL ffmpeg build. |
| `host/register-v2.ps1` | Development registration. |
| `extension/adapters/` | Site adapter data files (field names, CDN allowlists). See `docs/ADAPTERS.md`. |
| `installer/` | The Inno Setup script and the Thai/English setup guide. |
| `release/` | The release build (`build.mjs`), `bump-tools.mjs`, `ffmpeg-minimal.sh`, `minisign.pub`. |
| `tools/tools.lock.json` | Pinned yt-dlp, ffmpeg and Deno (lazy) with SHA-256 hashes. |
| `docs/PROGRESS.md` | Decisions, phase status, how things work, and test lists. |

## State and logs

Everything the host keeps is in `%LOCALAPPDATA%\QuickDownload`:

- `roots.json`: approved folders.
- `jobs.jsonl`: the job journal. It never contains cookies.
- `logs\host.log` (+ `host.log.1`): at most 2 MiB. Never contains cookie values (each
  job lists only cookie names and domains); URL query strings, signed path segments
  and tokens are redacted.
- `private\`: short-lived cookie files, readable only by you, deleted after each job
  and at every start.
- `tools\`: yt-dlp, ffmpeg, Deno (downloaded the first time YouTube needs it) and
  their caches (`tools\cache`): nothing is written to `%USERPROFILE%\.cache` or
  `%LOCALAPPDATA%\deno`.

The host talks to the sites you download from and to GitHub (updates and the pinned
Deno download), nothing else: no telemetry. CI scans every commit for secrets
(gitleaks, `.gitleaks.toml`).

## Tests

```powershell
cd backend; go vet ./...; go test ./...
cd ..\extension; npm test
```

To also check a generated `cookies.txt` against the real yt-dlp, set `QD_YTDLP` to
the path of a `yt-dlp.exe`.

## Licence

MIT (see `LICENSE`). yt-dlp is under the Unlicense; ffmpeg is LGPL.
