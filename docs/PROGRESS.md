# Quick Download v2 — Progress & Decisions

Living record of the v2 rebuild. The full analysis and design live in
[`ANALYSIS.md`](../ANALYSIS.md); this file records what has been decided since and
where each phase stands. Work happens on the `v2` branch.

## Decisions (approved 2026-11-30)

| Topic | Decision |
|---|---|
| Approach | **A** — MV3 extension + on-demand Native Messaging host (Go) + yt-dlp + ffmpeg. No localhost server, no resident daemon. |
| Browsers | Chrome, Edge, Brave. No Firefox. |
| Extension distribution | Unpacked (Developer mode) with a fixed `"key"`; updated by the host. No store build for now. |
| Browser closed mid-download | Downloads stop. A job journal lets unfinished jobs resume the next time the browser opens. |
| UI | Side panel / extension page only. No tray app or desktop window. |
| ffmpeg | Stock **LGPL** build first. Custom minimal build moves to Phase 6. |
| Code signing | No Authenticode for now. minisign for update integrity; the SmartScreen warning gets documented in the README (Phase 3, with the installer). |
| Licence | Project **MIT**; ffmpeg LGPL; every third-party licence file ships with the installer. |
| Platforms | **Windows only.** Linux/macOS scripts removed. |
| UI language | English + Thai, with a switch; default follows the browser language. |
| Host language | Keep Go; port the existing engine code. |
| Scope | Single, user-initiated downloads only. No bulk scraping, no DRM circumvention (DRM is detected and reported). |

## Working rules

- One phase at a time. Each phase ends with: all tests run, a commit, a short summary
  plus manual test steps, and approval before the next phase.
- **Before Phase 4:** verify the yt-dlp onedir Windows build and yt-dlp's current
  JS-runtime requirement for YouTube.
- **Before Phase 5:** verify IG/FB/X/TikTok JSON field names and the byte-range DASH
  pattern against live traffic, together with the user. Site-specific field names go in
  data/config files with fixture tests.

## Phase status

| Phase | Status |
|---|---|
| 0 — Safety & hygiene | Done, approved |
| 1 — Host core | Done, approved |
| 2 — Extension core | Done; v1 removed |
| 3 — Installer & tools | Done; interactive wizard untested |
| 4 — Updates | Done; a real end-to-end update needs a published release |
| 5 — Site adapters | Done; field names [Unverified] (debug capture provided) |
| 6 — Fallbacks & polish | Done; recorder and Deno path need a real browser / manual run |
| 2.1.0 — Detected previews | Done; checked in headless Edge with a local test server; real sites need a manual run |

## Phase 0 — Safety & hygiene

**Security (fixes ANALYSIS S1, S5)**
- `backend/internal/server/server.go`: `withCommonHeaders` replaced by `withGuard`.
  It refuses non-loopback and empty `Host` headers. It applies the `Origin` allowlist
  (empty, the dashboard, extension pages) to **every** route, not only `/ws`. It sends
  no CORS headers at all.
- New `mutating()` wrapper on `enqueue`, `cancel`, `retry`, `clear` and `reveal`:
  these accept only `POST` with `Content-Type: application/json`. That makes them
  unreachable from cross-site forms, `<img>` tags and no-cors fetches.
- New `server_test.go`: cross-site JSON, text/plain, form posts, preflights, cross-site
  reads, GET side effects, DNS-rebinding and empty Host are all refused, with no CORS
  header leaking. The host relay, the dashboard, `localhost`, `[::1]` and extension
  pages still get in.

**Hygiene**
- Untracked `QuickDownload-Release.zip` and `extension.crx` (local copies kept;
  `.gitignore` now blocks `*.crx`, the release zip and `ReleaseTemp/`). They remain in
  the old history; rewriting history was not done because it is destructive and needs
  your explicit go-ahead.
- Removed dead code: the unused `cleanURL` block in `ytDlpArgs`, `IsSegment` (+ its
  test), and the no-op branch in `labelFor`. Also fixed the stale `reportProblem`
  comment.
- Deleted unused files: `backend/web/index_v1.html`, `style_v1.css`,
  `extension/popup_v1.html`, `popup_v1.css`, and the `temp/` scripts.
- Windows only: removed `host/install-unix.sh` and `Makefile`; trimmed the
  Linux/macOS sections from `README.md` and `tools/README.md`. The Go `*_unix.go` files
  stay until Phase 1 replaces the host.
- `build_release.bat`: stops on build/zip failures, no longer ships the stale
  `quick-download.exe~` or the machine-specific host manifest, includes `LICENSE`.
- Added `LICENSE` (MIT).
- README: security notes describe the new gate; removed the outdated "no quality
  picker" limit.

**Deliberately left for later phases**
- S2 (cookies on the yt-dlp command line) → Phase 1 (`cookies.txt`).
- S3 (unverified tool downloads) → Phases 3/4 (pinned hashes, minisign).
- S4 (`/ws` accepts any extension origin) → Phase 1/2 (the localhost server goes away).
- The ffmpeg in `build_release.bat` output is still the GPL essentials build without
  licence files → replaced by LGPL + licence files in Phase 3.

**Follow-up (confirmed during Phase 1):** S4 was real. v1's `/ws` accepted any
`chrome-extension://` origin. v2 has no socket at all: the browser starts the host only
for origins listed in the host manifest's `allowed_origins` (the fixed extension ID),
and `qd-host` can also check the caller origin itself (`-X main.expectedOrigin`, set by
the Phase 3 build).

## Phase 1 — Host core

### Phase 1 spike results

Spike: `spike/nm-lifecycle` (README there). Measured on Windows 11 with Edge 158.
Chrome 158 ignores `--load-extension`, so the Chrome run is a manual check (see the
Phase 1 test steps). The NM code path is shared Chromium code.

| Question | What happened |
|---|---|
| (a) Worker alive while a port is open? | **Yes.** With the port open and **no messages either way for 7 minutes**, the worker stayed up (same start time, uptime 420 s). Neither the 30 s idle timeout nor the 5 min limit applied. |
| How the host is started | Through `cmd.exe`, with argv `chrome-extension://<id>/ --parent-window=0`. **Not in any job object.** |
| (b) Extension calls `port.disconnect()` | Host gets stdin EOF at once. It is **not killed**; it ran on until it exited by itself (90 s in the spike). |
| (b) Browser closed normally | Host gets EOF within ~5 s. Not killed. |
| (b) Browser main process killed (crash) | Same: EOF, not killed. |
| Child of the host (stands in for yt-dlp/ffmpeg) | **Survives the host** in every case. It ran on as an orphan until killed by hand. |
| Fixed `"key"` | Gives the same extension ID every time, and it matches `allowed_origins`. |

### Design that follows from it

- **The host owns its own exit.** On stdin EOF it calls `Manager.Shutdown()`. Running
  jobs become **`interrupted`** (a new state, different from `canceled`), and their
  `.part` files are kept. Queued jobs stay queued. The journal records both. The host
  then waits up to 10 s for jobs to finish recording, and exits.
- **No orphaned tools.** At start-up the host puts itself in a job object with
  `KILL_ON_JOB_CLOSE` (`internal/procjob`). yt-dlp and ffmpeg inherit it, and Windows
  kills them whenever the host ends, including a crash or Task Manager. A test kills
  the parent with `TerminateProcess` and checks that the grandchild dies.
- **Idle exit.** With no job queued or running and no message for 10 minutes, the host
  sends a `bye` event and exits, so nothing stays resident. The extension reconnects on
  demand. Since (a) holds, the extension may keep the port open during downloads
  without keep-alive tricks. It should disconnect when idle so the worker can sleep
  (Phase 2).
- **One engine at a time.** An exclusive lock on `%LOCALAPPDATA%\QuickDownload\host.lock`
  is held by the file handle, so it can never go stale after a crash. Another browser
  or profile gets a clear `fatal` event. A new host waits up to 15 s for the lock,
  longer than the 10 s settle time, because a restarted browser can start a new host
  while the old one is still saving.
- **Resume.** `hello` returns the journal's unfinished jobs. `resume {jobId, cookies}`
  re-queues one under its **original ID**, so the chunked engine finds its parts and
  yt-dlp finds its own `.part` file. Before reusing parts, the engine re-probes the
  file and compares size / ETag / Last-Modified. If anything changed, the parts are
  deleted and the download starts again: two versions of a file are never spliced.
  `discard` deletes the parts and the record. Files too small to be split (< 2 MiB)
  use the single-stream path, which restarts from zero.
- **Cookies are never journaled.** On resume the extension sends fresh cookies.

### Changes

- `backend/cmd/qd-host`: the v2 host. Framed JSON over stdio, protocol `v:1`.
  - Requests: `hello`, `list`, `enqueue`, `cancel`, `retry`, `clear`, `reveal`,
    `resume`, `discard`, `roots.list`, `roots.add`, `roots.remove` and `tools.status`.
  - Each request gets exactly one `result` with the same `id`.
  - Pushed events: `snapshot` (trimmed if it would exceed Chrome's 1 MiB cap), `bye`
    and `fatal`.
  - The host keeps all its state in `%LOCALAPPDATA%\QuickDownload` (`roots.json`,
    `jobs.jsonl`, `logs\host.log`, `private\`) and writes nothing to stdout except
    protocol frames.
- `backend/cmd/qd-nmtest`: a small client that runs `qd-host` the way the browser
  does, for manual testing before the v2 extension exists.
- `internal/saveroots`: approved folders. The default is `Downloads\QuickDownload`,
  using the real known-folder path. Anything else is refused before a folder is
  created. Containment is checked per path component and case-insensitively, and
  checked again after resolving junctions and symlinks. `\?\`, `\.\`, relative paths
  and alternate data streams are rejected.
- `internal/cookiefile` (fixes **S2**): yt-dlp gets cookies through a `cookies.txt`
  whose DACL allows only the current user (`D:P(A;;FA;;;<SID>)`, created with
  `CREATE_NEW`).
  - It is removed in a `defer` on success, failure and cancel; all three are tested.
  - Leftovers from a crash are swept at start-up.
  - Cookie values never appear on the command line.
  - Cookies containing tab or newline characters are dropped, so they cannot inject
    extra lines.
  - The HTTP engine builds the `Cookie` header per request from the same structured
    cookies, with RFC 6265 domain/path/secure matching.
- `internal/journal`: an append-only JSONL file. It is fsynced on every write,
  compacted when opened, tolerates a torn last line, and strips cookies before writing.
- `internal/procjob`: the kill-on-close job object.
- `internal/downloader`:
  - New `JobRecord` / `Journal`, `Restore`, `Shutdown`, `Busy` and `Settled`.
  - New `interrupted` state.
  - The probe now records ETag/Last-Modified.
  - Stale parts are discarded on resume.
  - `Request.Cookies` (structured) takes precedence over the v1 `Cookie` header.
- `internal/config`: `ForHost` (creates nothing in the download folder) and `PrivateDir`.

**v1 is untouched in behaviour.** The daemon, `/ws` and the extension still use the
old paths: no journal, no cookie file unless structured cookies are sent. All v1 tests
pass.

**Noticed in Phase 1, fixed in Phase 2:** a download of an HTML page with no
filename got the name `_.ehtml`, because Windows' MIME table lists `.ehtml` first for
`text/html`. See Phase 2.

## Phase 2 — Extension core

### Changes

**Extension (v2.0.0)**
- **Fixed key.** `manifest.json` carries the public key, so the extension ID is always
  `kkdneijeaicbncecdhfjolkodalniecl`. That is the only origin in the host manifest's
  `allowed_origins`, and the one `qd-host` is built to expect. The private key is
  **not** in the repo (`*.pem` is ignored). It is only needed to pack a `.crx`; keep
  your copy safe.
- **One Native Messaging port** (`src/hostClient.ts`) replaces both
  `sendNativeMessage` and the `ws://127.0.0.1:9090` socket. The port is held open
  only while there is a reason:
  - `jobs`: the host reports a job queued or running;
  - `ui`: a popup, side panel or downloads page is open;
  - `enqueue`: briefly after queuing, until the host reports the job;
  - `rpc:N`: while one request is in flight.

  When the last reason goes, the port lingers 20 s (so bursts reuse it) and then
  disconnects. The host exits soon after, and the worker can sleep.

  If the host drops while jobs are held, the client reconnects with backoff
  (1 s → 15 s). It gives up after 4 failures in a row, until the next request.

  A missing host becomes `host_missing`, and a host locked by another browser or
  profile becomes `host_busy`. Both are shown as instructions, never as raw Chrome
  errors. Every request gets an answer, with a 30 s timeout.
- **One page, three surfaces** (`panel.html` / `src/panel.ts`, replacing `popup.*` and
  the `:9090` dashboard):
  - the toolbar popup;
  - the side panel (`?panel=1`);
  - a full downloads page in a tab (`?view=downloads&page=1`), opened from the ↗
    button or the toolbar icon's right-click menu.

  Each surface has three views:
  - **Detected**: the sniffer's finds plus the page's own media, paste-a-URL,
    per-item quality, inline progress.
  - **Downloads**: a stats row (active, done, speed, connections) and job cards with
    progress, per-chunk bars, size, speed, ETA and phase. Buttons follow the state
    (`src/jobView.ts`):

    | State | Buttons |
    |---|---|
    | queued / probing / downloading / merging | Cancel |
    | completed | Show in folder |
    | interrupted | Resume, Delete (asks twice; deletes the partial files) |
    | failed | Retry; for an expired link, **Open page** instead |
    | canceled | Retry |

    Interrupted jobs sort first, and a note under each one says what Resume will do
    (see below). The Downloads tab shows a count, which turns amber while something
    is interrupted.
  - **Settings**: language; approved folders (list, add, remove, and pick the save
    folder; the host enforces the list); auto-delete of unfinished downloads (in
    days, default 7, 0 = never); and the v1 settings.
- **English and Thai** (`_locales/en|th/messages.json`, 136 keys each, `src/i18n.ts`).
  - "Browser language" follows `chrome.i18n`.
  - An explicit choice in Settings loads that catalogue directly, because
    `chrome.i18n` cannot switch language at run time.
  - The context menu, notifications and badge title are translated too.
  - The floating button and the manifest always follow the browser language, because
    content scripts and the manifest cannot use the manual switch.
  - Changing the language re-creates the context menu and repaints every open surface.
- **Expired links.** A job that fails with 401/403/410 on a signed CDN URL gets
  `errorCode: "link_expired"` from the host. The UI and the notification then say
  "Link expired – reopen the page and download again" (Thai:
  "ลิงก์หมดอายุแล้ว – เปิดหน้าเว็บอีกครั้งแล้วดาวน์โหลดใหม่").
  - A signed URL is one with any of these in its query: `oe`, `oh`, `expires`,
    `x-amz-*`, `x-goog-*`, `se`, `sig`, `signature`, `token`, `policy`,
    `key-pair-id`, `hdnts`, `hdnea`. fbcdn and cdninstagram use `oe` and `oh`.
  - The same status on an unsigned URL stays a plain error.
  - These statuses are permanent, so the engine no longer retries them 5 times.
- **Retry and Resume carry fresh cookies.** Snapshots now include the job's
  `referrer`. The worker collects cookies for the URL and that page from the
  allowlist, exactly as it does for a new download.
- **Cookies are structured** (`domain`, `path`, `secure`, `hostOnly`, …). They are
  the union of the target's and the page's cookies, from allowlisted domains only.
  The host sends each cookie only where it belongs, and gives yt-dlp a private
  `cookies.txt` (Phase 1).

**Sniffer fixes (`src/filters.ts`, `src/content.ts`)**
- **Image size floor.** v1 took the larger of the video floor (500 KB) and the image
  floor, so nearly every photo was hidden.
  - Images now have their own floor, default **30 KB**, chosen from Any / 10 / 30 /
    50 / 100 KB.
  - The network sniffer still drops images with no declared size (tracking pixels).
  - Stored v1 settings are migrated (`settingsVersion` 2): the old 100 KB default
    becomes 30 KB. The free-form v1 save path is cleared, because v2 only saves into
    approved folders.
- **Page images are real entries.** Every `<img>` of 200 px or more (intrinsic size)
  becomes a list entry, and so does every `<video>`/`<audio>` with an http(s) source.
  This holds even if they came from cache or had no Content-Length.
  - Images use their largest `srcset` candidate, including `<picture><source>`; the
    small `src` becomes the preview.
  - Photos set as an inline `background-image` are included too.
  - `blob:` videos are reached through their page instead.
- **On a watch page**, only sniffed video/stream requests are suppressed (the page
  entry covers them). Images are kept, so a photo post shows its photos.
- **Feed → permalink.** In a feed, the page URL names no post, and v1 sent it to
  yt-dlp anyway.

  The content script now collects the links around the video, nearest ancestor
  first. It stops at the post card (`article` / `[role=article]`) and reads at most
  12 levels, 40 links each. The first level that contains a post link wins. Within
  that level, the post linked most often wins (a card links its own post several
  times).
  - The floating button on a `blob:` video downloads that post.
  - "Download this page / post" in the context menu uses the element that was
    right-clicked.
  - On a known site's feed with no post link, the user gets "This is a feed, not a
    single post…" instead of a yt-dlp failure. Pasting a feed URL gets the same
    message.
  - On an unknown site, the page URL still goes to yt-dlp's generic extractor.
  - Post URLs are canonicalised (tracking parameters dropped) before they reach
    yt-dlp.
- **Broader watch-page patterns:**
  - Instagram: `/p/`, `/reel/`, `/reels/<id>`, `/tv/`, `/<user>/p|reel/`, and a
    single story `/stories/<user>/<id>`.
  - Facebook: `/reel/`, `/videos/`, `/watch?v=`, `/share/v|r|p/`, `story.php` and
    `permalink.php` (with an id), `/stories/<id>/…`, group and page posts,
    `fb.watch`.
  - TikTok: any subdomain, `/@user/video/<id>`, `/t/`, `/embed/`, and `vm.`/`vt.`
    short links.
  - X / Twitter: `/status/<id>`, including `/i/status/`.
  - YouTube: `m.` and `music.` included.
  - Reddit: `/comments/`, `/r/<sub>/s/<id>` share links, `v.redd.it`.
  - Also `player.vimeo.com/video/`, `dai.ly`, `clips.twitch.tv` and `b23.tv`.

**Host (`backend/`)**
- `failure.go`:
  - HTTP failures are typed (`StatusError`).
  - 401/403/404/410 are permanent.
  - `failureCode` returns `link_expired` for 401/403/410 on a signed URL, including
    yt-dlp's `HTTP Error 403` output.
- **History survives the host exiting.** At start-up, finished jobs are adopted from
  the journal (the newest 200; older ones are forgotten). The Downloads list is
  therefore the same every time the extension reconnects. Unfinished jobs come back
  as `interrupted` with a `resumeMode`.
- `discard` deletes the partial files, only inside the job's folder and never the
  finished file:
  - the chunk parts in `.qd-parts`;
  - for yt-dlp: `<name>.part`, `.ytdl`, `.part-FragN`, and the `.fNNN.*` and
    `.temp.*` intermediates.
- `hello {cleanupDays}` deletes interrupted jobs older than that many days, with their
  partial files. The extension sends the Settings value (default 7).
- `retry` takes fresh cookies and re-checks the folder against the approved list. It
  replaces the old entry instead of adding a second one.
- **`_.ehtml` fixed.**
  - A URL with no filename is named after its host
    (`https://example.com/` → `example.com.html`).
  - Common types use their usual extension (`text/html` → `.html`, not Windows'
    first-listed `.ehtml`).
  - `;charset=` is ignored when looking the type up.
- `host/register-v2.ps1`:
  - builds `bin\qd-host.exe` with the expected origin compiled in;
  - writes `bin\com.quickdownload.host.json`, whose `allowed_origins` is the fixed ID
    only;
  - registers it for Chrome, Edge and Brave under HKCU;
  - `-Unregister` removes it.

  v1's `com.downloader.app` registration is not touched, so v1 keeps working side by
  side.

### How Resume works

| Job | What Resume does | UI note |
|---|---|---|
| Chunked HTTP engine, file ≥ 2 MiB, parts kept | Re-probes the file. If size, ETag and Last-Modified still match, it **continues** every chunk from where it stopped. If anything changed, it deletes the parts and starts again, so two versions are never spliced. | "Resume continues from X already downloaded." |
| Chunked engine, small file (< 2 MiB) or no byte ranges | **Restarts** from zero (single stream, nothing kept). | "…starts it again from the beginning." |
| yt-dlp (HLS, DASH, YouTube, site pages) | **yt-dlp decides** (see below). | "yt-dlp continues its partial file when the site serves the same format again; otherwise it starts over." |

yt-dlp is run again with the same URL, folder and output template
(`%(title).150B [%(id)s].%(ext)s`, which is deterministic), using its default
`--continue`:

- **Progressive / DASH formats over HTTP** (most of YouTube): yt-dlp finds
  `<name>.fNNN.ext.part` and continues it with a Range request. The signed URL is new,
  but that does not matter as long as yt-dlp picks the **same format** (itag). If the
  site now offers a different best format, the file name differs and that stream
  starts from zero.
- **HLS / fragmented DASH with the native downloader**: progress is kept in the
  `.ytdl` file next to the `.part-FragN` files, and yt-dlp continues from the first
  missing fragment.
- **Restart cases**:
  - live streams;
  - downloads that use ffmpeg as the downloader (some encrypted HLS or unusual
    playlists);
  - format changes, as above.
- **Interrupted during the merge**: the finished per-format files are still there, so
  yt-dlp skips both downloads and merges again.

The UI therefore never promises that a yt-dlp job will continue; it says "try". This
is **not verified on this machine** (no yt-dlp is installed here). The manual test
steps include a yt-dlp resume check.

### Chrome lifecycle check

The Phase 1 approval message still contained the placeholder for the Chrome
`lifecycle.log` result, so the Chrome run is recorded as **unconfirmed**. The Edge 158
results stand (Phase 1). The host's behaviour does not depend on the Chrome result:
it exits on EOF in every case measured.

### v1 → v2 feature checklist

Confirm each line before v1 is removed. "Same" means the v2 behaviour matches v1.

| v1 feature | v2 | Notes |
|---|---|---|
| Sniff video/audio/HLS/DASH from network responses | Same | |
| Sniff images | Better | Own 30 KB floor; page images listed even without a network hit. |
| Thumbnails (video frame, poster, image) | Same | |
| This tab / Everything scope, rescan, clear, clear finished | Same | |
| Master on/off switch, grey icon, badge count | Same | |
| Paste a URL to download | Same | In Detected; feed URLs get an explanation instead of failing. |
| Quality picker (best / 1080 / 720 / audio-only mp3), per item and default | Same | |
| Floating button on videos, corner and margin settings | Better | Feed videos go to their post. |
| Context menu: link, media, image, page | Better | The page item resolves the post; translated. |
| Context menu "Open dashboard" | Replaced | "Open downloads page". |
| Take over the browser's own downloads | Same | |
| Notifications on complete / fail; auto-remove finished items from the list | Same | Translated; expired links explained. |
| Smart domain filter, minimum size, cookie allowlist | Same | |
| Dark / light theme, side panel | Same | |
| Free-form save folder | Changed | Pick from approved folders (Settings → Download folders). |
| Dashboard at `http://127.0.0.1:9090` | Replaced | Downloads view / downloads page; no local server. |
| Dashboard: stats, job cards, chunk bars, speed, ETA, error | Same | |
| Dashboard: Cancel, Retry, Show in folder, Clear finished | Same | Retry sends fresh cookies. |
| Dashboard: tools banner | Partial | Says yt-dlp/ffmpeg are missing, but does not list the folders searched (they are in `logs\host.log`). |
| Dashboard: download folder shown | Same | In the Downloads view toolbar. |
| Multi-connection chunked downloads | Same | Same engine. |
| yt-dlp for streams and site pages, ffmpeg merge | Same | Same engine; cookies go through a private `cookies.txt`. |
| Downloads keep running after the browser closes | **Changed (decided)** | They stop and show as Interrupted; Resume them next time. |
| Resume after a restart | **New** | v1 had none. |
| Delete partial files; auto-clean after N days | **New** | |
| Thai UI | **New** | |
| Chromium (non-Brave) registry key | Dropped (decided) | Chrome, Edge and Brave only. |
| HTTP API for other local tools | Dropped (decided) | No local server, for security. |
| v1 installer `host\install-windows.ps1` | Pending | v2 uses `register-v2.ps1` until the Phase 3 installer. |

### Tests added

- **Extension** (`npm test`, 100 tests):
  - `hostClient.test.mjs` uses a fake port to cover: hello first, holds, linger,
    reconnect / backoff / give-up, timeouts, and a missing or busy host.
  - `phase2.test.mjs` covers:
    - watch-page and feed patterns, and permalink resolution;
    - srcset and page items;
    - job buttons, notes, order and totals;
    - en/th key parity and placeholders, every key used in code or markup exists,
      and language resolution.
  - `contextMenu` was updated for: feed → post, the need-permalink notice, the
    downloads item, and error text.
  - `filtering` was updated for: the separate image floor, settings migration, and
    the corner list matching the content script.
- **Host** (`go test ./...`):
  - `phase2_test.go` covers:
    - signed URLs and failure codes;
    - an expired link failing after at most 2 requests;
    - filenames, including `_.ehtml`;
    - finding partial files, including names that contain `[id]`;
    - adopting and trimming history, and the remove rules.
  - `host_test.go` covers deleting history and auto-clean, and retry with fresh
    cookies and a folder check.

### Fix round: Instagram story "You need to log in" (2026-11-30)

**What was checked, and what was found**

| Question | Finding |
|---|---|
| Which engine does the extension talk to? | **The v2 host**, always. Every `host.log` line comes from `qd-host` with origin `kkdneijeaicbncecdhfjolkodalniecl`. The v2 extension has no path to v1 at all: no `sendNativeMessage`, no `com.downloader.app`, no `127.0.0.1:9090`. The v1 daemon (`C:\QuickDownload\bin\quick-download.exe`) was also running on :9090, but only the v1 extension uses it. |
| Why the chip said "engine 1.0.0" | `qd-host` reported `config.Version`, the constant the v1 daemon also reports (`1.0.0`). **Fixed:** `qd-host` has its own `main.version`, default `2.0.0-dev`. `register-v2.ps1` stamps it with the commit (`2.0.0-dev+<sha>`). `hello` also returns `host: "qd-host"`, and the chip shows "v2 engine (qd-host 2.0.0-dev+…)", or "unexpected engine … – run host\register-v2.ps1" if anything else answers. |
| Host registration | HKCU keys for Chrome, Edge and Brave point at `E:\github\quick-download\bin\com.quickdownload.host.json`. Its `path` is `bin\qd-host.exe`, and `allowed_origins` is only `chrome-extension://kkdneijeaicbncecdhfjolkodalniecl/`. Correct. |
| Environment | Chrome 158.0.8127.37. yt-dlp 2026.11.23 (`yt-dlp -U`: already the latest stable). ffmpeg 9.1 essentials (gyan.dev). The host uses `E:\github\quick-download\bin\yt-dlp.exe` and `bin\ffmpeg.exe`; neither is on PATH. |
| Did cookies reach yt-dlp? | **Yes, a cookie file was passed.** The failing run's command line has `--cookies …\private\cookies-*.txt`, which the host writes only when the extension sent at least one cookie. Which cookies were in it was not logged, so whether `sessionid` was among them cannot be known after the fact. Hence the new log line below. |
| Is the cookies.txt format right for yt-dlp? | **Yes, verified against the real yt-dlp.exe.** A new test writes a file with `Write`, runs yt-dlp through a local proxy, and checks the `Cookie` header it sends: domain cookies (leading dot, `TRUE`) go to subdomains; host-only cookies go only to their host; session cookies (no expiry) are sent; `#HttpOnly_` lines are loaded; secure cookies are not sent over http; and the file still exists while yt-dlp runs. |
| Allowlist | Present in Settings → Privacy. The default is `instagram.com` and `facebook.com`. The v1 → v2 migration keeps whatever v1 stored. |
| Entry points | Popup Download, paste + Get, floating button, context menu (including feed → post), "take over downloads", Retry and Resume all go through `startDownload` / `jobAction` → `cookiesFor(url, pageUrl)`. For an `instagram.com` URL or page, that collects `chrome.cookies.getAll` for both, HttpOnly ones included. |

**What yt-dlp's story extractor needs** (read from yt-dlp's `instagram.py`):
- It does not look at cookies itself.
- It downloads the story page, then calls
  `https://www.instagram.com/api/v1/feed/reels_media/?reel_ids=…` with the web
  `X-IG-App-ID`.
- When that returns no reels, it raises exactly "You need to log in to access this
  content".
- So the error means Instagram returned no reels. Either `sessionid` was not in the
  jar, or Instagram refused that API call from yt-dlp even with a session.
- Posts and Reels use a different extractor, with a logged-in API path and a
  logged-out fallback.

**Changes**
- `host.log` now has one line per job start, with names, domains and the count, and
  never values. For example:
  `job 1a2b… cookies: 9 for .instagram.com (csrftoken, datr, ds_user_id, ig_did, mid, rur, sessionid, wd); www.instagram.com (…)`,
  or `cookies: none`.
- The extension now forwards `httpOnly`, and cookies.txt writes those cookies as
  `#HttpOnly_<domain>`, the way browsers export them. This is cosmetic for yt-dlp,
  which loads both forms (tested).
- Tests:
  - `cookiefile/ytdlp_test.go` builds cookies.txt from sample `chrome.cookies` data
    (exact lines, 6 tabs each, session expiry, HttpOnly prefix) and checks the
    log summary leaks no values.
  - The real-yt-dlp check runs when `QD_YTDLP` points at yt-dlp.exe and is skipped
    otherwise.
  - A control-character check on the message catalogues.

**Facebook stories**: the other failure in the log ("Unsupported URL") is yt-dlp
having **no Facebook story extractor**, not a cookie problem. Like Instagram stories,
these wait for the Phase 5 adapters.

**For Phase 3**: Chrome loads the whole unpacked folder, so `extension\` currently
ships `node_modules` (≈24 MB), the TypeScript sources and the tests. Phase 3 adds a
build step that assembles a clean `extension\dist\` (or a build output folder)
containing only `manifest.json`, `_locales`, `icons`, `panel.*`, `rules.json`,
`src\content.css` and the compiled JS without source maps. That folder is what gets
loaded and released, and the key/ID stays the same.

### Phase 2 close-out: v1 removed (2026-11-30)

- `main` is tagged **`v1-final`** (a local tag, `0d03538`). v1 lives on there.
- Removed from the repo:
  - the v1 daemon (`backend/main.go`, `detach_*.go`);
  - the `:9090` API and WebSocket (`internal/server`);
  - the dashboard (`backend/web`);
  - `host/install-windows.ps1`, `uninstall-windows.ps1` and `com.downloader.app.json`;
  - `build.ps1`, `build_release.bat`, `init_project.bat`, `update.bat` and
    `tools/get-tools.ps1`;
  - the v1-only config (port, `Load`, log files) and the v1 `Cookie` header string.
    There is now one cookie path: structured cookies.
- On this machine:
  - The v1 daemon (`C:\QuickDownload\bin\quick-download.exe`) is stopped.
  - The `com.downloader.app` keys for Chrome, Edge, Brave and Chromium are removed.
  - `C:\QuickDownload` itself was left in place; you can delete it by hand.
- Cookie re-check: every entry point collects cookies for the URL and its page. One
  gap was fixed: cookies are now read from **the cookie store of the tab** the
  download came from. An incognito tab has its own store, so reading the default
  store sent no `sessionid`. Paste-a-URL and Resume/Retry have no tab, so they use
  the default store.

## Phase 5 — Site adapters (2026-12-01)

Done before Phase 3, as you asked. Design and how to fix one: `docs/ADAPTERS.md`.

**Verification gate.** The plan was to check field names against live traffic with you
first. As you instructed instead, every data file says `"verified": false` and starts
`[Unverified]`, and there is a debug capture to record the real shapes. The fixtures are
**synthetic**: they follow public descriptions of each site's JSON (2024–2026). Nothing
was checked against a live site, a logged-in account or a real browser in this run.

### Changes

**Extension**
- `adapters/{instagram,facebook,x,tiktok}.json`: hosts, CDN allowlist, hook request and
  deny rules, permalink keys and templates, and JSON field names.
- `src/adapters/`:
  - `extract.ts`: per-site extractors driven by `fields`.
  - `mpd.ts`: DASH reader and DRM detection.
  - `hook.ts` (MAIN world).
  - `bridge.ts` (isolated world).
  - `registry.ts` (service worker: ingest, per-tab store, list items, click → media).
  - `capture.ts` (structure-only debug capture).
- What each adapter reads:

  | Site | What | Source |
  |---|---|---|
  | Instagram | posts, carousels (every child), Reels | `video_versions`, `image_versions2`, `carousel_media` |
  | Instagram | best DASH video+audio | `video_dash_manifest` |
  | Instagram | Stories and Highlights | `/api/v1/feed/reels_media/`. The story URL's media ID picks the item; on a highlight, the visible video's length does. |
  | Facebook | feed videos, Reels, Stories | `__typename: Video`: HD/SD playable URLs, `browser_native_*`, `progressive_urls`, DASH manifests (merged across streamed GraphQL parts) |
  | Facebook | photos | `__typename: Photo` |
  | X | videos and GIFs | `extended_entities.media`: highest-bitrate MP4 on `video.twimg.com` |
  | X | photos | `?name=orig` |
  | TikTok | videos | `itemStruct`: highest `bitrateInfo` / `playAddr` (no watermark) |
  | TikTok | photo posts | `imagePost` |
- Floating button: on an adapter site it asks the adapter first and falls back to
  yt-dlp when the adapter knows nothing about the post (the content script now also
  sends the video's length).
- The Detected list shows adapter items: on a post page that post's media, on a feed the
  24 most recent. They carry a `V+A` badge for pair items, and DRM items have a
  disabled "DRM" button.
- Settings → Site adapters:
  - an on/off switch (default on);
  - a list of unverified adapters;
  - the debug capture switch (default off), with Export and Clear.
- DRM: the message "DRM-protected – cannot be downloaded" (Thai too). It appears for
  adapter finds, for host DRM failures, and in the job list (no Retry).
- **Clean `dist/`** (pulled forward from Phase 3, because the hook needs a build step):
  - `npm run build` runs `scripts/build.mjs`, which outputs manifest, locales, icons,
    HTML/CSS and `js/` only, with no sources, maps or node_modules;
  - load `extension\dist` unpacked;
  - `src/content.css` moved to `content.css`;
  - the locale generator now lives in `scripts/genmsgs.mjs` (`npm run locales`).

**Host**
- `kind: "pair"` (`pair.go`):
  - downloads both tracks with progress and range-resume retries;
  - joins them with `ffmpeg -c copy` into MP4, or MKV if needed;
  - temp tracks are always removed;
  - Resume restarts a pair job.
- `drm.go`:
  - `ManifestHasDRM`, and an HLS/DASH manifest check before yt-dlp runs;
  - yt-dlp's "DRM protected" errors map to the error code `drm`.
- `fallback.go`: a failed adapter job (not DRM, not cancelled) switches once to
  yt-dlp on its `fallbackUrl`, and logs
  `job <id>: adapter download failed (...); falling back to yt-dlp on <url>`.
- `newRequestFor`: per-URL cookie matching for the second track and for manifests.

### Tests added
- Go (`phase5_test.go`):
  - a real ffmpeg joins MP4, and falls back to MKV (pcm_u8 audio);
  - pair validation;
  - DRM manifests, including that AES-128 is not DRM;
  - the DRM failure code, and that a DRM manifest is reported without download;
  - fallback runs once, and never for DRM.
- Extension (`adapters.test.mjs`, 21 tests):
  - data-file completeness and `[Unverified]` marking;
  - that the manifest matches the adapter hosts;
  - that `dist` holds no sources;
  - each site's fixture;
  - that a foreign CDN is rejected, and DRM;
  - carousel/story/highlight selection;
  - that the capture leaks no values;
  - the hook in a simulated page: it forwards media replies, and it never forwards
    DMs, the Messenger operation, X messages or other hosts.

### Not verified (needs you and live sites)
- All field names and request paths, for all four sites. Run the debug capture if an
  adapter finds nothing, and send the export.
- Whether Instagram still embeds `video_dash_manifest`, and whether Facebook still sends
  `dash_manifests` or `playable_url_quality_hd`.
- Whether TikTok CDN links play without the `tt_chain_token` cookie. If not, add
  `tiktok.com` to the cookie allowlist, or let the yt-dlp fallback handle it.

## Phase 3 — Installer & tools (2026-12-01)

### Changes
- **Clean `dist/`** (done in Phase 5): `npm run build` outputs only what ships.
  `release/build.mjs` refuses to stage sources, source maps, `node_modules` or anything
  containing a private key (checked by content, so certifi's public `cacert.pem`
  passes).
- **`tools/tools.lock.json`**: pins the tools. Every file is downloaded into
  `build/cache` and checked against its SHA-256 before use, or the build stops. The
  pinned hashes were checked against the publishers' own checksum files (yt-dlp
  `SHA2-256SUMS`, FFmpeg-Builds `checksums.sha256`).
  - yt-dlp **2026.11.23 onedir** (`yt-dlp_win.zip`, onedir is available);
  - FFmpeg **n9.1 LGPL shared** (FFmpeg-Builds `autobuild-2026-11-30-12-45`; note that
    BtbN/FFmpeg-Builds moved to the FFmpeg-Builds org);
  - yt-dlp's `LICENSE` at that tag.
- **`release/build.mjs`**:
  - builds `qd-host.exe` with `expectedOrigin` and the version baked in;
  - builds the extension;
  - stages tools, licences and the help page;
  - runs Inno Setup;
  - writes the update assets `qd-host-<v>.exe`, `extension-<v>.zip` and `SHA256SUMS`.
- **`installer/QuickDownload.iss`**:
  - per-user install (`PrivilegesRequired=lowest`) into `%LOCALAPPDATA%\QuickDownload`;
  - layout: `bin\`, `extension\`, `tools\yt-dlp\`, `tools\ffmpeg\`, `licenses\`,
    `help\`;
  - HKCU Native Messaging keys for Chrome, Edge and Brave;
  - the host manifest is written at install time with the real path, and
    `allowed_origins` holds only the fixed extension ID;
  - a running `qd-host` is stopped before files are replaced (its jobs stay in the
    journal);
  - English and Thai wizard.
- **Uninstall**:
  - removes the program, the tools, `private\`, `updates\`, the host manifest and
    the registry keys;
  - asks whether to also remove your history, approved folders and logs (silent
    uninstall keeps them);
  - never touches downloaded files;
  - reminds you to remove the extension from the browser.
- **Licences** (`licenses\`):
  - Quick Download (MIT), yt-dlp `LICENSE` (Unlicense) and yt-dlp's
    `THIRD_PARTY_LICENSES.txt`;
  - FFmpeg `LICENSE.txt` (LGPL), plus `FFMPEG-NOTICE.txt` with the exact version,
    build, hash and source and build-script links;
  - a `README.txt` index.
- **Setup guide**: `installer/help/index.html`, Thai/English (follows the browser
  language, with a switch). It shows the real extension folder with a Copy button,
  and the installer offers to open it when it finishes.
- **Host**: the tool lookup also searches `tools\yt-dlp\` and `tools\ffmpeg\` under the
  state folder and next to `bin\` (`config_test.go`).
- `qd-nmtest -origin`, to talk to an installed (origin-locked) host.
- README: install, SmartScreen note, release build.

### Verified here
- `node release/build.mjs` works end to end. Sizes:
  - installer: **71.0 MB**;
  - staged: 202.4 MB (bin 7.3, extension 0.7, yt-dlp 39.5, ffmpeg 154.7).
- A silent install into a scratch folder:
  - all files are present and the host manifest JSON is correct;
  - all three HKCU keys point at it;
  - the installed host answers `hello` with `hostVersion 2.0.0+<commit>`, and finds
    `tools\yt-dlp\yt-dlp.exe` and `tools\ffmpeg\ffmpeg.exe`;
  - it refuses a wrong origin;
  - the bundled yt-dlp reports `2026.11.23`; the bundled ffmpeg is `n9.1` with no
    `--enable-gpl`.
- A silent uninstall:
  - removes the folder, all three registry keys and the Uninstall entry;
  - the dev registration (`bin\com.quickdownload.host.json`) was restored afterwards.

### Not verified
- The interactive wizard (Thai and English), the "remove data?" prompt, the guide page
  opening, and a real browser loading `%LOCALAPPDATA%\QuickDownload\extension`.
- **Note for you:** installing for real points the three registry keys at the
  installed host, replacing the dev registration. Run `host\register-v2.ps1` again to
  switch back to the dev build.

## Phase 4 — Updates (2026-12-01)

### What was built
- **minisign in Go** (`backend/internal/minisign`): key generation, signing and
  verification in minisign's own format (prehashed `ED`, BLAKE2b-512, global signature
  over the trusted comment). Checked against the real minisign 0.12 release signature
  with Frank Denis's public key (`release_test.go`, opt-in via `QD_MINISIGN_RELEASE`).
- **`qd-sign`** (`backend/cmd/qd-sign`): `keygen` (refuses to write the secret key
  inside a git repository), `sign` (key from `-s` or `QD_MINISIGN_KEY`), `verify`.
- **Release key**: ID `739598E1FC8683C6`. Public key in `release/minisign.pub` and
  embedded in the host (`internal/updater/minisign.pub`, a test keeps them equal).
  The secret key is **outside the repo** (see `docs/RELEASING.md`).
- **Updater** (`backend/internal/updater`), state in `updates\state.json`:
  - *yt-dlp*: daily check of yt-dlp's latest GitHub release; `yt-dlp_win.zip` must match
    the release's `SHA2-256SUMS`; it is unzipped into `updates\yt-dlp-<tag>` and must
    report that version before it is staged. When nothing is downloading, the folders are
    swapped (`tools\yt-dlp` → `updates\yt-dlp-prev`) and the new one must pass
    `--version` again, otherwise the old one goes back.
  - *update-and-retry-once*: when a yt-dlp job fails with an extractor error (`Unable to
    extract`, `nsig extraction failed`, `Unsupported URL`, "please report this issue"…),
    the host checks for a newer yt-dlp right away (at most hourly), waits up to a
    minute for other yt-dlp jobs to finish, swaps it in and runs the job once more.
    Network, login, 403 and DRM failures never trigger it.
  - *host + extension*: this project's latest **published** GitHub release.
    `SHA256SUMS.minisig` must verify with the embedded key **and** its trusted comment
    must say `quick-download <version>` (an old signed file can't be replayed);
    `qd-host-<v>.exe` and `extension-<v>.zip` must match their lines; the extension's
    `manifest.json` must have that version and the **same `key`** (same extension ID);
    the new host must pass `qd-host --self-test`. Then it is staged.
  - *installing*: only when nothing is downloading, as the host stops (idle exit, or the
    browser closing the port). `extension\` → `updates\extension-prev`, `qd-host.exe` →
    `qd-host.old.exe` (Windows lets a running exe be renamed), the new files go in, and
    the new host's self-test runs again; on failure everything is put back.
  - *development builds never update themselves*: only a host running from
    `<state>\bin\qd-host.exe` with `VERSION` and `extension\` beside it counts as
    installed. `QD_NO_UPDATES=1` turns the updater off completely.
- **Rollback**: Settings → "Go back to the previous version", or `qd-host --rollback`.
- **Extension**: setting *Update automatically* (on by default; off also stops the
  daily check), *Check now*, a status line (versions, staged, last check, last problem).
  `hello` reports `installedExtension`; when the files in the install folder are newer
  than the running copy, the service worker calls `chrome.runtime.reload()` once no panel
  is open. It reloads at most once per version, so a copy loaded from elsewhere can't
  loop.
- **Workflows** (created, **not pushed**):
  - `ci.yml`: gofmt, vet, Go tests, extension build + tests, release-script tests, and a
    `--no-installer` build that downloads and checks the pinned tools.
  - `release.yml`: on a `v*` tag; the tag must equal `manifest.json`'s version; tests,
    Inno Setup, build, sign `SHA256SUMS` with the `QD_MINISIGN_KEY` secret, verify, and
    create a **draft** release.
  - `tools-bump.yml`: weekly; `release/bump-tools.mjs` reads the newest yt-dlp and the
    newest LGPL FFmpeg build of the same series, checks each against the publisher's
    checksum file *and* by hashing the download, and opens a pull request.

### Verified here
- Updater tests against a fake GitHub (`updater_test.go`): yt-dlp staged → swapped →
  the whole onedir replaced; hash mismatch refused; broken new yt-dlp rolled back; on-error
  check rate-limited; host + extension update and rollback; wrong signing key, replayed
  signature, extension with another key and tampered asset all refused; a new host that
  fails after install is rolled back; a dev checkout never stages a host update; zip
  path traversal refused.
- `qd-host --self-test` output, `hello` update status, and rollback refused on a dev build
  (`host_test.go`). Extension: reload decision, event routing, default setting (125 tests).
- `qd-sign` signing via `QD_MINISIGN_KEY`, as `release.yml` does it, verifies with
  `release/minisign.pub`. `bump-tools.mjs --dry-run` against the live APIs: up to date.

### Not verified
- A real update from a published GitHub release (none exists, and nothing was pushed).
- The workflows have not run on GitHub.
- Running the official `minisign.exe` against our signatures (the opt-in `QD_MINISIGN`
  test); only our own code verified them.
- **Note:** `backend/go.mod` targets Go 1.22 with `golang.org/x/crypto` v0.31.0 (newer
  x/crypto requires a newer Go).

## Phase 6 — Fallbacks & polish (2026-12-01)

### What was built
- **Generic HLS/DASH edge cases** (`internal/downloader/streams.go`):
  - a playlist behind an anonymous URL (`/play?id=7`, served as `text/plain` or
    `application/octet-stream`) is recognised by its first bytes and handed to yt-dlp,
    instead of being saved as a small text file; a real small text file still
    downloads normally;
  - DRM is also checked in the **first variant** of an HLS master playlist (masters
    often carry no key tags while every variant has SAMPLE-AES); plain AES-128 still
    passes;
  - **live** streams (no `#EXT-X-ENDLIST`, `EVENT` playlists, DASH `type="dynamic"`)
    are refused with "Live stream – save it after the broadcast ends" (code `live`),
    instead of recording until cancelled and losing everything;
  - segment CDNs that check `Origin` get the page's origin with the Referer
    (`--add-headers Origin:…`, only for HLS/DASH and only when the page is another
    origin).
- **JavaScript runtime for YouTube** (`internal/jsruntime`): yt-dlp 2026.11.23 warns
  "No supported JavaScript runtime could be found … some formats may be missing" on
  YouTube; only Deno is enabled by default. Deno 2.9.8 is pinned in `tools.lock.json`
  as `lazy` (not bundled: 42.9 MB zip, 98.1 MB unpacked). The first YouTube job
  downloads it, checks the SHA-256 (taken from Deno's own `.sha256sum` and confirmed by
  hashing), unpacks only `deno.exe` into `tools\deno`, and passes
  `--js-runtimes deno:<path>`. Concurrent jobs share one download; after a failure it
  waits 10 minutes before trying again, and the job runs without it. The job shows
  "Preparing…" meanwhile. Deno's MIT licence ships in `licenses\`. `bump-tools.mjs`
  also bumps Deno (both pin files; a Go test keeps them equal).
- **Player recorder** (experimental, **off by default**; Settings → Experimental):
  - *Record this tab* registers two scripts (MAIN-world recorder, isolated relay)
    **for that tab's site only** and reloads the tab; only the armed tab records
    (`mseHello`), other tabs of the site switch themselves off;
  - the recorder copies what the player appends to each `SourceBuffer` (one track per
    buffer), keeps init segments, drops re-appended duplicates, keeps renditions apart
    after a quality switch (Save takes the largest), stops at 1.5 GB;
  - **DRM**: any `requestMediaKeySystemAccess`, `setMediaKeys` or `encrypted` event drops
    everything and Save answers "DRM-protected – cannot be downloaded";
  - *Save recording* sends the tracks in 4 MB pieces (relay → service worker → host
    `record.begin/chunk/finish`, in order, 4 GB cap); the host joins them with
    `ffmpeg -c copy` (MP4, else MKV) into the default approved folder as a normal job;
    *Stop*, Save or closing the tab unregisters the scripts.
- **Minimal LGPL FFmpeg build**: `release/ffmpeg-minimal.sh` (mingw-w64 cross-build:
  remux/HLS/DASH/AES-128, AAC/Opus/Vorbis/MP3/FLAC decoders, LAME MP3 encoder, https
  via schannel, ffmpeg + ffprobe; refuses `--enable-gpl/nonfree`; ships the exact
  sources and configure flags) and `.github/workflows/ffmpeg-minimal.yml` (manual).
  The installer keeps the stock LGPL build until the minimal one is tested.
- Phases in the job list are translated (Starting, Preparing, Downloading segments,
  Merging…).
- `QD_IDLE_EXIT` (duration) overrides the 10-minute idle exit, for tests and
  measurements. `backend/cmd/qd-measure` reproduces the numbers below.

### Measurements (this machine: 32 logical CPUs, NVMe, local servers)

| What | Result |
|---|---|
| Installer | 71.1 MB |
| Installed | 202.8 MB staged (bin 7.7, extension 0.7, yt-dlp 39.5, ffmpeg 154.7) + licences/help ≈ 207 MB; **+98 MB** in `tools\deno` after the first YouTube download |
| Idle, browser closed | **0 processes** (nothing is started until the extension connects) |
| Idle, port open | working set 46.5 MB, private 46.0 MB, **0 ms CPU** over 10 s |
| Idle exit with the port open | the host left by itself at the idle limit (31 s with `QD_IDLE_EXIT=30s`; 10 min by default); **0 processes** left afterwards |
| Direct download, 1 GiB | 1.2 s (~830 MB/s locally); peak working set 51.9 MB, private 53.7 MB; CPU 1.8 s; SHA-256 verified |
| HLS, 120 s 720p H.264+AAC, 30 segments (yt-dlp + shipped LGPL ffmpeg) | completed in 1.3 s; host peak 53.5 MB; host + yt-dlp + ffmpeg peak 126.8 MB; segment requests carried the `Origin` header; output has video and audio |

The host's Go heap is small; most of the ~46 MB working set while connected is not
explained yet (not FIPS mode, not `GOMAXPROCS`). It only exists while the browser is
connected, since the host exits when idle.

### Verified here
- Go tests: stream sniffing, live detection, variant DRM, AES-128 passes, anonymous
  playlist URL, Origin; recordings (real ffmpeg join of fragmented MP4 tracks, order and
  size checks, refusals); Deno download/verify/cache/back-off and pin = lock.
- Extension tests (134): the recorder in a fake page (tracks, init/duplicates, quality
  switch, WebM, DRM via EME/setMediaKeys/encrypted, unarmed tab, spoofed source),
  control helpers, UI keys in both languages.
- `qd-measure` end to end against the real host, yt-dlp and the shipped LGPL ffmpeg.

### Not verified
- **Deno with real YouTube**: running the downloaded `deno.exe` was blocked in this
  session by the tool permission policy, so `--js-runtimes deno:` is untested end to end.
- **The player recorder in a real browser** (registration, reload, real players,
  real EME pages).
- **The minimal FFmpeg workflow** has not run (no push); its output is not used yet.
- A live HLS/DASH stream from a real site.

## 2.1.0 — Detected view: previews, lightbox, grid

**What:** hover a detected item for ~300 ms → a larger preview near the pointer,
fitted to the panel at the real aspect ratio. Click → a lightbox (Esc, ✕ or a click
outside closes; ← → move; name, dimensions, size, site, Download, Open source page).
A Cards/Grid switch in the toolbar (remembered as `detectedLayout`). Same document,
so it works in the popup, the side panel and the full tab.

**Evaluated first (headless Edge 158, temporary profile, a local server that logs
request headers):**

| Question | Result |
|---|---|
| Do `<img>`/`<video>` in an extension page send the user's cookies? | **Yes**, even with `crossorigin="anonymous"`: host permissions make them same-site. The old Detected thumbnails did too. |
| Can we stop that? | `fetch(credentials:'omit')` works but buffers whole files. A DNR **session rule** (`modifyHeaders`, remove `cookie`, `initiatorDomains: [our id]`, `resourceTypes: image, media`) strips them from every preview, thumbnail and poster: 40/40 preview requests arrived with no cookie. |
| Referer? | Extension pages send none. Sites that require one fail → we fall back; we never forge one. |
| Direct MP4/WebM in a `<video>`? | Plays (with or without CORS headers). |
| Referer/cookie-gated video, expired link? | `error` fast → poster + ▶. |
| HLS/DASH manifests, V+A pairs, site pages | Not playable as a plain `<video>` (a pair's video track would be silent). Poster + ▶ + duration. |

**Decision:** play video only for single direct MP4/WebM files (`playableVideo`):
muted on hover, `preload="none"`, started only after the hover delay, stopped and
released (`src` removed, `load()`) on leave, one shared hover `<video>` (so at most
one plays), with controls in the lightbox. Everything else shows the poster with ▶.
A video that fails at load time (403, missing Referer) falls back to its poster.

**Fixed on the way:** the sniffer recorded the extension's own thumbnail/preview
requests as new finds (the full-tab page has a tab id). Requests whose initiator is
our own origin are now ignored (`fromOwnPages`).

**Checked in headless Edge** (seeded items, CDP mouse/keyboard, screenshots at
420×600, 380×900 and 1280×820): hover appears after the delay and not before
(hidden at 150 ms), stays inside the viewport, portrait keeps 0.563; the direct
clip plays muted on hover and is released on leave; the Referer-gated clip ends on
its poster with ▶ 0:04; the lightbox walks all 9 items with → and wraps, a blocked
full-size image falls back to its thumbnail, a blocked one with no thumbnail shows
"No preview", DRM shows a disabled DRM button; Esc and a click outside close it and
release the video; Grid gives 4/3/5 columns of square tiles with type badges, no
horizontal scroll; the layout is remembered across reloads; Thai labels apply.

**Not verified:** real Instagram/Facebook/X/TikTok CDNs (which of their URLs play
or show without a Referer), and the real popup window (headless emulates its size).


**After the 2.1.0 release (CI on GitHub's runners):** the first CI runs failed.
(1) Windows checks files out with CRLF, so `gofmt -l` flagged every file:
`.gitattributes` now pins `*.go`, `go.mod`, `go.sum` to LF. (2) A real bug: a root
approved under an 8.3 short name (`C:\Users\RUNNER~1\...`) refused to resume a job
whose folder was remembered by its long name, because the "before creating" check
compared only the paths as written. It now also compares the roots' resolved
locations, and an existing folder's resolved location (nothing new is created
outside a root; `TestShortAndLongNamesAreTheSameRoot`). (3) The cookie-file DACL
test now compares Windows' own SDDL spelling (the built-in Administrator prints as
`LA`). The fix is on main/v2, not in the 2.1.0 installer; it ships in the next release.
(4) A flaky splice: `discardStaleParts` ignored a failed delete, and Windows refuses to
delete a file that something still holds open (in the test, the previous manager's
writer; in real life, an antivirus scan or a preview). The old bytes were then resumed
into the new version. It now retries for ~3 s and otherwise fails the job with a clear
message, never splicing (`TestLockedStalePartFailsInsteadOfSplicing`,
`TestBrieflyLockedStalePartIsRetried`). (5) `node --test <folder>` needs Node 24+;
the scripts and workflows now pass a glob, which Node 22 (CI) understands.

**2026-12-05, signing stays local:** the minisign key will not go to GitHub.
`release.yml` no longer signs: a tag push tests, builds and attaches the unsigned
artifacts to a **draft** (never installed: hosts require `SHA256SUMS.minisig`), or
leaves an already published release alone; *Run workflow* is a dry run that keeps the
artifacts on the run. The local signing steps are in `docs/RELEASING.md`.

## 2.2.0: smaller, clean uninstall, security audit (2026-12-05)

### Size

| | 2.1.1 | 2.2.0 |
|---|---|---|
| Installer | 71.1 MB | **25.8 MB** |
| Installed (staged files) | 202.5 MB | **63.4 MB** |
| of which ffmpeg + ffprobe | 154.7 MB (shared LGPL build, DLLs) | **15.5 MB** (minimal static LGPL) |
| of which yt-dlp (onedir) | 39.5 MB | 39.5 MB |
| of which qd-host | 7.7 MB | 7.8 MB |
| After the first YouTube download | ≈ 300 MB (+ Deno 93.5 MB, caches outside our folder) | **162 MB** (Deno + caches inside `tools\`) |

Decisions:

- **ffmpeg**: our own minimal build (`release/ffmpeg-minimal.sh`, pre-release
  `ffmpeg-9.1-minimal-r1` with the full source). It passes every use as a real job
  (`ffmpeg_compat_test.go`): pairs H.264/AAC, VP9/Opus, AV1/Opus into MP4 and
  VP8/Vorbis into MKV, the recorder (WebM VP8/VP9 + Opus, fragmented MP4), HLS plain
  and AES-128 through yt-dlp, HLS read by ffmpeg itself, DASH merges, MP3 from AAC and
  Opus. Two decoders are needed although nothing is re-encoded: VP9 (the MP4 muxer
  reads the pixel format for `vpcC`) and H.264 (ffmpeg reading HLS needs the
  dimensions).
- **JS runtime**: yt-dlp supports Deno (recommended), Node ≥ 22, Bun (deprecated) and
  QuickJS. QuickJS is 2 MB but runs the YouTube player code without a sandbox and
  through temporary files; Deno runs it sandboxed with no file or network access.
  Deno stays: lazy, pinned, hash-checked, only one official Windows build exists.
- **yt-dlp**: onedir stays. The one-file build is 22.5 MB instead of 39.5 MB on disk
  but unpacks ~30 MB into `%TEMP%\_MEI…` on every run (1.4 s instead of 0.3 s start,
  and antivirus scanners inspect each unpacked copy). Nothing is trimmed from the
  onedir: the updater replaces it as a whole.
- qd-host is built with `-trimpath -ldflags "-s -w"` (already so); PNGs and the
  `.ico` are recompressed losslessly; Inno Setup uses `lzma2/ultra64` (solid):
  25.8 MB instead of 26.3 MB with `lzma2/max`.
- Toolbar icon (16/32 px): the flame and the hat only (`extension/icons/src`).

### Uninstall

The uninstaller first runs `qd-host --uninstall-cleanup`: it stops the programs
running from this installation's `bin\` and `tools\` (never another program with
the same name, never the uninstaller itself) and deletes the partial files of the
journal's unfinished jobs and the `.qd-parts` folders of journal-named folders, only
in approved folders, never through a junction. Then the whole program/data folder
goes (logs, journal, settings, staged updates, `qd-host.old.exe`, tools, Deno and
the caches, leftover cookie files), the three browser registrations, the Apps entry,
and our setup's own logs in `%TEMP%`. A final message (Thai/English) asks to remove
the extension in `chrome://extensions`.

Tested with a separate identity (`ISCC /DTestIdentity`): install, a YouTube download
(Deno fetched, caches in `tools\cache`), a direct download and an HLS download
interrupted, a host still running and downloading, silent uninstall. Left on disk:
only the finished download; the before/after listing of `%LOCALAPPDATA%`,
`%APPDATA%`, `%TEMP%`, the profile, `.cache`, the Start menu, the Desktop, the
scheduled tasks and the HKCU NativeMessagingHosts/Uninstall/Run/Classes keys is
identical, except Inno Setup's own `is-…-uninstall.tmp` (the running uninstaller's
copy of itself, removed by Inno at its next run). Found and fixed on the way: the
cleanup stopped the uninstaller itself (exit code 1, empty folder left), and Inno
removes the folder only if it created it.

Earlier versions wrote yt-dlp's cache to `%USERPROFILE%\.cache\yt-dlp` and Deno's to
`%LOCALAPPDATA%\deno`. They are not deleted automatically (they may belong to the
user's own yt-dlp or Deno); delete them by hand if nothing else uses them. Copies
that updated themselves from ≤ 2.1.1 keep their old uninstaller (it asks about data
and does not clean partial files) until the 2.2.0 setup is run once.

### Security audit

- Cookies: Go's HTTP client copied the Cookie header to every same-site redirect,
  regardless of path, Secure and host-only. Each hop now gets exactly its own cookies.
  Tests: cookie values never reach the journal, `host.log`, the private folder or
  any message to the extension.
- Logs: redacted (query strings, signed path segments, Cookie/Authorization headers,
  token parameters) and rotated at 1 MiB; logs written by older versions are scrubbed
  at start-up (a real 2.1.1 log held 94 lines with signed CDN tokens).
- yt-dlp runs with `--ignore-config`, its cache and Deno's inside `tools\cache`;
  Deno makes no update check and never prompts.
- Network: only the download targets, GitHub (updates, the pinned Deno). Update
  assets are accepted only from the repository's own release download URL; update
  requests carry no cookies and a fixed User-Agent. No telemetry.
- Native messaging: only our extension ID (other origins refused, tested); frames
  over 16 MiB end the session; malformed frames get an error reply.
- Debug capture export: no query strings, user names masked in sources and keys.
- Repository: CI job `secrets` (gitleaks 8.30.1, pinned and hash-checked, full
  history of every branch, `.gitleaks.toml`); `.gitignore` covers keys, cookie files,
  logs and env files. Full-history scan: clean (four findings were public values,
  allowlisted by value: minisign's own public key, the extension's public key, an RFC
  6455 test vector).
- Keys: `%USERPROFILE%\.quickdownload-keys` and both files carry only the user's
  own full-control entry (inheritance off). The minisign key stays unencrypted, as
  decided.
