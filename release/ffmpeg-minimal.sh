#!/usr/bin/env bash
# Builds a minimal, LGPL-only FFmpeg for Windows x64 by cross-compiling with
# mingw-w64 (Ubuntu). Used by .github/workflows/ffmpeg-minimal.yml.
#
# Only what Quick Download and yt-dlp use:
#   - remux without re-encoding: MP4/MOV, Matroska/WebM, MPEG-TS, ADTS/AAC,
#     MP3, M4A, FLV; HLS and DASH input; AES-128 HLS (built-in crypto);
#   - "Audio only (MP3)": decoders for AAC/Opus/Vorbis/MP3/FLAC and the
#     libmp3lame encoder (LAME is LGPL);
#   - the VP9 decoder: not to transcode, but because MP4's vpcC box needs the
#     pixel format, which ffmpeg only learns by decoding one frame (without it
#     VP9 -> MP4 writes a broken track; AV1 needs no decoder);
#   - the H.264 decoder, for the same reason when ffmpeg itself reads HLS
#     (yt-dlp does for live streams): through the HLS demuxer the picture size
#     is only known after decoding, and MP4 refuses "dimensions not set";
#   - https through Windows' own TLS (schannel), so no OpenSSL/GnuTLS;
#   - ffprobe, which yt-dlp uses to inspect files.
# No --enable-gpl, no --enable-nonfree: the result is LGPL 2.1-or-later.
#
#   FFMPEG_VERSION=8.0 LAME_VERSION=3.100 release/ffmpeg-minimal.sh out/
set -euo pipefail

OUT=$(realpath -m "${1:-out}")
FFMPEG_VERSION=${FFMPEG_VERSION:?set FFMPEG_VERSION, e.g. 8.0}
LAME_VERSION=${LAME_VERSION:-3.100}
FFMPEG_SHA256=${FFMPEG_SHA256:?set FFMPEG_SHA256 (from ffmpeg.org)}
LAME_SHA256=${LAME_SHA256:-ddfe36cab873794038ae2c1210557ad34857a4b6bdc515785d1da9e175b1da1e}
HOST=x86_64-w64-mingw32
WORK=$(mktemp -d)
PREFIX=$WORK/prefix
mkdir -p "$OUT" "$PREFIX"

fetch() { # url sha256 file
  curl -fsSL "$1" -o "$3"
  echo "$2  $3" | sha256sum -c -
}

cd "$WORK"
fetch "https://ffmpeg.org/releases/ffmpeg-$FFMPEG_VERSION.tar.xz" "$FFMPEG_SHA256" ffmpeg.tar.xz
fetch "https://downloads.sourceforge.net/project/lame/lame/$LAME_VERSION/lame-$LAME_VERSION.tar.gz" "$LAME_SHA256" lame.tar.gz

# LAME (LGPL), static.
tar xf lame.tar.gz
(cd "lame-$LAME_VERSION" &&
  ./configure --host=$HOST --prefix="$PREFIX" --disable-shared --enable-static \
    --disable-frontend --disable-decoder --disable-gtktest &&
  make -j"$(nproc)" && make install)

tar xf ffmpeg.tar.xz
cd "ffmpeg-$FFMPEG_VERSION"
CONFIGURE=(
  --prefix="$PREFIX/ffmpeg" --arch=x86_64 --target-os=mingw32 --cross-prefix=$HOST-
  --pkg-config=pkg-config --pkg-config-flags=--static
  --extra-cflags="-I$PREFIX/include" --extra-ldflags="-L$PREFIX/lib -static"
  --enable-static --disable-shared --disable-debug --disable-doc
  --disable-autodetect --enable-schannel --enable-libmp3lame
  --disable-everything
  --enable-ffmpeg --enable-ffprobe --disable-ffplay
  --enable-protocol=file,pipe,http,https,tcp,tls,crypto,data,hls
  --enable-demuxer=mov,matroska,mpegts,aac,mp3,flv,hls,dash,ogg,flac,wav,webm_dash_manifest,concat,data
  --enable-muxer=mp4,mov,ipod,matroska,webm,mpegts,adts,mp3,flv,ogg,opus,flac,wav,null
  --enable-parser=h264,hevc,av1,vp8,vp9,aac,aac_latm,mpegaudio,opus,vorbis,flac,ac3
  --enable-bsf=aac_adtstoasc,h264_mp4toannexb,hevc_mp4toannexb,extract_extradata,vp9_superframe,av1_frame_split,null
  --enable-decoder=aac,aac_latm,mp3,mp3float,opus,vorbis,flac,pcm_s16le,ac3,eac3,vp9,h264
  --enable-encoder=libmp3lame,pcm_s16le
  --enable-filter=aresample,aformat,anull,null,format,copy,acopy
  --enable-swresample
)
PKG_CONFIG_PATH="$PREFIX/lib/pkgconfig" ./configure "${CONFIGURE[@]}" | tee "$OUT/configure.log"
make -j"$(nproc)"
make install

cp "$PREFIX/ffmpeg/bin/ffmpeg.exe" "$PREFIX/ffmpeg/bin/ffprobe.exe" "$OUT/"
$HOST-strip "$OUT/ffmpeg.exe" "$OUT/ffprobe.exe"

# The LGPL requires the corresponding source: ship it next to the binaries.
cp "$WORK/ffmpeg.tar.xz" "$OUT/ffmpeg-$FFMPEG_VERSION-source.tar.xz"
cp "$WORK/lame.tar.gz" "$OUT/lame-$LAME_VERSION-source.tar.gz"
cp COPYING.LGPLv2.1 "$OUT/ffmpeg-LICENSE.txt"
printf '%s\n' "${CONFIGURE[@]}" > "$OUT/configure-flags.txt"

# Refuse to publish anything that is not LGPL.
if grep -Eq -- '--enable-(gpl|nonfree)' "$OUT/configure-flags.txt" || grep -q 'License: .*GPL version [23] or later' "$OUT/configure.log"; then
  echo "not an LGPL build" >&2
  exit 1
fi
grep -i '^License:' "$OUT/configure.log" || true
(cd "$OUT" && sha256sum ffmpeg.exe ffprobe.exe *-source.tar.* > SHA256SUMS)
ls -la "$OUT"
