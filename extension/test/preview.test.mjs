import { test } from 'node:test';
import assert from 'node:assert/strict';

import {
  LightboxNav,
  PREVIEW_COOKIE_RULE_ID,
  fitBox,
  fromOwnPages,
  isMotion,
  lightboxKey,
  loadWithFallback,
  normaliseLayout,
  placeNear,
  playableVideo,
  previewCookieRule,
  previewSources,
  stepIndex,
  tileSources,
} from '../dist/js/preview.js';
import { DEFAULT_SETTINGS, migrateSettings } from '../dist/js/types.js';

const item = (over = {}) => ({
  id: 'i1',
  url: 'https://cdn.example.com/a.jpg',
  filename: 'a.jpg',
  kind: 'image',
  streamType: 'direct',
  mime: 'image/jpeg',
  size: 1000,
  tabId: 1,
  pageUrl: 'https://example.com/post',
  pageTitle: '',
  seenAt: 0,
  ...over,
});

// ------------------------------------------------------------- layout setting

test('layout defaults to cards and only accepts cards/grid', () => {
  assert.equal(DEFAULT_SETTINGS.detectedLayout, 'cards');
  assert.equal(normaliseLayout('grid'), 'grid');
  assert.equal(normaliseLayout('cards'), 'cards');
  assert.equal(normaliseLayout('tiles'), 'cards');
  assert.equal(normaliseLayout(undefined), 'cards');
});

test('stored layout survives migration; junk is reset', () => {
  assert.equal(migrateSettings({ settingsVersion: 2, detectedLayout: 'grid' }).detectedLayout, 'grid');
  assert.equal(migrateSettings({ settingsVersion: 2, detectedLayout: 'huge' }).detectedLayout, 'cards');
  assert.equal(migrateSettings(undefined).detectedLayout, 'cards');
  assert.equal(migrateSettings({ settingsVersion: 1 }).detectedLayout, 'cards', 'v1 profiles get the default');
});

// ---------------------------------------------------------- lightbox navigation

test('stepIndex wraps both ways', () => {
  assert.equal(stepIndex(0, -1, 3), 2);
  assert.equal(stepIndex(2, 1, 3), 0);
  assert.equal(stepIndex(1, 1, 3), 2);
  assert.equal(stepIndex(0, 1, 1), 0);
  assert.equal(stepIndex(0, 1, 0), -1);
});

test('lightbox keys: arrows move, Esc closes, others ignored', () => {
  assert.equal(lightboxKey('ArrowLeft'), 'prev');
  assert.equal(lightboxKey('ArrowRight'), 'next');
  assert.equal(lightboxKey('Escape'), 'close');
  assert.equal(lightboxKey('Enter'), undefined);
  assert.equal(lightboxKey('a'), undefined);
});

test('LightboxNav opens on the clicked item and walks a fixed snapshot', () => {
  const list = [item({ id: 'a' }), item({ id: 'b' }), item({ id: 'c' })];
  const nav = new LightboxNav();
  assert.equal(nav.open(list, 'b').id, 'b');
  assert.equal(nav.count, 3);
  assert.equal(nav.step(1).id, 'c');
  assert.equal(nav.step(1).id, 'a', 'wraps past the end');
  assert.equal(nav.step(-1).id, 'c', 'wraps past the start');
  list.length = 0; // the live list changing does not move the lightbox
  assert.equal(nav.step(-1).id, 'b');
  nav.close();
  assert.equal(nav.current, undefined);
  assert.equal(nav.step(1), undefined);
});

test('LightboxNav on an unknown id stays closed', () => {
  const nav = new LightboxNav();
  assert.equal(nav.open([item({ id: 'a' })], 'zzz'), undefined);
  assert.equal(nav.step(1), undefined);
});

// ------------------------------------------------------------ URL fallback

test('previews try the full-size image first, then the thumbnail', () => {
  const it = item({ thumbnail: 'https://cdn.example.com/a_small.jpg' });
  assert.deepEqual(previewSources(it), ['https://cdn.example.com/a.jpg', 'https://cdn.example.com/a_small.jpg']);
  assert.deepEqual(tileSources(it), ['https://cdn.example.com/a_small.jpg', 'https://cdn.example.com/a.jpg']);
});

test('a video previews its poster, never the video URL as a picture', () => {
  const v = item({ kind: 'video', url: 'https://v.example.com/a.mp4', mime: 'video/mp4', thumbnail: 'data:image/jpeg;base64,AAA' });
  assert.deepEqual(previewSources(v), ['data:image/jpeg;base64,AAA']);
  assert.deepEqual(tileSources(v), ['data:image/jpeg;base64,AAA']);
  assert.deepEqual(previewSources(item({ kind: 'video', url: 'https://v.example.com/a.mp4' })), []);
});

test('only web, data:image and blob URLs are used; duplicates dropped', () => {
  const it = item({ url: 'https://x.example/a.png', thumbnail: 'https://x.example/a.png' });
  assert.deepEqual(previewSources(it), ['https://x.example/a.png']);
  assert.deepEqual(previewSources(item({ url: 'javascript:alert(1)', thumbnail: 'file:///c:/x.png' })), []);
  assert.deepEqual(previewSources(item({ url: 'blob:https://x.example/123' })), ['blob:https://x.example/123']);
});

class FakeImg {
  constructor(failing) {
    this.failing = new Set(failing);
    this.listeners = { load: new Set(), error: new Set() };
    this.attempts = [];
    this._src = '';
  }
  set src(v) {
    this._src = v;
    this.attempts.push(v);
    // Resolve asynchronously, like a real image.
    queueMicrotask(() => {
      if (this._src !== v) return;
      for (const fn of [...this.listeners[this.failing.has(v) ? 'error' : 'load']]) fn();
    });
  }
  get src() {
    return this._src;
  }
  removeAttribute(name) {
    if (name === 'src') this._src = '';
  }
  addEventListener(type, fn) {
    this.listeners[type].add(fn);
  }
  removeEventListener(type, fn) {
    this.listeners[type].delete(fn);
  }
}

const settle = () => new Promise((r) => setTimeout(r, 0));

test('loadWithFallback: a blocked full-size URL falls back to the thumbnail', async () => {
  const img = new FakeImg(['https://cdn/full.jpg']);
  let result = 'pending';
  loadWithFallback(img, ['https://cdn/full.jpg', 'https://cdn/thumb.jpg'], (src) => (result = src));
  await settle();
  assert.deepEqual(img.attempts, ['https://cdn/full.jpg', 'https://cdn/thumb.jpg']);
  assert.equal(result, 'https://cdn/thumb.jpg');
  assert.equal(img.listeners.load.size + img.listeners.error.size, 0, 'listeners removed');
});

test('loadWithFallback: everything failing clears src and reports undefined', async () => {
  const img = new FakeImg(['a', 'b']);
  let result = 'pending';
  loadWithFallback(img, ['a', 'b'], (src) => (result = src));
  await settle();
  assert.equal(result, undefined);
  assert.equal(img.src, '');
});

test('loadWithFallback: no sources reports undefined at once', () => {
  const img = new FakeImg([]);
  let result = 'pending';
  loadWithFallback(img, [], (src) => (result = src));
  assert.equal(result, undefined);
  assert.deepEqual(img.attempts, []);
});

test('loadWithFallback: cancel stops further attempts and callbacks', async () => {
  const img = new FakeImg(['a']);
  let calls = 0;
  const cancel = loadWithFallback(img, ['a', 'b'], () => calls++);
  cancel();
  await settle();
  assert.deepEqual(img.attempts, ['a']);
  assert.equal(calls, 0);
});

// -------------------------------------------------------------- video rules

test('only direct MP4/WebM files play in the panel', () => {
  const v = (over) => item({ kind: 'video', url: 'https://v.example.com/clip.mp4', mime: 'video/mp4', ...over });
  assert.equal(playableVideo(v()), true);
  assert.equal(playableVideo(v({ mime: 'video/webm', url: 'https://v.example.com/x' })), true);
  assert.equal(playableVideo(v({ mime: '', url: 'https://v.example.com/clip.webm?sig=1' })), true, 'extension decides when the type is unknown');
  assert.equal(playableVideo(v({ mime: 'application/octet-stream' })), true);
  assert.equal(playableVideo(v({ mime: 'video/x-matroska', url: 'https://v.example.com/clip.mkv' })), false);
  assert.equal(playableVideo(v({ streamType: 'hls', url: 'https://v.example.com/master.m3u8', mime: 'application/vnd.apple.mpegurl' })), false);
  assert.equal(playableVideo(v({ streamType: 'dash' })), false);
  assert.equal(playableVideo(v({ streamType: 'pair', audioUrl: 'https://v.example.com/a.mp4' })), false, 'V+A: video without its audio');
  assert.equal(playableVideo(v({ streamType: 'site' })), false);
  assert.equal(playableVideo(v({ drm: true })), false);
  assert.equal(playableVideo(v({ url: 'blob:https://x/1' })), false);
  assert.equal(playableVideo(item()), false, 'an image');
});

test('motion items get a ▶ badge', () => {
  assert.equal(isMotion(item({ kind: 'video' })), true);
  assert.equal(isMotion(item({ kind: 'stream', streamType: 'hls' })), true);
  assert.equal(isMotion(item()), false);
});

// ------------------------------------------------------------------ geometry

test('fitBox keeps the aspect ratio, fits the box and never enlarges', () => {
  assert.deepEqual(fitBox(1920, 1080, 400, 600), { width: 400, height: 225 });
  assert.deepEqual(fitBox(1080, 1920, 400, 560), { width: 315, height: 560 });
  assert.deepEqual(fitBox(200, 100, 400, 400), { width: 200, height: 100 });
  const unknown = fitBox(undefined, undefined, 400, 600);
  assert.equal(unknown.width, 400);
  assert.equal(unknown.height, 225);
});

test('placeNear stays inside the viewport and flips near the edges', () => {
  assert.deepEqual(placeNear(10, 10, 100, 100, 420, 600), { left: 24, top: 24 });
  const right = placeNear(400, 10, 100, 100, 420, 600);
  assert.equal(right.left, 400 - 14 - 100, 'flipped to the left of the pointer');
  const bottom = placeNear(10, 590, 100, 100, 420, 600);
  assert.equal(bottom.top, 590 - 14 - 100, 'flipped above the pointer');
  const huge = placeNear(200, 300, 404, 584, 420, 600);
  assert.deepEqual(huge, { left: 8, top: 8 }, 'a box as big as the popup is pinned inside it');
});

// ---------------------------------------------------------------- privacy

test('requests from our own pages are not sniffed as new media', () => {
  const id = 'kkdneijeaicbncecdhfjolkodalniecl';
  assert.equal(fromOwnPages(`chrome-extension://${id}`, id), true);
  assert.equal(fromOwnPages('https://www.instagram.com', id), false);
  assert.equal(fromOwnPages('chrome-extension://otherextensionidxxxxxxxxxxxxxxxx', id), false);
  assert.equal(fromOwnPages(undefined, id), false);
});

test('the preview rule strips cookies from our own image/media requests only', () => {
  const rule = previewCookieRule('kkdneijeaicbncecdhfjolkodalniecl');
  assert.equal(rule.id, PREVIEW_COOKIE_RULE_ID);
  assert.equal(rule.action.type, 'modifyHeaders');
  assert.deepEqual(rule.action.requestHeaders, [{ header: 'cookie', operation: 'remove' }]);
  assert.deepEqual(rule.condition.initiatorDomains, ['kkdneijeaicbncecdhfjolkodalniecl']);
  assert.deepEqual(rule.condition.resourceTypes, ['image', 'media']);
  assert.ok(PREVIEW_COOKIE_RULE_ID > 3, 'no clash with rules.json ids');
});
