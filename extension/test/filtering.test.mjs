/**
 * Tests for the size floor, the smart domain filter and the cookie allowlist.
 *
 * Run with: npm test
 */

import test from 'node:test';
import assert from 'node:assert/strict';

import { hostInList, isAdHost, parseDomainList, sniffDecision } from '../dist/js/filters.js';
import { readFileSync } from 'node:fs';
import {
  DEFAULT_MIN_IMAGE_BYTES,
  DEFAULT_SETTINGS,
  FLOATING_BUTTON_MARGIN_MAX,
  FLOATING_BUTTON_MARGIN_MIN,
  SETTINGS_VERSION,
  migrateSettings,
} from '../dist/js/types.js';

const KB = 1024;

/** Settings as the popup ships them by default. */
const strict = {
  smartFilter: true,
  minBytes: 500 * KB,
  imageMinBytes: 30 * KB,
  captureImages: true,
  captureStreams: true,
};
const permissive = { ...strict, smartFilter: false };

// ---------------------------------------------------------------------------
// Defaults
// ---------------------------------------------------------------------------

test('defaults match the documented behaviour', () => {
  assert.deepEqual(DEFAULT_SETTINGS.cookieAllowlist, ['instagram.com', 'facebook.com']);
  assert.equal(DEFAULT_SETTINGS.minFileSizeKB, 500);
  assert.equal(DEFAULT_SETTINGS.smartFilter, true);
});

test('the floating button ships on, top right, 10px from the corner', () => {
  assert.equal(DEFAULT_SETTINGS.floatingButtonEnabled, true);
  assert.equal(DEFAULT_SETTINGS.floatingButtonPosition, 'top-right');
  assert.equal(DEFAULT_SETTINGS.floatingButtonMargin, 10);
});

test('every corner the panel offers is one the content script accepts', () => {
  // The <select> in panel.html and the whitelist in content.ts are written out
  // separately - the content script cannot import, so it re-declares them.
  // A corner in one list and not the other silently does nothing.
  const html = readFileSync(new URL('../panel.html', import.meta.url), 'utf8');
  const select = html.slice(html.indexOf('id="set-fab-position"'), html.indexOf('</select>', html.indexOf('id="set-fab-position"')));
  const offered = [...select.matchAll(/value="([a-z-]+)"/g)].map((m) => m[1]).sort();
  const content = readFileSync(new URL('../src/content.ts', import.meta.url), 'utf8');
  for (const corner of offered) assert.ok(content.includes(`'${corner}'`), `content.ts does not accept ${corner}`);
  assert.deepEqual(offered, ['bottom-left', 'bottom-right', 'top-left', 'top-right']);
  assert.ok(offered.includes(DEFAULT_SETTINGS.floatingButtonPosition));
});

test('the margin bounds leave the button on the video', () => {
  assert.equal(FLOATING_BUTTON_MARGIN_MIN, 0);
  assert.ok(FLOATING_BUTTON_MARGIN_MAX <= 200, 'a larger margin can push it off a small player');
  assert.ok(DEFAULT_SETTINGS.floatingButtonMargin >= FLOATING_BUTTON_MARGIN_MIN);
  assert.ok(DEFAULT_SETTINGS.floatingButtonMargin <= FLOATING_BUTTON_MARGIN_MAX);
});

// ---------------------------------------------------------------------------
// Size floor
// ---------------------------------------------------------------------------

test('media below the size floor is ignored', () => {
  const small = sniffDecision('https://cdn.example.com/clip.mp4', 'video/mp4', 200 * KB, strict);
  assert.equal(small.keep, false);
  assert.match(small.reason, /500 KB/);

  const big = sniffDecision('https://cdn.example.com/clip.mp4', 'video/mp4', 900 * KB, strict);
  assert.equal(big.keep, true);
});

test('an unknown size is not treated as a small file', () => {
  // Chunked responses carry no Content-Length. Dropping every unsized video
  // would lose exactly the long ones worth keeping.
  const d = sniffDecision('https://cdn.example.com/clip.mp4', 'video/mp4', 0, strict);
  assert.equal(d.keep, true, d.reason);
});

test('images of unknown size are rejected', () => {
  // An image that will not declare its size is almost always a tracking pixel.
  const d = sniffDecision('https://cdn.example.com/pic.jpg', 'image/jpeg', 0, strict);
  assert.equal(d.keep, false);
});

test('images have their own floor; the video floor does not apply to them', () => {
  // v1 took the larger of the two floors, so the 500 KB video floor hid
  // nearly every photo on the web.
  const opts = { ...strict, minBytes: 500 * KB, imageMinBytes: 30 * KB };
  assert.equal(sniffDecision('https://x.test/a.jpg', 'image/jpeg', 100 * KB, opts).keep, true);
  assert.equal(sniffDecision('https://x.test/a.jpg', 'image/jpeg', 20 * KB, opts).keep, false);
  // And a strict image floor does not touch videos.
  const flipped = { ...strict, minBytes: 50 * KB, imageMinBytes: 300 * KB };
  assert.equal(sniffDecision('https://x.test/a.jpg', 'image/jpeg', 100 * KB, flipped).keep, false);
  assert.equal(sniffDecision('https://x.test/a.mp4', 'video/mp4', 100 * KB, flipped).keep, true);
});

test('"Any size" keeps sized images but still drops unsized ones', () => {
  const any = { ...strict, imageMinBytes: 0 };
  assert.equal(sniffDecision('https://x.test/a.jpg', 'image/jpeg', 2 * KB, any).keep, true);
  assert.equal(sniffDecision('https://x.test/a.jpg', 'image/jpeg', 0, any).keep, false);
});

// ---------------------------------------------------------------------------
// Settings migration
// ---------------------------------------------------------------------------

test('fresh settings are the defaults, at the current version', () => {
  const s = migrateSettings(undefined);
  assert.equal(s.settingsVersion, SETTINGS_VERSION);
  assert.equal(s.minImageBytes, DEFAULT_MIN_IMAGE_BYTES);
  assert.equal(s.language, 'auto');
  assert.equal(s.partialCleanupDays, 7);
});

test('v1 settings move to the new image floor and drop the free-form save path', () => {
  // v1's 100 KB default was the old stacked floor; v2 lets the host enforce
  // approved folders, so a v1 path typed by hand is not carried over.
  const s = migrateSettings({ minImageBytes: 100 * KB, savePath: 'C:\Windows', captureImages: false });
  assert.equal(s.minImageBytes, 30 * KB);
  assert.equal(s.savePath, '');
  assert.equal(s.captureImages, false, 'other choices survive');
  assert.equal(s.settingsVersion, SETTINGS_VERSION);
});

test('a v2 choice is left alone', () => {
  const s = migrateSettings({ settingsVersion: SETTINGS_VERSION, minImageBytes: 100 * KB, savePath: 'D:\Videos', language: 'th' });
  assert.equal(s.minImageBytes, 100 * KB);
  assert.equal(s.savePath, 'D:\Videos');
  assert.equal(s.language, 'th');
});

test('the size floor never applies to streaming manifests', () => {
  // A manifest is a few hundred bytes of text standing for a whole movie.
  // Applying a file-size floor to it would filter out every stream there is.
  for (const [url, mime] of [
    ['https://cdn.example.com/live/master.m3u8', 'application/vnd.apple.mpegurl'],
    ['https://cdn.example.com/vod/manifest.mpd', 'application/dash+xml'],
  ]) {
    const d = sniffDecision(url, mime, 900, strict);
    assert.equal(d.keep, true, `${url}: ${d.reason}`);
    assert.equal(d.kind, 'stream');
  }
});

// ---------------------------------------------------------------------------
// Smart domain filter
// ---------------------------------------------------------------------------

test('smart filter rejects ad and tracking networks', () => {
  const ads = [
    'https://securepubads.g.doubleclick.net/video.mp4',
    'https://cdn.taboola.com/promo.mp4',
    'https://x.adnxs.com/creative.mp4',
    'https://ads.pubmatic.com/spot.mp4',
  ];
  for (const url of ads) {
    assert.equal(isAdHost(url), true, url);
    assert.equal(sniffDecision(url, 'video/mp4', 5e6, strict).keep, false, url);
  }
});

test('smart filter OFF lets those domains through but keeps the size floor', () => {
  const url = 'https://cdn.taboola.com/promo.mp4';
  assert.equal(sniffDecision(url, 'video/mp4', 5e6, permissive).keep, true);
  // Still filtered when it is small - the size rule is always active.
  const small = sniffDecision(url, 'video/mp4', 50 * KB, permissive);
  assert.equal(small.keep, false);
  assert.match(small.reason, /KB floor/);
});

test('smart filter OFF still rejects non-media and segments', () => {
  // Structural rules, not a matter of taste: telemetry answers with JSON and a
  // lone segment cannot be downloaded on its own.
  assert.equal(sniffDecision('https://www.youtube.com/api/stats/atr', 'application/json', 900, permissive).keep, false);
  assert.equal(sniffDecision('https://cdn.example.com/seg001.ts', 'video/mp2t', 9e6, permissive).keep, false);
});

test('Instagram and Facebook CDNs are never blanket-blocked', () => {
  // Blocking them would break the very downloads the cookie allowlist enables.
  // Small background fragments are handled by the size floor instead.
  const url = 'https://scontent.cdninstagram.com/v/t50.2886-16/reel.mp4';
  assert.equal(sniffDecision(url, 'video/mp4', 4e6, strict).keep, true);
  assert.equal(sniffDecision(url, 'video/mp4', 60 * KB, strict).keep, false);
});

// ---------------------------------------------------------------------------
// Cookie allowlist
// ---------------------------------------------------------------------------

test('the allowlist matches a domain and its subdomains, not lookalikes', () => {
  const list = ['instagram.com', 'facebook.com'];
  assert.equal(hostInList('https://www.instagram.com/reel/abc/', list), true);
  assert.equal(hostInList('https://scontent.cdninstagram.com/x.mp4', list), false);
  assert.equal(hostInList('https://web.facebook.com/watch/', list), true);
  assert.equal(hostInList('https://www.youtube.com/watch?v=x', list), false);
  // The classic suffix bug.
  assert.equal(hostInList('https://instagram.com.evil.test/', list), false);
  assert.equal(hostInList('https://notinstagram.com/', list), false);
});

test('an empty allowlist allows nothing', () => {
  assert.equal(hostInList('https://www.instagram.com/', []), false);
});

test('the domain list is normalised as the user types it', () => {
  const parsed = parseDomainList(`
    https://www.Instagram.com/
    facebook.com, x.com
    *.example.org
    garbage
  `);
  assert.deepEqual(parsed, ['instagram.com', 'facebook.com', 'x.com', '*.example.org']);
  // A wildcard entry still matches through hostInList.
  assert.equal(hostInList('https://cdn.example.org/a.mp4', ['*.example.org']), true);
});
