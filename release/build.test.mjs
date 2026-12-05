// node --test "release/*.test.mjs"
import { test } from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';

import { ROOT, fetchVerified, readLock, sha256File } from './build.mjs';

test('tools.lock.json pins every tool by https URL and SHA-256', () => {
  const { tools } = readLock();
  assert.ok(tools['yt-dlp'] && tools.ffmpeg && tools['yt-dlp-license']);
  for (const [name, t] of Object.entries(tools)) {
    assert.match(t.sha256, /^[0-9a-f]{64}$/, `${name}: sha256`);
    assert.match(t.url, /^https:\/\//, `${name}: url`);
    assert.ok(t.version, `${name}: version`);
  }
  assert.equal(tools['yt-dlp'].layout, 'onedir');
  assert.match(tools['yt-dlp'].url, /yt-dlp_win\.zip$/);
  // LGPL only: a GPL ffmpeg must never be bundled.
  assert.match(tools.ffmpeg.url, /-lgpl-/);
  assert.doesNotMatch(tools.ffmpeg.url, /-gpl-/);
  assert.ok(tools.ffmpeg.source && tools.ffmpeg.license.startsWith('LGPL'));
});

test('a cached file with the wrong hash is refused and removed', async () => {
  const entry = { version: 't', url: 'https://example.invalid/x.zip', sha256: 'a'.repeat(64) };
  const cached = path.join(ROOT, 'build', 'cache', `qd-selftest-${entry.sha256.slice(0, 12)}.zip`);
  fs.mkdirSync(path.dirname(cached), { recursive: true });
  fs.writeFileSync(cached, 'not the real file');
  await assert.rejects(fetchVerified('qd-selftest', entry, { offline: true }), /SHA-256 mismatch/);
  assert.equal(fs.existsSync(cached), false);
});

test('a cached file with the right hash is accepted offline', async () => {
  const tmp = path.join(ROOT, 'build', 'cache', 'qd-selftest-src');
  fs.writeFileSync(tmp, 'hello');
  const sha = sha256File(tmp);
  const cached = path.join(ROOT, 'build', 'cache', `qd-selftest-${sha.slice(0, 12)}.zip`);
  fs.renameSync(tmp, cached);
  try {
    assert.equal(await fetchVerified('qd-selftest', { version: 't', url: 'https://example.invalid/x.zip', sha256: sha }, { offline: true }), cached);
  } finally {
    fs.rmSync(cached, { force: true });
  }
});

test('the installer registers the host for Chrome, Edge and Brave under HKCU only', () => {
  const iss = fs.readFileSync(path.join(ROOT, 'installer', 'QuickDownload.iss'), 'utf8');
  assert.match(iss, /PrivilegesRequired=lowest/);
  assert.match(iss, /DefaultDirName=\{localappdata\}\\\{#AppFolder\}/);
  // The real identity (the test identity, /DTestIdentity, differs on purpose).
  const real = iss.split('#else')[1].split('#endif')[0];
  assert.match(real, /#define AppFolder "QuickDownload"/);
  assert.match(real, /#define HostName "com\.quickdownload\.host"/);
  assert.match(real, /#define AppGuid "\{\{6E0B8F43-2C1D-4E47-9B7A-5A0D3C2F9E11\}"/);
  for (const key of ['Google\\Chrome', 'Microsoft\\Edge', 'BraveSoftware\\Brave-Browser']) {
    assert.ok(iss.includes(`Root: HKCU; Subkey: "Software\\${key}\\NativeMessagingHosts\\{#HostName}"`), key);
  }
  assert.doesNotMatch(iss, /Root: HKLM/);
  assert.match(iss, /allowed_origins": \["chrome-extension:\/\/\{#ExtensionId\}\/"\]/);
});
