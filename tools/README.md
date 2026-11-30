# tools/

`tools.lock.json` pins the third-party tools the installer bundles:

- **yt-dlp**: the onedir Windows build, `yt-dlp_win.zip`;
- **ffmpeg**: an LGPL, shared-library build from FFmpeg-Builds; only `ffmpeg.exe`,
  `ffprobe.exe` and the DLLs are shipped.

Each entry has its URL, version and SHA-256. `release/build.mjs` downloads each file
into `build/cache` and **refuses to build if a hash differs**. To move to a newer
version, run the `tools-bump` workflow, or check the publisher's own checksum file
(the `checksums` URL in each entry) and update the entry.

## Where the host looks for the tools

1. The `QD_YTDLP` / `QD_FFMPEG` environment variables, if set.
2. The installed tools: `%LOCALAPPDATA%\QuickDownload\tools\yt-dlp\` and `...\tools\ffmpeg\`
   (each tool in its own folder, or flat in `tools\`).
3. The folder holding `qd-host.exe`, and its `tools\` subfolder.
4. The working directory, `.\bin` and `.\tools` (development).
5. `PATH`.

The lookup runs for every job, so new binaries take effect without a restart.

## Development

For a dev build (`host\register-v2.ps1`), put `yt-dlp.exe` and `ffmpeg.exe` in `bin\`.
The binaries stay out of git (see `.gitignore`).
