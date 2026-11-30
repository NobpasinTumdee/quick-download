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
| 1 — Host core | Done, awaiting approval |
| 2 — Extension core | Not started |
| 3 — Installer & tools | Not started |
| 4 — Updates | Not started (verification gate first) |
| 5 — Site adapters | Not started (live-traffic verification gate first) |
| 6 — Fallbacks & polish | Not started |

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

**Noticed, not fixed (v1 behaviour, Phase 2):** a download of an HTML page with no
filename gets the name `_.ehtml`. Windows' MIME table lists `.ehtml` first for
`text/html`.
