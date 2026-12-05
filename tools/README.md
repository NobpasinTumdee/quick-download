# tools/

`tools.lock.json` pins the third-party tools the installer bundles:

- **yt-dlp**: the onedir Windows build, `yt-dlp_win.zip`;
- **ffmpeg**: our own minimal, static LGPL build (FFmpeg 9.1 + LAME, about 16 MB
  instead of 155 MB), made by `release/ffmpeg-minimal.sh` in the `ffmpeg-minimal`
  workflow and published with its complete source as a pre-release
  (`ffmpeg-9.1-minimal-r1`). It has only what Quick Download uses: the demuxers,
  muxers, parsers and bitstream filters for MP4/MKV/WebM/HLS/DASH copies, the audio
  decoders and LAME for MP3, and the VP9/H.264 decoders that the MP4 muxer and the HLS
  reader need. `backend/internal/downloader/ffmpeg_compat_test.go` runs every use
  against it (set `QD_FFMPEG` and `QD_FFMPEG_FIXTURES`). `bump-tools.mjs` leaves it
  alone: to move to a newer FFmpeg, change the version in the script, run the
  workflow, run the compatibility tests and update the entry.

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
