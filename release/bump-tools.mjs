// Updates tools/tools.lock.json to the newest yt-dlp and LGPL FFmpeg builds.
//
//   node release/bump-tools.mjs            # rewrite tools.lock.json if anything is newer
//   node release/bump-tools.mjs --dry-run  # only report
//
// Every new hash comes from the publisher's own checksum file (yt-dlp
// SHA2-256SUMS, FFmpeg-Builds checksums.sha256) AND is confirmed by
// downloading the file and hashing it. Used by .github/workflows/tools-bump.yml,
// which opens a pull request with the result; nothing is merged automatically.

import crypto from 'node:crypto';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');
const LOCK = path.join(ROOT, 'tools', 'tools.lock.json');
// The host embeds its own copy of the Deno pin (a Go test keeps them equal).
const DENO_PIN = path.join(ROOT, 'backend', 'internal', 'jsruntime', 'deno.lock.json');
const dryRun = process.argv.includes('--dry-run');

const headers = { 'User-Agent': 'quick-download-tools-bump', Accept: 'application/vnd.github+json' };
if (process.env.GITHUB_TOKEN) headers.Authorization = `Bearer ${process.env.GITHUB_TOKEN}`;

async function json(url) {
  const res = await fetch(url, { headers });
  if (!res.ok) throw new Error(`${url}: ${res.status}`);
  return res.json();
}

async function text(url) {
  const res = await fetch(url, { headers: { 'User-Agent': headers['User-Agent'] }, redirect: 'follow' });
  if (!res.ok) throw new Error(`${url}: ${res.status}`);
  return res.text();
}

async function sha256Of(url) {
  const res = await fetch(url, { headers: { 'User-Agent': headers['User-Agent'] }, redirect: 'follow' });
  if (!res.ok) throw new Error(`${url}: ${res.status}`);
  return crypto.createHash('sha256').update(Buffer.from(await res.arrayBuffer())).digest('hex');
}

const sumFor = (sums, name) => {
  for (const line of sums.split(/\r?\n/)) {
    const [hash, file] = line.trim().split(/\s+\*?/);
    if (file === name && /^[0-9a-f]{64}$/.test(hash)) return hash;
  }
  return undefined;
};

async function latestYtDlp() {
  const rel = await json('https://api.github.com/repos/yt-dlp/yt-dlp/releases/latest');
  const tag = rel.tag_name;
  const base = `https://github.com/yt-dlp/yt-dlp/releases/download/${tag}`;
  const published = sumFor(await text(`${base}/SHA2-256SUMS`), 'yt-dlp_win.zip');
  if (!published) throw new Error(`yt-dlp ${tag}: yt-dlp_win.zip not in SHA2-256SUMS`);
  return { tag, base, published };
}

async function latestFfmpeg(current) {
  const series = /lgpl-shared-(\d+\.\d+)\.zip$/.exec(current.url)?.[1];
  const releases = await json('https://api.github.com/repos/FFmpeg-Builds/FFmpeg-Builds/releases?per_page=10');
  for (const rel of releases) {
    if (!rel.tag_name.startsWith('autobuild-')) continue;
    // Stay on the same release series (e.g. 9.1); a new series is a manual decision.
    const asset = rel.assets.find((a) => new RegExp(`^ffmpeg-n${series.replace('.', '\\.')}[^/]*-win64-lgpl-shared-${series.replace('.', '\\.')}\\.zip$`).test(a.name));
    const sums = rel.assets.find((a) => a.name === 'checksums.sha256');
    if (!asset || !sums) continue;
    const published = sumFor(await text(sums.browser_download_url), asset.name);
    if (!published) continue;
    return { rel, asset, sums, published, version: /^ffmpeg-(n[^-]+-\d+-g[0-9a-f]+)/.exec(asset.name)?.[1] ?? asset.name };
  }
  throw new Error(`no FFmpeg-Builds release with an LGPL shared ${series} build`);
}

async function latestDeno() {
  const rel = await json('https://api.github.com/repos/denoland/deno/releases/latest');
  const name = 'deno-x86_64-pc-windows-msvc.zip';
  const asset = rel.assets.find((a) => a.name === name);
  const sums = rel.assets.find((a) => a.name === `${name}.sha256sum`);
  if (!asset || !sums) throw new Error(`deno ${rel.tag_name}: no ${name} with a .sha256sum`);
  // Deno publishes PowerShell Get-FileHash output: "Hash : ABC...".
  const published = /\b([0-9A-Fa-f]{64})\b/.exec(await text(sums.browser_download_url))?.[1]?.toLowerCase();
  if (!published) throw new Error(`deno ${rel.tag_name}: cannot read ${sums.name}`);
  return { version: rel.tag_name.replace(/^v/, ''), tag: rel.tag_name, asset, sums, published };
}

async function main() {
  const lock = JSON.parse(fs.readFileSync(LOCK, 'utf8'));
  const changes = [];

  const yt = await latestYtDlp();
  if (yt.tag !== lock.tools['yt-dlp'].version) {
    const zipUrl = `${yt.base}/yt-dlp_win.zip`;
    const licUrl = `https://raw.githubusercontent.com/yt-dlp/yt-dlp/${yt.tag}/LICENSE`;
    if (!dryRun) {
      const got = await sha256Of(zipUrl);
      if (got !== yt.published) throw new Error(`yt-dlp ${yt.tag}: downloaded ${got}, SHA2-256SUMS says ${yt.published}`);
      Object.assign(lock.tools['yt-dlp'], {
        version: yt.tag,
        url: zipUrl,
        sha256: got,
        checksums: `${yt.base}/SHA2-256SUMS`,
        source: `https://github.com/yt-dlp/yt-dlp/tree/${yt.tag}`,
      });
      Object.assign(lock.tools['yt-dlp-license'], { version: yt.tag, url: licUrl, sha256: await sha256Of(licUrl) });
    }
    changes.push(`yt-dlp ${lock.tools['yt-dlp'].version === yt.tag ? '' : `${lock.tools['yt-dlp'].version} -> `}${yt.tag}`);
  }

  // Our own minimal build (release/ffmpeg-minimal.sh) is rebuilt and retested
  // by hand; only a stock FFmpeg-Builds pin is bumped here.
  const ff = lock.tools.ffmpeg.layout === 'static' ? null : await latestFfmpeg(lock.tools.ffmpeg);
  if (!ff) {
    console.log(`ffmpeg: own minimal build ${lock.tools.ffmpeg.version}, not bumped automatically (see "rebuild" in tools.lock.json)`);
  } else if (ff.asset.browser_download_url !== lock.tools.ffmpeg.url) {
    if (!dryRun) {
      const got = await sha256Of(ff.asset.browser_download_url);
      if (got !== ff.published) throw new Error(`ffmpeg: downloaded ${got}, checksums.sha256 says ${ff.published}`);
      const commit = /-g([0-9a-f]+)$/.exec(ff.version)?.[1];
      Object.assign(lock.tools.ffmpeg, {
        version: ff.version,
        build: `FFmpeg-Builds ${ff.rel.tag_name}, win64, LGPL, shared`,
        url: ff.asset.browser_download_url,
        sha256: got,
        checksums: ff.sums.browser_download_url,
        source: commit ? `https://github.com/FFmpeg/FFmpeg/tree/${commit}` : lock.tools.ffmpeg.source,
      });
    }
    changes.push(`ffmpeg -> ${ff.version} (${ff.rel.tag_name})`);
  }

  const dn = await latestDeno();
  if (dn.version !== lock.tools.deno.version) {
    if (!dryRun) {
      const got = await sha256Of(dn.asset.browser_download_url);
      if (got !== dn.published) throw new Error(`deno: downloaded ${got}, ${dn.sums.name} says ${dn.published}`);
      const licUrl = `https://raw.githubusercontent.com/denoland/deno/${dn.tag}/LICENSE.md`;
      Object.assign(lock.tools.deno, {
        version: dn.version,
        url: dn.asset.browser_download_url,
        sha256: got,
        checksums: dn.sums.browser_download_url,
        source: `https://github.com/denoland/deno/tree/${dn.tag}`,
      });
      Object.assign(lock.tools['deno-license'], { version: dn.version, url: licUrl, sha256: await sha256Of(licUrl) });
      fs.writeFileSync(DENO_PIN, JSON.stringify({ version: dn.version, url: lock.tools.deno.url, sha256: got }, null, 2) + '\n');
    }
    changes.push(`deno ${lock.tools.deno.version === dn.version ? '' : `${lock.tools.deno.version} -> `}${dn.version}`);
  }

  if (!changes.length) {
    console.log('tools are up to date');
    return;
  }
  console.log(`${dryRun ? 'would update' : 'updated'}: ${changes.join('; ')}`);
  if (!dryRun) fs.writeFileSync(LOCK, JSON.stringify(lock, null, 2) + '\n');
  if (process.env.GITHUB_OUTPUT) fs.appendFileSync(process.env.GITHUB_OUTPUT, `changes=${changes.join('; ')}\n`);
}

main().catch((err) => {
  console.error(err.message);
  process.exit(1);
});
