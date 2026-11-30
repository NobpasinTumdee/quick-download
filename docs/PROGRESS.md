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
| 0 — Safety & hygiene | Done, awaiting approval |
| 1 — Host core | Not started |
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
