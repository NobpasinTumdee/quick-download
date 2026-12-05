// Builds a Quick Download release.
//
//   node release/build.mjs [--version 2.0.0] [--no-installer] [--offline]
//
// 1. Tools: every file in tools/tools.lock.json is fetched into build/cache
//    (or taken from there) and must match its pinned SHA-256, or the build
//    stops.
// 2. Stage (build/stage):
//      bin/qd-host.exe   (expectedOrigin and version baked in)
//      extension/        (extension/dist: no sources, maps or node_modules)
//      tools/yt-dlp/     (onedir)
//      tools/ffmpeg/     (LGPL minimal static build: ffmpeg, ffprobe)
//      licenses/, help/, tools.lock.json, VERSION
// 3. Installer: Inno Setup -> build/out/QuickDownload-Setup-<v>.exe
// 4. Update assets in build/out, used by the in-app updater (Phase 4):
//      qd-host-<v>.exe, extension-<v>.zip, SHA256SUMS
//    SHA256SUMS is signed separately (qd-sign, locally or in release.yml).

import { execFileSync } from 'node:child_process';
import crypto from 'node:crypto';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

export const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');
const BUILD = path.join(ROOT, 'build');
const CACHE = path.join(BUILD, 'cache');
const STAGE = path.join(BUILD, 'stage');
const OUT = path.join(BUILD, 'out');
export const EXTENSION_ID = 'kkdneijeaicbncecdhfjolkodalniecl';
const WIN_TAR = path.join(process.env.SystemRoot ?? 'C:\\Windows', 'System32', 'tar.exe');

const args = process.argv.slice(2);
const flag = (name) => args.includes(`--${name}`);
const option = (name, fallback) => {
  const i = args.indexOf(`--${name}`);
  return i >= 0 && args[i + 1] ? args[i + 1] : fallback;
};

export function sha256File(file) {
  return crypto.createHash('sha256').update(fs.readFileSync(file)).digest('hex');
}

export function readLock() {
  return JSON.parse(fs.readFileSync(path.join(ROOT, 'tools', 'tools.lock.json'), 'utf8'));
}

/** Fetches (unless cached) and verifies one pinned file. Throws on a mismatch. */
export async function fetchVerified(name, entry, { offline = false } = {}) {
  fs.mkdirSync(CACHE, { recursive: true });
  const file = path.join(CACHE, `${name}-${entry.sha256.slice(0, 12)}${path.extname(new URL(entry.url).pathname) || ''}`);
  if (!fs.existsSync(file)) {
    if (offline) throw new Error(`${name}: not in build/cache and --offline was given`);
    console.log(`  fetching ${name} ${entry.version} ...`);
    const res = await fetch(entry.url, { redirect: 'follow' });
    if (!res.ok) throw new Error(`${name}: ${entry.url} -> ${res.status}`);
    const tmp = `${file}.download`;
    fs.writeFileSync(tmp, Buffer.from(await res.arrayBuffer()));
    fs.renameSync(tmp, file);
  }
  const got = sha256File(file);
  if (got !== entry.sha256) {
    fs.rmSync(file, { force: true });
    throw new Error(`${name}: SHA-256 mismatch\n  expected ${entry.sha256}\n  got      ${got}\nRefusing to build.`);
  }
  console.log(`  ok ${name} ${entry.version} sha256 ${got.slice(0, 16)}…`);
  return file;
}

function unzip(zip, dest) {
  fs.mkdirSync(dest, { recursive: true });
  execFileSync(WIN_TAR, ['-xf', zip, '-C', dest], { stdio: 'inherit' });
}

function run(cmd, argv, opts = {}) {
  execFileSync(cmd, argv, { stdio: 'inherit', ...opts });
}

function dirSize(dir) {
  let n = 0;
  for (const e of fs.readdirSync(dir, { withFileTypes: true })) {
    const p = path.join(dir, e.name);
    n += e.isDirectory() ? dirSize(p) : fs.statSync(p).size;
  }
  return n;
}

const mb = (n) => `${(n / 1048576).toFixed(1)} MB`;

function findIscc() {
  const candidates = [
    process.env.ISCC,
    path.join(process.env.LOCALAPPDATA ?? '', 'Programs', 'Inno Setup 6', 'ISCC.exe'),
    'C:\\Program Files (x86)\\Inno Setup 6\\ISCC.exe',
    'C:\\Program Files\\Inno Setup 6\\ISCC.exe',
  ].filter(Boolean);
  return candidates.find((p) => fs.existsSync(p));
}

function ffmpegNotice(entry) {
  const sources = [entry.source, ...(entry.sourceExtra ?? [])].map((u) => `  ${u}`).join('\n');
  return `FFmpeg in Quick Download
========================

Quick Download runs ffmpeg.exe and ffprobe.exe as separate programs. They are
an unmodified FFmpeg ${entry.version}, configured with LGPL-only components (no
--enable-gpl, no --enable-nonfree) and only the parts Quick Download and
yt-dlp use, statically linked with the LAME MP3 encoder (also LGPL).

  FFmpeg version:  ${entry.version}
  Build:           ${entry.build}
  Downloaded from: ${entry.url}
  SHA-256:         ${entry.sha256}

FFmpeg and LAME are licensed under the GNU Lesser General Public License,
version 2.1 or later. The full licence text is in ffmpeg-LICENSE.txt next to
this file.

Source code
-----------
The complete corresponding source code (FFmpeg and LAME) of this build:
${sources}
The script that produced it, with every configure flag:
  ${entry.buildScripts}

You may rebuild these programs from that source with the script, or with any
other configuration, and replace ffmpeg.exe and ffprobe.exe in tools\ffmpeg.
If you cannot obtain the source from the links above, open an issue at
https://github.com/NobpasinTumdee/quick-download and it will be provided.
`;
}

async function main() {
  const manifest = JSON.parse(fs.readFileSync(path.join(ROOT, 'extension', 'manifest.json'), 'utf8'));
  const version = option('version', manifest.version);
  if (!/^\d+\.\d+\.\d+$/.test(version)) throw new Error(`bad version ${version}`);
  if (manifest.version !== version) throw new Error(`extension/manifest.json says ${manifest.version}, not ${version}`);
  console.log(`Quick Download ${version}`);

  // 1. Tools
  console.log('==> tools (tools/tools.lock.json)');
  const lock = readLock();
  const files = {};
  for (const [name, entry] of Object.entries(lock.tools)) {
    // Lazy tools are fetched by qd-host on first use, not bundled. Verify the pin
    // only when asked (--verify-lazy), to keep ordinary builds small and fast.
    if (entry.lazy && !flag('verify-lazy')) continue;
    files[name] = await fetchVerified(name, entry, { offline: flag('offline') });
  }

  // 2. Stage
  console.log('==> stage');
  fs.rmSync(STAGE, { recursive: true, force: true });
  fs.mkdirSync(path.join(STAGE, 'bin'), { recursive: true });

  const commit = (() => {
    try {
      return execFileSync('git', ['rev-parse', '--short', 'HEAD'], { cwd: ROOT }).toString().trim();
    } catch {
      return '';
    }
  })();
  const origin = `chrome-extension://${EXTENSION_ID}/`;
  run('go', ['build', '-trimpath', '-ldflags', `-s -w -X main.expectedOrigin=${origin} -X main.version=${version}${commit ? `+${commit}` : ''}`,
    '-o', path.join(STAGE, 'bin', 'qd-host.exe'), './cmd/qd-host'], {
    cwd: path.join(ROOT, 'backend'),
    env: { ...process.env, GOOS: 'windows', GOARCH: 'amd64', CGO_ENABLED: '0' },
  });

  const ext = path.join(ROOT, 'extension');
  if (!fs.existsSync(path.join(ext, 'node_modules', 'typescript'))) run('npm', ['ci'], { cwd: ext, shell: true });
  run(process.execPath, ['scripts/build.mjs'], { cwd: ext });
  fs.cpSync(path.join(ext, 'dist'), path.join(STAGE, 'extension'), { recursive: true });
  fs.rmSync(path.join(STAGE, 'extension', '_metadata'), { recursive: true, force: true });

  const yt = lock.tools['yt-dlp'];
  unzip(files['yt-dlp'], path.join(STAGE, yt.installDir));

  const ff = lock.tools.ffmpeg;
  const ffTmp = fs.mkdtempSync(path.join(os.tmpdir(), 'qd-ffmpeg-'));
  try {
    unzip(files.ffmpeg, ffTmp);
    const [top] = fs.readdirSync(ffTmp);
    const bin = path.join(ffTmp, top, 'bin');
    const dest = path.join(STAGE, ff.installDir);
    fs.mkdirSync(dest, { recursive: true });
    for (const f of fs.readdirSync(bin)) {
      // A shared build (FFmpeg-Builds) also needs its DLLs; the static minimal one has none.
      if (f === 'ffmpeg.exe' || f === 'ffprobe.exe' || (ff.layout === 'shared' && f.endsWith('.dll'))) fs.copyFileSync(path.join(bin, f), path.join(dest, f));
    }
    fs.mkdirSync(path.join(STAGE, 'licenses'), { recursive: true });
    fs.copyFileSync(path.join(ffTmp, top, 'LICENSE.txt'), path.join(STAGE, 'licenses', 'ffmpeg-LICENSE.txt'));
  } finally {
    fs.rmSync(ffTmp, { recursive: true, force: true });
  }

  const lic = path.join(STAGE, 'licenses');
  fs.copyFileSync(path.join(ROOT, 'LICENSE'), path.join(lic, 'QuickDownload-LICENSE.txt'));
  fs.copyFileSync(files['yt-dlp-license'], path.join(lic, 'yt-dlp-LICENSE.txt'));
  fs.copyFileSync(path.join(STAGE, yt.installDir, '_internal', 'THIRD_PARTY_LICENSES.txt'), path.join(lic, 'yt-dlp-THIRD_PARTY_LICENSES.txt'));
  fs.writeFileSync(path.join(lic, 'FFMPEG-NOTICE.txt'), ffmpegNotice(ff));
  const deno = lock.tools.deno;
  fs.copyFileSync(files['deno-license'], path.join(lic, 'deno-LICENSE.md'));
  fs.writeFileSync(
    path.join(lic, 'README.txt'),
    `Quick Download ${version} - licences
  QuickDownload-LICENSE.txt         Quick Download itself (MIT)
  yt-dlp-LICENSE.txt                yt-dlp ${yt.version} (Unlicense)
  yt-dlp-THIRD_PARTY_LICENSES.txt   components bundled in the yt-dlp build (Python, certifi, ...)
  ffmpeg-LICENSE.txt                FFmpeg ${ff.version} (LGPL 2.1 or later)
  FFMPEG-NOTICE.txt                 FFmpeg build details and where to get its source
  deno-LICENSE.md                   Deno ${deno.version} (MIT). Not bundled: downloaded into tools\deno
                                    the first time a YouTube download needs a JavaScript runtime.
`,
  );
  fs.cpSync(path.join(ROOT, 'installer', 'help'), path.join(STAGE, 'help'), { recursive: true });
  fs.copyFileSync(path.join(ROOT, 'tools', 'tools.lock.json'), path.join(STAGE, 'tools.lock.json'));
  fs.writeFileSync(path.join(STAGE, 'VERSION'), `${version}\n`);

  // Nothing that should never ship.
  const walk = (d) => fs.readdirSync(d, { withFileTypes: true }).flatMap((e) => (e.isDirectory() ? walk(path.join(d, e.name)) : [path.join(d, e.name)]));
  for (const f of walk(STAGE)) {
    const rel = path.relative(STAGE, f);
    if (/\.(map|ts)$/i.test(rel) || /node_modules/.test(rel)) throw new Error(`refusing to ship ${rel}`);
    // Private keys, by content: a CA bundle such as certifi's cacert.pem is public and fine.
    if (/\.(pem|key|minisign|txt)$/i.test(rel) && fs.statSync(f).size < 1_000_000) {
      const text = fs.readFileSync(f, 'utf8');
      if (/PRIVATE KEY-----|minisign (encrypted |unencrypted )?secret key/i.test(text)) {
        throw new Error(`refusing to ship a private key: ${rel}`);
      }
    }
  }
  console.log(`  stage: ${mb(dirSize(STAGE))} (${['bin', 'extension', 'tools/yt-dlp', 'tools/ffmpeg'].map((d) => `${d} ${mb(dirSize(path.join(STAGE, d)))}`).join(', ')})`);

  // 3. Installer
  // Start clean: a signature left from an earlier build would not match the new SHA256SUMS.
  fs.rmSync(OUT, { recursive: true, force: true });
  fs.mkdirSync(OUT, { recursive: true });
  if (!flag('no-installer')) {
    const iscc = findIscc();
    if (!iscc) throw new Error('Inno Setup 6 (ISCC.exe) not found; install it or pass --no-installer');
    console.log('==> installer');
    run(iscc, ['/Q', `/DAppVersion=${version}`, `/DStageDir=${STAGE}`, `/DOutDir=${OUT}`, path.join(ROOT, 'installer', 'QuickDownload.iss')]);
  }

  // 4. Update assets
  console.log('==> update assets');
  const hostAsset = path.join(OUT, `qd-host-${version}.exe`);
  fs.copyFileSync(path.join(STAGE, 'bin', 'qd-host.exe'), hostAsset);
  const extZip = path.join(OUT, `extension-${version}.zip`);
  fs.rmSync(extZip, { force: true });
  execFileSync(WIN_TAR, ['-a', '-cf', extZip, '-C', path.join(STAGE, 'extension'), '.'], { stdio: 'inherit' });
  const assets = fs.readdirSync(OUT).filter((f) => f.includes(version) && !f.endsWith('.minisig'));
  const sums = assets.sort().map((f) => `${sha256File(path.join(OUT, f))}  ${f}`).join('\n') + '\n';
  fs.writeFileSync(path.join(OUT, 'SHA256SUMS'), sums);
  for (const f of [...assets, 'SHA256SUMS']) console.log(`  ${f}  ${mb(fs.statSync(path.join(OUT, f)).size)}`);
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  main().catch((err) => {
    console.error(`\nBUILD FAILED: ${err.message}`);
    process.exit(1);
  });
}
