/**
 * Phase 2: the sniffer fixes (watch-page patterns, feed -> permalink, srcset,
 * page items), the downloads list rules and the translations.
 *
 * Run with: npm test
 */

import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync, readdirSync } from 'node:fs';

import {
  canonicalPermalink,
  isFeedPage,
  isWatchPageUrl,
  itemsFromScan,
  pageDownloadTarget,
  pickLargestSrcset,
  resolvePermalink,
} from '../dist/js/filters.js';
import { errorKey, jobActions, orderJobs, resumeNoteKey, sizeText, totals } from '../dist/js/jobView.js';
import { format, resolveLang } from '../dist/js/i18n.js';

// ---------------------------------------------------------------------------
// Watch pages
// ---------------------------------------------------------------------------

test('post and video URLs of the supported sites are watch pages', () => {
  for (const url of [
    'https://www.instagram.com/p/C9abc_12-x/',
    'https://www.instagram.com/reel/C9abc123/',
    'https://www.instagram.com/reels/C9abc123/',
    'https://www.instagram.com/tv/C9abc123/',
    'https://www.instagram.com/some.user/p/C9abc123/',
    'https://www.instagram.com/some.user/reel/C9abc123/',
    'https://www.instagram.com/stories/some.user/3412345678901234567/',
    'https://www.facebook.com/reel/1234567890',
    'https://www.facebook.com/somepage/videos/1234567890/',
    'https://www.facebook.com/watch/?v=1234567890',
    'https://www.facebook.com/share/v/1AbCdEf/',
    'https://www.facebook.com/share/r/1AbCdEf/',
    'https://www.facebook.com/story.php?story_fbid=123&id=456',
    'https://www.facebook.com/permalink.php?story_fbid=123&id=456',
    'https://www.facebook.com/stories/1234567890/UzpfSTEw=/',
    'https://m.facebook.com/somepage/videos/1234567890/',
    'https://fb.watch/abcDEF123/',
    'https://www.tiktok.com/@some.user/video/7301234567890123456',
    'https://m.tiktok.com/@some.user/video/7301234567890123456',
    'https://www.tiktok.com/t/ZT8abcdef/',
    'https://vm.tiktok.com/ZMabcdef/',
    'https://vt.tiktok.com/ZSabcdef/',
    'https://x.com/someone/status/1790000000000000000',
    'https://x.com/i/status/1790000000000000000',
    'https://twitter.com/someone/status/1790000000000000000/video/1',
    'https://m.youtube.com/watch?v=dQw4w9WgXcQ',
    'https://music.youtube.com/watch?v=dQw4w9WgXcQ',
    'https://www.youtube.com/shorts/dQw4w9WgXcQ',
    'https://www.reddit.com/r/videos/comments/abc123/title/',
    'https://www.reddit.com/r/videos/s/AbCdEf123',
    'https://v.redd.it/abc123def',
    'https://player.vimeo.com/video/123456789',
    'https://vimeo.com/123456789',
    'https://dai.ly/x8abcde',
    'https://clips.twitch.tv/SomeClipSlug',
    'https://b23.tv/AbCdEf',
  ]) {
    assert.equal(isWatchPageUrl(url), true, url);
  }
});

test('feeds, profiles and home pages are not', () => {
  for (const url of [
    'https://www.instagram.com/',
    'https://www.instagram.com/some.user/',
    'https://www.instagram.com/explore/',
    'https://www.instagram.com/reels/',
    'https://www.facebook.com/',
    'https://www.facebook.com/watch/',
    'https://www.facebook.com/somepage',
    'https://www.facebook.com/story.php',
    'https://www.tiktok.com/foryou',
    'https://www.tiktok.com/@some.user',
    'https://x.com/home',
    'https://x.com/someone',
    'https://www.reddit.com/r/videos/',
  ]) {
    assert.equal(isWatchPageUrl(url), false, url);
    assert.equal(isFeedPage(url), true, url);
  }
  // An unknown site is neither: its page goes to yt-dlp's generic extractor.
  assert.equal(isFeedPage('https://news.example.com/'), false);
});

// ---------------------------------------------------------------------------
// Feed -> permalink
// ---------------------------------------------------------------------------

test('the nearest level with a post link wins', () => {
  const levels = [
    ['/explore/tags/cats/'],
    ['/p/NEAR123/', '/p/NEAR123/?img_index=2'],
    ['/p/FAR456/', '/p/FAR456/', '/p/FAR456/'],
  ];
  assert.equal(resolvePermalink(levels, 'https://www.instagram.com/'), 'https://www.instagram.com/p/NEAR123/');
});

test('within a level, the most-linked post wins', () => {
  // A card links its own post from the timestamp, the caption and the
  // comments; a "suggested" post appears once.
  const levels = [[
    'https://x.com/a/status/111',
    'https://x.com/b/status/222',
    'https://x.com/b/status/222/photo/1',
    'https://x.com/b/status/222?s=20',
  ]];
  // /photo/1 is still a watch page for /status/222; the canonical form
  // drops the query, so the ?s=20 copy counts toward the same post.
  assert.equal(resolvePermalink(levels, 'https://x.com/home'), 'https://x.com/b/status/222');
});

test('no post link anywhere resolves to nothing', () => {
  assert.equal(resolvePermalink([['/friends/', '/groups/feed/']], 'https://www.facebook.com/'), null);
  assert.equal(resolvePermalink(undefined, 'https://www.facebook.com/'), null);
  assert.equal(resolvePermalink([['javascript:void(0)', '::bad::']], 'https://www.facebook.com/'), null);
});

test('canonical permalinks keep what identifies the post and nothing else', () => {
  assert.equal(
    canonicalPermalink('https://www.facebook.com/story.php?story_fbid=1&id=2&__cft__=xyz#c'),
    'https://www.facebook.com/story.php?story_fbid=1&id=2',
  );
  assert.equal(
    canonicalPermalink('https://www.instagram.com/reel/ABC/?igsh=tracking'),
    'https://www.instagram.com/reel/ABC/',
  );
  assert.equal(
    canonicalPermalink('https://www.youtube.com/watch?v=dQw4w9WgXcQ&list=RD1&index=3'),
    'https://www.youtube.com/watch?v=dQw4w9WgXcQ',
  );
});

test('the floating button: a file is itself, a blob video is its post', () => {
  assert.deepEqual(
    pageDownloadTarget({ url: 'https://cdn.example.com/a.mp4', streamType: 'direct' }),
    { url: 'https://cdn.example.com/a.mp4', kind: 'direct' },
  );
  assert.deepEqual(
    pageDownloadTarget({
      url: 'https://www.instagram.com/',
      pageUrl: 'https://www.instagram.com/',
      streamType: 'site',
      links: [['/reel/XYZ/']],
    }),
    { url: 'https://www.instagram.com/reel/XYZ/', kind: 'site' },
  );
  assert.deepEqual(
    pageDownloadTarget({ url: 'https://www.instagram.com/', pageUrl: 'https://www.instagram.com/', streamType: 'site', links: [] }),
    { errorCode: 'need_permalink' },
  );
  // On a post page the page itself is the answer, whatever the links say.
  assert.deepEqual(
    pageDownloadTarget({
      url: 'https://www.instagram.com/reel/MINE/',
      pageUrl: 'https://www.instagram.com/reel/MINE/',
      streamType: 'site',
      links: [['/reel/OTHER/']],
    }),
    { url: 'https://www.instagram.com/reel/MINE/', kind: 'site' },
  );
});

// ---------------------------------------------------------------------------
// Page images
// ---------------------------------------------------------------------------

test('srcset: the widest candidate wins, commas inside URLs included', () => {
  assert.equal(
    pickLargestSrcset('a.jpg 320w, b.jpg 1080w, c.jpg 640w', 'src.jpg'),
    'b.jpg',
  );
  assert.equal(pickLargestSrcset('a.jpg 1x, b.jpg 2x', 'src.jpg'), 'b.jpg');
  // Instagram's CDN URLs carry commas in their query strings.
  assert.equal(
    pickLargestSrcset(
      'https://cdn.example.com/p.jpg?stp=dst-jpg_e35,s640x640 640w,https://cdn.example.com/p.jpg?stp=dst-jpg_e35,s1080x1080 1080w',
      'src.jpg',
    ),
    'https://cdn.example.com/p.jpg?stp=dst-jpg_e35,s1080x1080',
  );
  assert.equal(pickLargestSrcset('', 'src.jpg'), 'src.jpg');
  assert.equal(pickLargestSrcset(undefined, 'src.jpg'), 'src.jpg');
});

const scan = (media) => ({ pageUrl: 'https://example.com/post/1', pageTitle: 'A post', media });

test('page images become entries, at full size, small ones skipped', () => {
  const items = itemsFromScan(
    scan([
      { tag: 'image', src: 'https://img.example.com/small.jpg', srcset: 'https://img.example.com/big.jpg 1600w', width: 1600, height: 900 },
      { tag: 'image', src: 'https://img.example.com/icon.png', width: 64, height: 64 },
      { tag: 'image', src: 'https://img.example.com/small.jpg', width: 800, height: 600 },
    ]),
    5,
    { captureImages: true, minImageEdge: 200 },
  );
  assert.equal(items.length, 2);
  assert.equal(items[0].url, 'https://img.example.com/big.jpg');
  assert.equal(items[0].thumbnail, 'https://img.example.com/small.jpg', 'the small one is the cheap preview');
  assert.equal(items[0].source, 'page');
  assert.equal(items[0].kind, 'image');
  assert.equal(items[0].tabId, 5);
});

test('page images respect the Detect images switch', () => {
  const items = itemsFromScan(
    scan([{ tag: 'image', src: 'https://img.example.com/a.jpg', width: 1000, height: 1000 }]),
    1,
    { captureImages: false, minImageEdge: 200 },
  );
  assert.deepEqual(items, []);
});

test('a video with a real source is an entry; a blob: one is not', () => {
  const items = itemsFromScan(
    scan([
      { tag: 'video', src: 'https://media.example.com/clip.mp4' },
      { tag: 'video', src: 'blob:https://example.com/1234' },
      { tag: 'audio', src: 'https://media.example.com/song.mp3' },
    ]),
    1,
    { captureImages: true, minImageEdge: 200 },
  );
  assert.deepEqual(items.map((i) => [i.kind, i.url]), [
    ['video', 'https://media.example.com/clip.mp4'],
    ['audio', 'https://media.example.com/song.mp3'],
  ]);
});

// ---------------------------------------------------------------------------
// The downloads list
// ---------------------------------------------------------------------------

const job = (over = {}) => ({
  id: 'j', url: 'https://example.com/a.mp4', filename: 'a.mp4', state: 'downloading',
  progress: 0, speed: 0, eta: 0, size: 0, downloaded: 0, engine: 'http', kind: 'direct', ...over,
});

test('each state offers the right buttons', () => {
  assert.deepEqual(jobActions(job({ state: 'downloading' })), ['cancel']);
  assert.deepEqual(jobActions(job({ state: 'queued' })), ['cancel']);
  assert.deepEqual(jobActions(job({ state: 'completed', path: 'D:\\a.mp4' })), ['reveal']);
  assert.deepEqual(jobActions(job({ state: 'interrupted' })), ['resume', 'discard']);
  assert.deepEqual(jobActions(job({ state: 'failed' })), ['retry']);
  assert.deepEqual(jobActions(job({ state: 'canceled' })), ['retry']);
});

test('an expired link offers the page, not a retry of the dead URL', () => {
  const expired = job({ state: 'failed', errorCode: 'link_expired', referrer: 'https://www.instagram.com/reel/X/' });
  assert.deepEqual(jobActions(expired), ['openPage']);
  assert.equal(errorKey(expired), 'errLinkExpired');
  assert.deepEqual(jobActions({ ...expired, referrer: undefined }), []);
  assert.equal(errorKey(job({ state: 'failed', error: 'disk full' })), undefined);
});

test('the resume note says what Resume will really do', () => {
  assert.equal(resumeNoteKey(job({ state: 'interrupted', resumeMode: 'continue' })), 'resumeContinue');
  assert.equal(resumeNoteKey(job({ state: 'interrupted', resumeMode: 'restart' })), 'resumeRestart');
  assert.equal(resumeNoteKey(job({ state: 'interrupted', resumeMode: 'try', engine: 'yt-dlp' })), 'resumeTry');
  // Unknown is treated as the pessimistic case.
  assert.equal(resumeNoteKey(job({ state: 'interrupted' })), 'resumeRestart');
  assert.equal(resumeNoteKey(job({ state: 'downloading', resumeMode: 'continue' })), undefined);
});

test('interrupted jobs sort first, then newest first', () => {
  const ordered = orderJobs([
    job({ id: 'old', state: 'completed', createdAt: 1 }),
    job({ id: 'new', state: 'downloading', createdAt: 3 }),
    job({ id: 'stuck', state: 'interrupted', createdAt: 2 }),
  ]);
  assert.deepEqual(ordered.map((j) => j.id), ['stuck', 'new', 'old']);
});

test('totals count what the stats row shows', () => {
  const sum = totals([
    job({ state: 'downloading', speed: 1000, connections: 8 }),
    job({ state: 'queued', speed: 0 }),
    job({ state: 'completed' }),
    job({ state: 'interrupted' }),
  ]);
  assert.deepEqual(sum, { active: 2, done: 1, interrupted: 1, speed: 1000, connections: 8 });
  assert.equal(sizeText(job({ downloaded: 1024 * 1024, size: 4 * 1024 * 1024 })), '1.0 MB / 4.0 MB');
  assert.equal(sizeText(job({ downloaded: 0, size: 0 })), '');
});

// ---------------------------------------------------------------------------
// Translations
// ---------------------------------------------------------------------------

const root = new URL('../', import.meta.url);
const read = (path) => readFileSync(new URL(path, root), 'utf8');
const catalogue = (lang) => JSON.parse(read(`_locales/${lang}/messages.json`));

test('English and Thai have exactly the same keys, none empty', () => {
  const en = catalogue('en');
  const th = catalogue('th');
  assert.deepEqual(Object.keys(th).sort(), Object.keys(en).sort());
  for (const [lang, table] of [['en', en], ['th', th]]) {
    for (const [key, entry] of Object.entries(table)) {
      assert.ok(entry.message?.trim(), `${lang}.${key} is empty`);
      // A stray backslash escape (\r, \t) in the JSON shows up as a control character.
      assert.ok(!/[\u0000-\u001f]/.test(entry.message), `${lang}.${key} has a control character`);
      // A placeholder dropped in translation shows the wrong value, or none.
      const holes = (s) => [...s.matchAll(/\$(\d)/g)].map((m) => m[1]).sort().join();
      assert.equal(holes(th[key].message), holes(en[key].message), `${key}: placeholders differ`);
    }
  }
});

test('every key the code and markup use exists', () => {
  const en = catalogue('en');
  const sources = [
    read('panel.html'),
    read('manifest.json'),
    ...readdirSync(new URL('src/', root)).filter((f) => f.endsWith('.ts')).map((f) => read(`src/${f}`)),
  ].join('\n');
  const used = new Set();
  const patterns = [
    /data-i18n(?:-title|-placeholder|-aria)?="([A-Za-z0-9_]+)"/g,
    /\bt\('([A-Za-z0-9_]+)'/g,
    /getMessage\('([A-Za-z0-9_]+)'/g,
    /(?:titleKey|labelKey|key): '([A-Za-z0-9_]+)'/g,
    /__MSG_([A-Za-z0-9_]+)__/g,
    /return '((?:resume|err|label)[A-Za-z0-9_]+)'/g,
  ];
  for (const re of patterns) for (const m of sources.matchAll(re)) used.add(m[1]);
  // Keys built at run time.
  for (const s of ['queued', 'probing', 'downloading', 'merging', 'completed', 'failed', 'canceled', 'interrupted']) used.add(`state_${s}`);
  for (const k of ['video', 'audio', 'image', 'stream', 'other']) used.add(`kind_${k}`);
  assert.ok(used.size > 100, `only found ${used.size} keys; the scan is broken`);
  const missing = [...used].filter((k) => !en[k]);
  assert.deepEqual(missing, []);
});

test('the language follows the browser unless chosen', () => {
  assert.equal(resolveLang('auto', 'th-TH'), 'th');
  assert.equal(resolveLang('auto', 'th'), 'th');
  assert.equal(resolveLang('auto', 'en-GB'), 'en');
  assert.equal(resolveLang('auto', 'de-DE'), 'en', 'unsupported falls back to English');
  assert.equal(resolveLang(undefined, 'th'), 'th');
  assert.equal(resolveLang('en', 'th-TH'), 'en');
  assert.equal(resolveLang('th', 'en-US'), 'th');
});

test('placeholders are filled like chrome.i18n does', () => {
  assert.equal(format('Part $1: $2 of $3', [2, '1 MB', '4 MB']), 'Part 2: 1 MB of 4 MB');
  assert.equal(format('engine $1', []), 'engine ');
  assert.equal(format('no holes', ['x']), 'no holes');
});
