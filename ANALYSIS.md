# Quick Download — Project Analysis & Redesign Proposal

> **Update 2026-11-30:** Approach A was approved, and the answers to the questions at the
> end are recorded in [`docs/PROGRESS.md`](docs/PROGRESS.md), which tracks decisions and
> phase status from here on. Where the two differ, PROGRESS.md wins.

> Status: analysis only. No source code was changed, nothing was installed or deleted.
> Snapshot analysed: `main` @ `0d03538` (2026‑08‑23).
>
> Labels used throughout:
> - **[Confirmed]** — verified by reading this repository's code/files.
> - **[Assumption]** — depends on third‑party behaviour (Chrome, Instagram, Facebook, yt‑dlp, …) that cannot be verified from the repo. Each one should be checked before it drives a decision.

---

# Step 1 — Analysis of the current project

## 1. Overview

Quick Download is an IDM‑style downloader made of two parts:

1. A **Chrome Manifest V3 extension** that spots media on web pages (network sniffing + DOM scan), shows it in a popup/side panel, adds a floating "download" button over videos and a right‑click menu.
2. A **local Go engine** (`quick-download.exe`) that performs the download — either its own multi‑connection HTTP downloader or **yt‑dlp + ffmpeg** for streams and "site" pages (YouTube, Vimeo, X, TikTok, Instagram, Facebook, …) — and serves a small web dashboard on `http://127.0.0.1:9090`.

### Languages, frameworks, libraries

| Area | Technology | Version | Source |
|---|---|---|---|
| Engine | Go, **standard library only** (no third‑party modules) | `go 1.22` | `backend/go.mod` [Confirmed] |
| Engine GUI | Plain HTML/CSS/JS, embedded with `//go:embed` | — | `backend/web/`, `backend/main.go:41` [Confirmed] |
| Extension | TypeScript compiled with `tsc` (no bundler, no UI framework) | `typescript ^5.5.4`, `@types/chrome ^0.0.268`, target ES2022 | `extension/package.json`, `tsconfig.json` [Confirmed] |
| Extension platform | Chrome MV3 | `minimum_chrome_version: 116` | `extension/manifest.json` [Confirmed] |
| External tools | yt‑dlp (`yt-dlp.exe`, PyInstaller one‑file), ffmpeg ("release essentials", GPL build from gyan.dev) | **Unpinned** — "latest" at the time `tools/get-tools.ps1` ran. The release zip carries a yt‑dlp dated 2026‑08‑23 and an ffmpeg dated 2026‑08‑12. | `tools/get-tools.ps1`, `QuickDownload-Release.zip` [Confirmed]; exact versions [Assumption] |
| Build/install scripts | Batch (`.bat`), PowerShell 5.1, Bash, Make | — | repo root, `host/` [Confirmed] |
| Tests | `go test`; `node --test` (`.mjs`) | — | `backend/**/_test.go`, `extension/test/` [Confirmed] |

## 2. Folder structure

```
quick-download/
├── backend/                     Go engine (one module, one binary, two modes)
│   ├── main.go                  argv → host mode (Native Messaging relay) or --daemon (engine + HTTP)
│   ├── detach_{windows,unix}.go launch the daemon detached from Chrome's host process
│   ├── internal/config/         ports, folders, limits, env overrides, yt-dlp/ffmpeg discovery
│   ├── internal/nativemsg/      Chrome NM framing (4-byte LE length + JSON)
│   ├── internal/server/         JSON API, hand-written RFC 6455 WebSocket, hub, CORS/Host checks
│   ├── internal/downloader/
│   │   ├── classify.go          URL → kind (direct/hls/dash/site) → engine (http / yt-dlp)
│   │   ├── manager.go           job table, worker pool (3), 400 ms progress ticker, broadcast
│   │   ├── job.go               job state machine, atomic chunk counters, JSON snapshots
│   │   ├── fetch.go             chunked HTTP Range engine, probe, retry/resume, merge, filename safety
│   │   ├── ytdlp.go             yt-dlp args, progress parsing, output verification, YouTube URL cleaning
│   │   └── proc_{windows,unix}.go  kill whole process tree (yt-dlp + ffmpeg)
│   └── web/                     dashboard (index.html, app.js, style.css; *_v1.* are unused leftovers)
├── extension/
│   ├── manifest.json            MV3 manifest
│   ├── rules.json               DNR ruleset (shipped DISABLED)
│   ├── popup.html/.css          popup + side panel UI (popup_v1.* unused leftovers)
│   ├── src/background.ts        service worker: sniffer, store, NM calls, cookies, menus, engine feed
│   ├── src/content.ts           DOM scanner (thumbnails) + floating download button
│   ├── src/filters.ts           pure URL classification/noise filtering (unit tested)
│   ├── src/engineSocket.ts      WebSocket to the engine, keep-alive, reconnect
│   ├── src/contextMenu.ts       right-click menu
│   ├── src/popup.ts, progress.ts, types.ts  UI, job↔item matching, shared types/settings
│   └── test/*.test.mjs          node --test suites
├── host/                        NM manifest template + install/uninstall scripts (Win PS1, Unix sh)
├── tools/                       get-tools.ps1 (downloads yt-dlp + ffmpeg) and README
├── temp/                        older install/rebuild/uninstall .bat variants
├── build.ps1, Makefile          dev builds (test → go build → tsc)
├── init_project.bat             first-time dev setup (two passes because of the extension id)
├── update.bat                   dev REBUILD script (not an updater, despite the name)
├── build_release.bat            assembles QuickDownload-Release.zip
├── QuickDownload-Release.zip    61.8 MB release archive — committed to git
└── extension.crx                5.2 MB packed extension — committed to git
```

## 3. Architecture

### 3.1 How the extension and the program communicate

Two channels are used [Confirmed]:

1. **Native Messaging (one‑shot)** — `chrome.runtime.sendNativeMessage("com.downloader.app", …)` (`background.ts:177`). Chrome starts a **new** `quick-download.exe` for every message and kills it after the reply. That process is only a relay (`main.go:175`):
   - `ensureDaemon()` (`main.go:328`) probes `GET /api/health`; if nothing answers it re‑launches itself with `--daemon`, detached (`DETACHED_PROCESS | CREATE_NEW_PROCESS_GROUP`), and waits up to 5 s.
   - For `download` it `POST`s the job to `http://127.0.0.1:9090/api/enqueue`, returns the job id to Chrome, exits.
2. **Localhost HTTP + WebSocket** — the daemon (`main.go:86`) listens on `127.0.0.1:9090` (binding the port is also the single‑instance lock). The extension's service worker opens `ws://127.0.0.1:9090/ws` (`engineSocket.ts`) for progress; the dashboard tab uses the same API/WebSocket.

### 3.2 Flow: click → file on disk

```mermaid
sequenceDiagram
    autonumber
    participant U as User
    participant P as Popup / button / menu
    participant SW as Service worker
    participant H as quick-download.exe (host mode)
    participant D as quick-download.exe --daemon
    participant N as Origin server / CDN
    participant Y as yt-dlp (+ ffmpeg)

    U->>P: click "Download"
    P->>SW: runtime message (download / downloadFromPage)
    SW->>SW: cookieFor() (allowlisted domains only), UA, referrer, quality, savePath
    SW->>H: sendNativeMessage {type:"download", url, cookie, kind, ...}
    H->>D: GET /api/health (spawn detached daemon if absent)
    H->>D: POST /api/enqueue
    D-->>H: {ok, id}
    H-->>SW: {ok, jobId}  (host process exits)
    D->>D: Classify(url, mime, hint) → http or yt-dlp
    alt direct file
        D->>N: HEAD, or GET Range: bytes=0-0 (probe)
        par up to 8 ranges
            D->>N: GET Range bytes=a-b → .partNN
        end
        D->>D: merge parts → fsync → size check → final file
    else HLS / DASH / site page
        D->>Y: yt-dlp --progress-template … -- URL
        Y->>N: manifests + segments
        Y->>Y: ffmpeg mux (video+audio) / extract audio
        D->>D: verify the output really exists on disk
    end
    D-->>SW: WebSocket snapshots (every 400 ms while active)
    SW-->>P: port push (250 ms); notification on completion
```

## 4. Download mechanism

### 4.1 How media URLs are found

| Method | Used? | Where |
|---|---|---|
| Network observation (`webRequest.onHeadersReceived`, headers only) | **Yes — the only path that creates list entries** | `background.ts:356-430`, `filters.ts:327` |
| Page URL handed to yt‑dlp for known sites | Yes (21 hosts, per‑site watch‑page regexes) | `filters.ts:40-48, 191-221`; `background.ts:553` |
| DOM scan (`<video>`, `<audio>`, `<img>`) | Only to attach thumbnails to already‑sniffed entries | `content.ts:179-277`, `background.ts:499-550` |
| Floating button / context menu | Yes: `http(s)` src → direct; `blob:` → `location.href` as a yt‑dlp "site" job | `content.ts:541-545`, `contextMenu.ts:145-161` |
| Taking over Chrome's own downloads | Optional, off by default | `background.ts:588-623` |
| declarativeNetRequest | Shipped but disabled | `manifest.json`, `rules.json` |
| Page‑context hooks (fetch/XHR/MSE/EME), response bodies, site APIs | **No** | — |

All of the above is [Confirmed].

### 4.2 Stream types

| Case | Handled? | How / why not |
|---|---|---|
| HLS `.m3u8` | Yes | Detected by MIME or extension; passed to yt‑dlp with Referer/UA/Cookie. |
| DASH `.mpd` | Yes | Same as HLS. |
| Segments (`.ts`, `.m4s`, …) | Dropped on purpose | `filters.ts:26`. |
| `blob:` URLs | Indirectly | Never captured; the manifest is the handle. The button falls back to the page URL. |
| MediaSource fed by **byte‑range `.mp4` requests** (Facebook/Instagram style) | **No** | They look like "direct `.mp4`" (`filters.ts:18`); each range becomes its own entry; no video+audio pairing. [Confirmed in code; the traffic pattern is an Assumption] |
| Separate audio/video tracks | Only via yt‑dlp | `bv*+ba/b` plus `--merge-output-format mp4` (`ytdlp.go` `qualityArgs`). The HTTP engine cannot pair tracks. |
| DRM (Widevine/PlayReady/FairPlay) | Not detected | yt‑dlp simply fails; the user gets a generic error. |

### 4.3 ffmpeg

- It is used **only through yt‑dlp** (`--ffmpeg-location`): merging video+audio, extracting audio to MP3, remuxing HLS/DASH. The Go code never calls ffmpeg directly [Confirmed].
- It is **not bundled in git**. `tools/get-tools.ps1` downloads the gyan.dev "release essentials" zip (~80 MB) and copies out `ffmpeg.exe`, with no checksum check. The release zip ships it: **`ffmpeg.exe` = 102.9 MB**, a GPL build [Confirmed].
- Discovery order: `QD_FFMPEG` → the exe's folder → `tools/` → working dir/`bin`/`tools` → `PATH` (`config.go`) [Confirmed].

### 4.4 Which sites work today

The behaviour of the extension code is [Confirmed]. Whether a site actually succeeds depends on yt‑dlp and the site, so the results are **[Assumption]** until tested.

| Site | Likely status | Why |
|---|---|---|
| YouTube (watch/shorts/live) | Works (best‑effort) | Page entry → yt‑dlp; no cookies or UA sent, on purpose. Recent yt‑dlp may need an external JS runtime (Deno) for full YouTube support, and none is bundled **[Assumption]**. |
| Generic sites with MP4/WebM files | Works | Chunked HTTP engine. |
| Generic HLS/DASH (unencrypted) | Mostly works | Sniffed manifest + Referer/Cookie → yt‑dlp generic extractor. |
| TikTok | Partly | Only on `/@user/video/<id>` pages (yt‑dlp). The For‑You feed URL is not a watch page, and the button sends the feed URL. |
| X / Twitter | Partly | Video on `/status/<id>` via yt‑dlp. Images are usually under the 500 KB floor (see below), so they're missed. |
| Instagram | Mostly broken | Photos fall under the 500 KB floor (`filters.ts:362`). Feed videos are DASH byte ranges. The button sends `instagram.com/` to yt‑dlp. `/reels/`, `/stories/` and `/<user>/p/` URLs aren't recognised. Photo posts fail in yt‑dlp, and on post pages every sniffed item is suppressed (`background.ts:411`). |
| Facebook (incl. Stories) | Mostly broken | Same causes as Instagram, plus `/share/v|r/`, `story.php`, groups and stories URLs aren't recognised. |
| DRM services (Netflix, Disney+, …) | Not supported (correct), but not *detected* | The user sees a yt‑dlp error instead of "DRM‑protected". |

## 5. Extension

- **Manifest V3**, Chrome ≥ 116 [Confirmed].
- **Permissions:** `nativeMessaging`, `declarativeNetRequest`, `declarativeNetRequestFeedback`, `webRequest`, `storage`, `tabs`, `cookies`, `contextMenus`, `downloads`, `scripting`, `sidePanel`, `notifications`; **host_permissions `<all_urls>`** [Confirmed]. No `"key"`, so the extension id changes whenever the folder is loaded from a different path [Confirmed].
- **Service worker (`background.ts`)**
  - Sniffs every http(s) response, and stores entries in `chrome.storage.session` (up to 300, with thumbnail budget).
  - Sends cookies only for allowlisted domains (default: `instagram.com`, `facebook.com`).
  - Talks to the native host and owns the WebSocket progress feed.
  - Shows notifications, drives the context menu and the optional takeover of Chrome downloads.
- **Content script (`content.ts`)** — injected into **every frame of every page** (`<all_urls>`, `all_frames`, `document_idle`). It does two things:
  1. A DOM scan on request, which captures canvas frames and reads poster / `og:image`.
  2. A floating download button. A `MutationObserver` counts `<video>` elements, and the button is positioned with `elementsFromPoint` (`position: fixed`).
- **Popup / side panel (`popup.ts`)**
  - Per‑tab list with thumbnails and a quality picker (best / 1080p / 720p / audio).
  - Live progress through a `runtime` port, plus an engine‑status chip.
  - Settings: master switch, image/size floors, cookie allowlist, save path, theme, button position.

## 6. Build & installation

**Developer build** [Confirmed]: Go 1.22+ and Node 18+/npm must be installed.
1. Run `init_project.bat`. It does `npm install`, `tsc`, `go build`, and `get-tools.ps1` if needed.
2. The user loads `extension/` unpacked (Developer mode), copies the 32‑char id, and re‑runs `init_project.bat <id>`.
3. The script writes `bin\com.downloader.app.json` and the HKCU registry keys for Chrome/Edge/Chromium (no admin rights needed).
4. **Chrome must be fully restarted.**

**End‑user release** (`build_release.bat` → `QuickDownload-Release.zip`):
1. The user unzips the archive and loads `extension\` unpacked.
2. They run `install_host.bat` and paste the extension id.
3. They restart Chrome.

There's no installer, and the archive has no error handling: the script never checks errorlevels [Confirmed].

| Artifact | Size [Confirmed] |
|---|---|
| `QuickDownload-Release.zip` | **61.8 MB** compressed, **135.9 MB** extracted |
| ↳ `bin\ffmpeg.exe` | 102.9 MB |
| ↳ `bin\yt-dlp.exe` | 17.8 MB |
| ↳ `bin\quick-download.exe` | 7.3 MB |
| ↳ `bin\quick-download.exe~` | 7.3 MB — a stale copy left by `go build`, shipped by mistake |
| ↳ extension JS (`dist/*.js`) | ≈125 KB (+≈96 KB source maps) |
| ↳ icons | ≈416 KB (oversized PNGs; `icon128.png` alone is 249 KB) |
| `extension.crx` | **5.2 MB, 221 files — it contains `node_modules/` (the TypeScript compiler)** |

**What users must handle manually:** Developer mode, copying the extension id, running a `.bat`, and restarting Chrome. The release itself bundles yt‑dlp and ffmpeg, but nothing updates them.

## 7. Performance

| Cost | Source | Status |
|---|---|---|
| A process that stays running | The daemon never exits once started; there's no idle timeout (`runDaemon` blocks until a signal). | [Confirmed] |
| Periodic wake‑ups | A 400 ms ticker runs forever; it only *broadcasts* while jobs are active (`manager.go` `Run`). | [Confirmed], small |
| Work on every network response in the browser | The `onHeadersReceived` listener on all URLs runs `isEnabled()` + `getSettings()` (async storage reads) per response, plus `tabs.get`. Heavy SPAs (IG/FB) fire hundreds of responses per minute. | [Confirmed] |
| Storage churn | `remember()` rewrites the whole item array (≤300 entries, some with data‑URL thumbnails) into `storage.session` and then calls `refreshBadge()` (another `tabs.query` + read) **per detected item**. | [Confirmed] |
| Content script everywhere | Injected into every frame of every page. A `MutationObserver` on the whole document (rAF‑coalesced) runs on all of them. | [Confirmed] |
| Disk | ~136 MB install, 103 MB of it ffmpeg. `.qd-parts` temp folder inside the destination. | [Confirmed] |
| yt‑dlp startup | The one‑file PyInstaller exe unpacks to `%TEMP%` on every run, roughly 1–3 s per job, and often trips antivirus heuristics. | [Assumption] |
| RAM | Go daemon idle ≈ 10–20 MB. The service worker is kept alive while a WebSocket is open (by design, with a 25 s linger). | [Assumption] (not measured) |

## 8. Updates

**There is no update mechanism** [Confirmed]:
- No version check, no GitHub Releases polling, no self‑update.
- `update.bat` only rebuilds from source.
- yt‑dlp is fetched once (`get-tools.ps1` skips it if present; `-Force` re‑downloads) and never refreshed, even though sites break yt‑dlp extractors often.
- The extension is unpacked, so it never auto‑updates. A new release means re‑downloading the zip, overwriting files and clicking Reload, and if the folder path changes, also re‑registering the new id.

## 9. Issues

### 9.1 Security

| # | Issue | Severity | Status |
|---|---|---|---|
| S1 | **Any website can drive the engine.** `withCommonHeaders` sets `Access-Control-Allow-Origin: *` (`server/server.go:75`), and only `/ws` checks `Origin`. A "simple" cross‑origin `POST` (`text/plain`, no preflight) to `/api/enqueue` passes the Host‑header check and can queue **any URL into any absolute writable `savePath`** (e.g. the Startup folder). `/api/cancel`, `/api/clear`, `/api/retry` and `/api/reveal` are reachable the same way. Chrome's Private Network Access rules may block some of these requests **[Assumption]**, but nothing in the code relies on that. | High | [Confirmed] |
| S2 | **Session cookies on the command line.** `--add-header Cookie:…` (`ytdlp.go:729`) is visible to any process running as the same user (process list / WMI) while yt‑dlp runs. Logs are redacted; the process table isn't. | Medium | [Confirmed] |
| S3 | **Unverified downloads of executables.** `get-tools.ps1` fetches yt‑dlp/ffmpeg over HTTPS without hash or signature checks. | Medium | [Confirmed] |
| S4 | `/ws` accepts **any** `chrome-extension://` origin, so every installed extension can read the download list (URLs, file paths). | Low | [Confirmed] |
| S5 | The Host check allows an empty `Host`. | Low | [Confirmed] |
| S6 | GPL ffmpeg is redistributed in the release zip without its licence text or a source offer, and the repo has **no LICENSE file** at all. | Legal | [Confirmed] |
| ✔ | Done well: no shell is ever used (`exec.Command` with an args list); the URL comes after `--`; filenames are sanitised (separators, control characters, reserved names, length on a rune boundary); files are never overwritten; process‑tree kill; NM framing limits; panic recovery. | — | [Confirmed] |

### 9.2 Bugs, dead code, drift

- `ytDlpArgs` builds `cleanURL` and never uses it (`ytdlp.go:633-640`, Thai comment). The real cleaning is `cleanMediaURL` [Confirmed].
- `IsSegment` in `classify.go` is used only by tests [Confirmed].
- `index_v1.html`, `style_v1.css`, `popup_v1.html` and `popup_v1.css` are never referenced [Confirmed].
- `labelFor()` returns `undefined` from both branches of its default case (`background.ts:316`) [Confirmed].
- `reportProblem()`'s comment says no notifications permission is needed, but the manifest requests it and the code uses it [Confirmed].
- README "Known limits" still says there's no quality picker [Confirmed].
- `build_release.bat` ignores build failures and ships `quick-download.exe~` [Confirmed].
- `update.bat` is misnamed: it's a rebuild. `temp/` duplicates the other scripts [Confirmed].
- Binaries are committed to git (`QuickDownload-Release.zip` 62 MB, `extension.crx` 5 MB with `node_modules`). Every release commit adds about 62 MB to the history permanently [Confirmed].
- The image floor is `max(minFileSizeKB=500 KB, minImageBytes=100 KB)` = 500 KB, which hides most photos (`filters.ts:362`) [Confirmed].

### 9.3 Fragile parts

- Hard‑coded site lists and watch‑page regexes (`filters.ts`, `classify.go`) have to track each site's URL changes.
- yt‑dlp output‑name recovery is a multi‑step heuristic (`verifyYtDlpOutput`), needed because yt‑dlp's printed filenames are unreliable on non‑UTF‑8 Windows.
- Port 9090 doubles as the instance lock: any other program on that port is mistaken for the engine.
- The extension‑id round trip (load → copy → register → restart Chrome) is the main installation pain.
- Jobs live in memory only, so they're lost when the daemon restarts.

## 10. Summary — keep vs discard

| Keep (port into the new design) | Discard / replace |
|---|---|
| `nativemsg` package (correct, tested framing) | The localhost HTTP API + CORS `*` + the hand‑rolled WebSocket (replace with a Native Messaging port) |
| Chunked HTTP engine: probe, planning, retry/resume, merge (`fetch.go`) | The always‑running daemon and the "spawn a daemon from a one‑shot host" pattern |
| yt‑dlp integration: progress template, UTF‑8 fix, output verification, process‑tree kill | Cookie passing via `--add-header` (use a temp `cookies.txt`) |
| Filename sanitisation, `uniquePath`, save‑path validation | The browser dashboard on `:9090` (move it into an extension page) |
| `filters.ts` noise/ad lists and the YouTube URL cleaning, with their tests | Batch/PS release scripts and binaries in git (replace with CI + installer) |
| The floating‑button UX ideas (one shared button, `elementsFromPoint`, Trusted‑Types‑safe DOM) | Unused `_v1` files, dead code, `temp/` |
| The extensive comments documenting real‑world pitfalls (cp874 encoding, YouTube anti‑bot, MV3 quirks) | The 500 KB image floor, the "feed URL to yt‑dlp" fallback |

---

# Step 2 — New design proposal

## Goals (from the brief)

1. Download almost anything that plays in the browser: IG Stories/Reels, Facebook (incl. Stories), YouTube, TikTok, X, generic HLS/DASH/blob. Detect DRM and say so.
2. Reuse the browser's logged‑in session.
3. Lightweight; nothing running when idle unless necessary.
4. A single installer; no Python or ffmpeg setup.
5. Auto‑update the program, the extension and yt‑dlp from GitHub Releases.
6. Windows first.

## Approaches

### A. MV3 extension + on‑demand Native Messaging host (Go) + yt‑dlp + ffmpeg — **recommended**

- The extension does all *detection*: network headers, page‑context hooks for site JSON, MSE/EME hooks, DOM.
- A small Go host is started by Chrome through **`chrome.runtime.connectNative`**. That gives a *long‑lived* port, unlike today's one‑shot `sendNativeMessage`.
- The host runs downloads itself (HTTP engine) or drives yt‑dlp/ffmpeg, and **exits when there are no jobs and no port**.
- No localhost server, no daemon, no open TCP port.

### B. Extension only (no local program)

- Detection as in A. Downloads happen in the extension: `fetch` from the service worker or an offscreen document, written out with `chrome.downloads`.
- HLS/DASH is handled with a JS segment downloader; muxing uses **ffmpeg.wasm** (~30 MB **[Assumption]**) or a JS MP4 muxer.
- An MSE "recorder" captures `SourceBuffer.appendBuffer` data as a last resort.

### C. Tray desktop app (Tauri 2 or Wails) + extension

- A resident tray app with its own UI (WebView2) and a local API (secured with a per‑install token).
- The extension becomes a thin detector.
- The same yt‑dlp/ffmpeg engine as A.

### Comparison

Numbers are estimates **[Assumption]** unless marked.

| Criterion | A. Extension + on‑demand NM host | B. Extension only | C. Tray app + extension |
|---|---|---|---|
| Install size | Host ≈ 7 MB [Confirmed today] + yt‑dlp ≈ 20–35 MB + ffmpeg 6–15 MB (custom remux build) or ≈ 100 MB (stock essentials) → **≈ 35–60 MB** with a custom ffmpeg | ≈ 1 MB extension + ≈ 30 MB ffmpeg.wasm (downloaded lazily) | ≈ 10 MB app + same tools as A → **≈ 40–65 MB** |
| Idle resources | **Zero** (no process when not downloading) | Zero | Tray process + optional WebView2 (≈ 30–100 MB RAM while the window is open) |
| Resources while downloading | Native speed; parallel ranges; native ffmpeg | Bounded by browser memory; wasm muxing is slow (several × slower than native) and struggles with multi‑GB files | Same as A |
| Development difficulty | Medium (most of the engine exists) | Medium‑high (re‑implementing HLS/DASH/muxing in JS; MV3 lifetime limits) | High (new app shell, IPC, UI, auth token) |
| Site coverage | **Highest.** yt‑dlp's 1,000+ extractors plus extension hooks; YouTube works | Lower: **no YouTube** (signature/PO‑token logic lives in yt‑dlp); no `ffmpeg` features beyond wasm; large files risky | Same as A |
| Install & update ease | One installer; host updates itself and yt‑dlp; extension update path needs a decision (see §Updates) | **Easiest** if published to a store (free auto‑update), but store policies forbid YouTube downloading **[Assumption]** | One installer; standard app updater; extension same issue as A |
| Security surface | Smallest: only the extension id in `allowed_origins` can talk to the host | Small | A local API that must be authenticated (today's S1 issue class) |

**Recommendation: A.** It is the only option that reaches every target site (YouTube needs yt‑dlp), it has no idle footprint, and it removes the whole localhost‑server attack surface. It also reuses most of the existing, well‑tested Go code. B is worth keeping as an optional **"lite" store build** later, for users who don't install anything (images, direct files, simple HLS, IG/FB via hooks; no YouTube).

## Recommended design (Approach A)

### Architecture

```mermaid
flowchart LR
  subgraph Page["Web page (per tab)"]
    MW["MAIN-world hook<br/>fetch/XHR JSON · MSE · EME"]
    IW["Isolated content script<br/>DOM/img/srcset · button · bridge"]
    MW -- postMessage + nonce --> IW
  end
  subgraph Ext["Extension (MV3)"]
    SW["Service worker<br/>detection store · adapters · job router"]
    UI["Popup / Side panel / Downloads page"]
    OFF["Offscreen doc (only for MSE recorder)"]
  end
  subgraph Host["qd-host.exe (on demand)"]
    NM["NM protocol v1"]
    JM["Job manager + journal"]
    HTTP["HTTP Range engine"]
    YT["yt-dlp runner"]
    FF["ffmpeg runner (mux/remux)"]
    UPD["Updater: host · extension · yt-dlp"]
  end
  IW -- runtime messages --> SW
  WR["webRequest headers"] --> SW
  SW <-- connectNative port --> NM
  UI <-- runtime port --> SW
  NM --> JM --> HTTP & YT & FF
  UPD -- HTTPS --> GH[(GitHub Releases)]
```

**Lifecycle**
- The service worker calls `connectNative` when a job is queued or a download UI is open.
- The open port keeps both the host and the worker alive (Chrome ≥ 105 extends the service‑worker lifetime for native‑messaging ports **[Assumption — verify]**).
- When the last job finishes and no UI is watching, the worker disconnects and the host exits.
- **[Assumption — verify]** It's not confirmed whether Chrome kills the host process when the port closes on Windows. If in‑flight jobs must survive the browser closing (see Questions), the host hands them to a detached copy of itself that exits when done. That copy has no network listener.

**Protocol** — JSON messages carrying `{v:1, id, type, …}`:
- Requests: `hello`, `enqueue`, `cancel`, `list`, `reveal`, `tools.status`, `tools.update`, `self.update`, `settings.get/set`.
- Pushes: `progress` (throttled to ≤ 4/s) and `job.done` / `job.failed`.
- Messages from host to browser are capped at 1 MiB each, which is plenty.

### New folder structure

```
quick-download/
├── extension/
│   ├── manifest.json             MV3, fixed "key" → stable id
│   ├── src/background/           worker: store, router, nm-client, updater-ui
│   ├── src/content/isolated/     DOM scan, srcset/background-image, button, bridge
│   ├── src/content/main/         MAIN-world hooks (fetch/XHR/MSE/EME), bundled as a classic script
│   ├── src/adapters/             instagram, facebook, x, tiktok, youtube(page→yt-dlp), generic(hls/dash/mse)
│   ├── src/ui/                   popup, side panel, downloads page (replaces :9090 dashboard)
│   └── test/
├── host/                         Go module
│   ├── cmd/qd-host/              main: NM loop, lifecycle
│   └── internal/
│       ├── nm/                   (kept) framing
│       ├── proto/                message types + versioning
│       ├── jobs/                 manager, journal (resume after restart)
│       ├── httpdl/               (kept) chunked engine
│       ├── ytdlp/                (kept) runner, progress, output verification; cookies.txt
│       ├── ffmpeg/               direct mux/remux for adapter jobs (video+audio pairs)
│       ├── tools/                discovery, versions, checksums
│       ├── update/               GitHub release client, minisign verify, staged swap
│       └── fsafe/                (kept) sanitise, uniquePath, allowed save roots
├── installer/                    Inno Setup script (per-user, no admin)
├── tools.lock.json               pinned yt-dlp / ffmpeg / JS-runtime versions + SHA-256
├── .github/workflows/            ci.yml, release.yml, tools-bump.yml
└── docs/
```

### Tech stack and why

| Part | Choice | Reason |
|---|---|---|
| Host | **Go** (keep) | Already written and tested; a single static exe (~7 MB) with no runtime; easy Windows process control. Rust would be smaller but means a full rewrite for little gain. |
| Extension language | TypeScript (keep) + **esbuild** | The MAIN‑world hook must be a single classic script; esbuild bundles it in milliseconds and adds only one dev dependency. |
| Extension UI | Plain TS or **Preact** (~4 KB) | The popup, side panel and downloads page share components; React would be too heavy. |
| Stream engine | **yt‑dlp**, the *onedir* Windows build | It has the broadest site coverage. The onedir build starts faster and trips antivirus less than the one‑file exe **[Assumption: yt‑dlp publishes `yt-dlp_win.zip`]**. |
| Muxer | **ffmpeg, a custom minimal build** (remux only: mp4/matroska/hls/dash demux and mux, aac/mp3; built in CI) or the BtbN LGPL build | A full build is about 100 MB; a remux‑only LGPL build can be **≈ 6–15 MB [Assumption]**, and LGPL makes redistribution easier. |
| YouTube JS challenges | A JS runtime for yt‑dlp (Deno/QuickJS), **downloaded lazily** the first time YouTube is used | Recent yt‑dlp needs one for full YouTube support **[Assumption — verify the current requirement and the smallest supported runtime]**; downloading it lazily keeps the base install small. |
| Installer | **Inno Setup**, per‑user into `%LOCALAPPDATA%\QuickDownload` | No admin needed; writes the HKCU Native Messaging keys for Chrome, Edge and Brave; clean uninstall. |
| Signing | **minisign/ed25519** for update artifacts (public key embedded in the host); optional Authenticode for SmartScreen | Free integrity checks; Authenticode costs money (see Questions). |

### Hard cases

**Detection layers.** Each layer is used only where the one above isn't enough:
1. **Headers** (`webRequest`, keep): direct files, HLS/DASH manifests.
2. **Site adapters in the MAIN world.**
   - What they do: wrap `fetch`/`XMLHttpRequest` *only on adapter hosts* and parse JSON from known API paths. They also read embedded `<script type="application/json">` data.
   - Where the URLs are: Instagram `video_versions` / `image_versions2` / `carousel_media`; Facebook `browser_native_hd_url` / `playable_url_quality_hd` / story buckets; X `video_info.variants`; TikTok rehydration JSON (`playAddr`) **[Assumption: field names must be checked against live traffic and will change]**.
   - Result: direct MP4/JPEG URLs, with audio included, for Reels, Stories, posts and carousels.
   - Rules: MAIN‑world code accepts only URLs on an allowlist of CDN hosts, never stores response bodies, and only runs on adapter hosts (it would otherwise see DMs and similar private data).
3. **MSE observer.** Hooks `MediaSource.addSourceBuffer` (track MIME and codecs) and correlates it with sniffed byte‑range requests. That identifies the video and audio representations of DASH‑over‑MP4 players (Facebook/Instagram), which can then be **paired and muxed** (layer "Separate A/V" below).
4. **EME/DRM detector.**
   - It hooks `navigator.requestMediaKeySystemAccess` / `setMediaKeys`.
   - It scans manifests for `<ContentProtection>` entries with Widevine/PlayReady system ids, and for HLS `#EXT-X-KEY` with `SAMPLE-AES`/`skd://`.
   - Result: an item is marked *"DRM‑protected — cannot be downloaded"*. Plain AES‑128 HLS is **not** DRM and stays downloadable.
5. **DOM.** `<img>` (largest `srcset` candidate), `background-image`, `<video src>`, posters. These become entries, not just thumbnails.
6. **MSE recorder (last resort, experimental).** It copies `appendBuffer` data per track while the video plays and hands it to the host to mux. Limits: it only captures what actually plays, seeking leaves gaps, and quality is whatever the player chose.

**HLS/DASH.** The manifest URL is sent with cookies, UA and Referer to yt‑dlp's generic extractor, which handles master playlists, alternate audio and AES‑128. ffmpeg is the fallback for odd manifests.

**Separate audio/video.**
- The host gets a `pair` job with two URLs.
- It downloads both with the HTTP engine (parallel ranges), then runs `ffmpeg -c copy` (lossless, takes seconds) into MP4, or MKV if the codecs need it.
- For yt‑dlp jobs, keep `bv*+ba/b`.

**Login‑only content (Stories, private posts).**
- The extension reads cookies with `chrome.cookies` for the target site (it can read HttpOnly cookies, and isn't affected by Chrome's encrypted cookie store).
- For yt‑dlp, the host writes them to a **temporary Netscape `cookies.txt`** readable only by the user, passes `--cookies <file>`, and deletes it afterwards. This fixes S2.
- For HTTP jobs the cookies stay inside the host process.
- yt‑dlp's `--cookies-from-browser chrome` is *not* relied on: Chrome's app‑bound cookie encryption on Windows breaks it **[Assumption]**.
- Cookies are only sent for sites with an adapter or on the user's allowlist, and Settings show exactly what is shared.

**Expiring CDN links.** Signed URLs (`oe=` expiry on fbcdn/cdninstagram) are resolved at click time, never stored for later. A 403 becomes *"Link expired — reload the page"*.

### Update system

| Component | Mechanism |
|---|---|
| **Host** | On `hello` (at most once every 24 h), the host checks `api.github.com/repos/<owner>/<repo>/releases/latest`. If there's a newer version, it downloads `qd-host-win-x64.zip`, `SHA256SUMS` and `SHA256SUMS.minisig`, verifies the signature with the embedded public key and the file hash, and stages the update. It applies it when idle by renaming the running exe to `.old` (Windows allows renaming a running file) and moving the new one into place. Rollback: keep `.old` until the next successful start. |
| **yt‑dlp** (separate, more frequent) | A daily check of the `yt-dlp/yt-dlp` latest release, verified against yt‑dlp's published `SHA2-256SUMS`. Versions are installed side by side and switched atomically. **On an extractor error the host checks for a newer yt‑dlp, updates and retries once.** A stable/nightly channel setting is available. `tools.lock.json` sets the minimum version shipped by the installer. |
| **ffmpeg / JS runtime** | Updated together with host releases (they rarely matter for site breakage). |
| **Extension** | The id is fixed with `"key"` in the manifest, so `allowed_origins` never changes and the copy‑the‑id step disappears. Distribution options (decision needed, see Questions):<br>1. **Unpacked from the install folder** (works today; needs Developer mode). The host updates the files, then the extension calls `chrome.runtime.reload()`, which reloads from disk.<br>2. **Chrome Web Store / Edge Add‑ons**: free and automatic, but store policy rejects YouTube downloaders **[Assumption]**. That would mean a store build without YouTube, with YouTube handled only through the host.<br>3. **Self‑hosted CRX via enterprise policy** (`ExtensionInstallForcelist` + `update_url`): on Windows this only works on managed or domain‑joined machines **[Assumption]**, so it isn't suitable for the general public. |

**GitHub Actions**

| Workflow | Trigger | Steps |
|---|---|---|
| `ci.yml` | push / PR | `go vet`, `go test ./...`; `npm ci`, `tsc`, `node --test`; esbuild bundle size check |
| `release.yml` | tag `v*` | build the host (windows/amd64, optionally arm64) with `-trimpath -ldflags "-s -w -X version=…"` → build and zip the extension (and a store build) → fetch tools pinned in `tools.lock.json` and verify their SHA‑256 → build the Inno Setup installer on `windows-latest` → generate `SHA256SUMS` + minisign signature (key in repo secrets) → `gh release create` with all assets and a `latest.json` update manifest |
| `ffmpeg-build.yml` | manual / monthly | build the minimal LGPL remux ffmpeg and publish it as a release asset that `tools.lock.json` refers to |
| `tools-bump.yml` | weekly cron | check for a new yt‑dlp and open a PR that updates `tools.lock.json` (clients update yt‑dlp on their own anyway; this only refreshes the installer's baseline) |

Also: stop committing binaries, and add `LICENSE` plus third‑party licence files (yt‑dlp: Unlicense; ffmpeg: LGPL/GPL notices and a source link) to the installer.

### Phased plan, by priority

| Phase | Scope | Outcome |
|---|---|---|
| **0 — Safety & hygiene** (small) | Close S1 now in the current code if it stays in use for a while (Origin check on all `/api/*`, require `application/json`, drop CORS `*`). Remove binaries from git (keep them as Release assets). Delete dead code and `_v1` files. Add LICENSE. | The current build is safe to keep using |
| **1 — Host core** | New `qd-host` with the NM protocol v1 over `connectNative`; port the HTTP engine, the yt‑dlp runner and filename safety; job journal; idle exit; `cookies.txt` handling; save paths restricted to user‑approved folders. | No daemon, no TCP port |
| **2 — Extension core** | Fixed `key`; NM client in the worker; downloads UI in the side panel (replaces `:9090`); keep the sniffer with corrected image floors and DOM images as entries; feed→permalink resolution for the button and context menu; broader watch‑page patterns. | Today's features on the new transport |
| **3 — Installer & tools** | Inno Setup per‑user installer; bundled yt‑dlp (onedir) + minimal ffmpeg; HKCU registration for Chrome/Edge/Brave; uninstaller. | One‑click install, about 35–60 MB |
| **4 — Updates** | yt‑dlp updater with retry‑on‑error first (most frequent breakage), then the host self‑update, then the extension update path chosen in Questions; `release.yml`. | Stays working as sites change |
| **5 — Site adapters** | Instagram (posts, carousels, Reels, Stories) and Facebook (feed, Reels, Stories) MAIN‑world adapters; `pair` jobs with ffmpeg mux; DRM detector; X and TikTok adapters. | Target sites covered |
| **6 — Fallbacks & polish** | MSE recorder (experimental); generic HLS/DASH edge cases; lazy JS runtime for YouTube; optional "lite" store build (Approach B subset); a test matrix run before each release. | Long tail |

**Risks**
- Instagram, Facebook, X and TikTok change their APIs and markup often. Adapters must be small, data‑driven and covered by fixture tests, with yt‑dlp as the fallback.
- **Terms of service and copyright:** Meta's and other platforms' terms prohibit automated collection, and downloading other people's content may infringe copyright. Scope the tool to single, user‑initiated downloads, with no bulk scraping and no DRM circumvention.
- Store policies may limit distribution (see Questions).

---

## Assumptions to verify (summary)

1. Field names in IG/FB/X/TikTok JSON responses, and the byte‑range DASH pattern on fbcdn/cdninstagram.
2. Chrome keeps a service worker alive while a `connectNative` port is open (105+), and whether it terminates the host on Windows when the port closes.
3. yt‑dlp's current JS‑runtime requirement for YouTube, and which runtimes it supports.
4. The availability and size of the yt‑dlp onedir Windows build; the achievable size of a minimal LGPL ffmpeg.
5. Chrome app‑bound cookie encryption breaking `--cookies-from-browser` on Windows.
6. Store policies (Chrome Web Store, Edge Add‑ons) on video downloaders and YouTube.
7. Off‑store forced installs only working on managed Windows machines.
8. Chrome Private Network Access behaviour for public sites calling `127.0.0.1`.
9. Performance figures (RAM, yt‑dlp startup), which were estimated, not measured.

## Questions for you

1. **Browsers:** Chrome only, or also Edge, Brave, Firefox? Firefox changes the extension and native‑messaging details.
2. **Extension distribution:** is "unpacked + Developer mode + host‑driven auto‑update" acceptable, or do you want a store listing, which probably means no YouTube in the store build?
3. **Downloads after the browser closes:** must in‑flight downloads continue after Chrome is closed? If not, the design gets simpler.
4. **Dashboard outside the browser:** is a side panel or extension page enough, or do you want a separate desktop window or tray icon (Approach C)?
5. **Size vs effort:** is a custom minimal ffmpeg build in CI worth it to save about 90 MB, or is a stock build fine?
6. **Code signing:** are you willing to buy an Authenticode certificate? Without one, SmartScreen will warn on the installer and on updates.
7. **Licence:** what licence do you want for the project? This affects whether a GPL or an LGPL ffmpeg build is appropriate.
8. **Platforms:** should Linux and macOS stay supported (the scripts exist today), or is it Windows‑only from now on?
9. **Language:** should the UI be English only, or English + Thai?
10. **Rebuild vs refactor:** are you happy to keep Go and port the existing engine code (recommended), or do you prefer a different language for the host?
