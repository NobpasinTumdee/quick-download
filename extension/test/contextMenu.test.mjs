/**
 * Tests for the right-click integration: what each menu item means, and what
 * the user is told when there is no popup open to tell them.
 *
 * Run with: npm test
 */

import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

import {
  MENU_DOWNLOADS,
  MENU_IMAGE,
  MENU_ITEMS,
  MENU_LINK,
  MENU_MEDIA,
  MENU_PAGE,
  MENU_PARENT,
  errorText,
  handleContextClick,
  labelFor,
  resolveContextTarget,
} from '../dist/js/contextMenu.js';

const en = JSON.parse(readFileSync(new URL('../_locales/en/messages.json', import.meta.url), 'utf8'));
const t = (key, ...subs) => {
  let s = en[key]?.message ?? key;
  subs.forEach((v, i) => (s = s.replaceAll(`$${i + 1}`, String(v))));
  return s;
};

// ---------------------------------------------------------------------------
// The menu itself
// ---------------------------------------------------------------------------

const byId = (id) => MENU_ITEMS.find((item) => item.id === id);

test('the menu is one parent with the documented children', () => {
  const parent = byId(MENU_PARENT);
  assert.equal(parent.titleKey, 'appName');
  assert.equal(parent.parentId, undefined);

  const expected = [
    [MENU_LINK, 'menuLink', ['link']],
    [MENU_MEDIA, 'menuMedia', ['video', 'audio']],
    [MENU_IMAGE, 'menuImage', ['image']],
  ];
  for (const [id, key, contexts] of expected) {
    const item = byId(id);
    assert.equal(item.titleKey, key, id);
    assert.equal(item.parentId, MENU_PARENT, id);
    assert.deepEqual(item.contexts, contexts, id);
  }
  assert.ok(byId(MENU_PAGE).contexts.includes('page'));
  assert.deepEqual(byId(MENU_DOWNLOADS).contexts, ['action']);
});

test('every menu title exists in every language', () => {
  for (const lang of ['en', 'th']) {
    const table = JSON.parse(readFileSync(new URL(`../_locales/${lang}/messages.json`, import.meta.url), 'utf8'));
    for (const item of MENU_ITEMS) assert.ok(table[item.titleKey]?.message, `${lang}: ${item.titleKey}`);
  }
});

test('a parent only appears where a child could', () => {
  // Chrome hides a parent whose contexts do not cover the click, so a missing
  // context here means a whole menu item silently never shows up.
  const parent = byId(MENU_PARENT);
  for (const child of MENU_ITEMS.filter((i) => i.parentId === MENU_PARENT)) {
    for (const ctx of child.contexts) {
      assert.ok(parent.contexts.includes(ctx), `parent is missing the ${ctx} context`);
    }
  }
});

test('menu ids are unique', () => {
  const ids = MENU_ITEMS.map((i) => i.id);
  assert.equal(new Set(ids).size, ids.length, 'a duplicate id makes create() fail');
});

test('the menu is offered only on downloadable pages and targets', () => {
  assert.deepEqual(byId(MENU_PARENT).documentUrlPatterns, ['http://*/*', 'https://*/*']);
  // blob:/data: media cannot be fetched by a process outside the browser.
  for (const id of [MENU_LINK, MENU_MEDIA, MENU_IMAGE]) {
    assert.deepEqual(byId(id).targetUrlPatterns, ['http://*/*', 'https://*/*'], id);
  }
});

// ---------------------------------------------------------------------------
// What a click resolves to
// ---------------------------------------------------------------------------

test('each item takes its URL from its own context', () => {
  // A <video> inside an <a> offers both; the item clicked says which was meant.
  const info = {
    menuItemId: MENU_MEDIA,
    srcUrl: 'https://cdn.example.com/clip.mp4',
    linkUrl: 'https://example.com/watch/123',
    pageUrl: 'https://example.com/watch/123',
  };
  assert.equal(resolveContextTarget(info).url, 'https://cdn.example.com/clip.mp4');
  assert.equal(resolveContextTarget({ ...info, menuItemId: MENU_LINK }).url, 'https://example.com/watch/123');
});

test('a thumbnail linking to the file still resolves', () => {
  const target = resolveContextTarget({ menuItemId: MENU_IMAGE, linkUrl: 'https://example.com/full.jpg' });
  assert.equal(target.url, 'https://example.com/full.jpg');
});

test('the page item hands a watch page to the extractor', () => {
  const target = resolveContextTarget(
    { menuItemId: MENU_PAGE, pageUrl: 'https://www.youtube.com/watch?v=dQw4w9WgXcQ&list=RDx' },
    { url: 'https://www.youtube.com/watch?v=dQw4w9WgXcQ&list=RDx', title: 'Never Gonna Give You Up' },
  );
  assert.equal(target.kind, 'site', 'without this it goes to the chunk engine and fails');
  // The playlist parameter is stripped before the engine ever sees it.
  assert.equal(target.url, 'https://www.youtube.com/watch?v=dQw4w9WgXcQ');
  assert.equal(target.label, 'Never Gonna Give You Up');
});

test('in a feed, the page item resolves to the post around the click', () => {
  // v1 sent https://www.instagram.com/ to yt-dlp. The post's link is in the
  // card around the video: the nearest level that has one wins.
  const links = [
    [],
    ['/reel/C9xyz123/', '/reel/C9xyz123/?utm_source=ig', '/explore/tags/cat/'],
    ['/p/OTHERPOST/'],
  ];
  const target = resolveContextTarget(
    { menuItemId: MENU_PAGE, pageUrl: 'https://www.instagram.com/' },
    { url: 'https://www.instagram.com/', title: 'Instagram' },
    links,
  );
  assert.equal(target.url, 'https://www.instagram.com/reel/C9xyz123/');
  assert.equal(target.kind, 'site');
});

test('in a feed with no post link, the user is told instead of yt-dlp failing', () => {
  const target = resolveContextTarget(
    { menuItemId: MENU_PAGE, pageUrl: 'https://www.facebook.com/' },
    { url: 'https://www.facebook.com/' },
    [['/friends/', '/marketplace/']],
  );
  assert.deepEqual(target, { error: 'need_permalink' });
});

test('an unknown site still goes to the generic extractor', () => {
  const target = resolveContextTarget(
    { menuItemId: MENU_PAGE, pageUrl: 'https://news.example.com/story/1' },
    { url: 'https://news.example.com/story/1', title: 'Story' },
  );
  assert.equal(target.url, 'https://news.example.com/story/1');
  assert.equal(target.kind, 'site');
});

test('inside a frame, the frame is the page the user means', () => {
  // The whole point of right-clicking an embedded player.
  const target = resolveContextTarget({
    menuItemId: MENU_PAGE,
    pageUrl: 'https://blog.example.com/post/1',
    frameUrl: 'https://www.youtube.com/embed/dQw4w9WgXcQ',
  });
  assert.equal(target.url, 'https://www.youtube.com/embed/dQw4w9WgXcQ');
  assert.equal(target.kind, 'site');
});

test('a frame URL equal to the page is not treated as a frame', () => {
  const target = resolveContextTarget(
    { menuItemId: MENU_PAGE, pageUrl: 'https://example.com/a', frameUrl: 'https://example.com/a' },
    { url: 'https://example.com/a' },
  );
  assert.equal(target.url, 'https://example.com/a');
});

test('URLs the engine cannot fetch are refused', () => {
  for (const url of ['blob:https://example.com/8a7f', 'data:video/mp4;base64,AAAA', 'about:blank']) {
    assert.equal(resolveContextTarget({ menuItemId: MENU_MEDIA, srcUrl: url }), null, url);
  }
  assert.equal(resolveContextTarget({ menuItemId: MENU_LINK }), null, 'no link URL at all');
});

test('an unknown menu id resolves to nothing', () => {
  assert.equal(resolveContextTarget({ menuItemId: 'something-else', srcUrl: 'https://x/a.mp4' }), null);
});

test('labelFor names the file, not the URL', () => {
  assert.equal(labelFor('https://cdn.example.com/media/My%20Clip.mp4'), 'My Clip.mp4');
  assert.equal(labelFor('https://example.com/'), 'example.com');
});

// ---------------------------------------------------------------------------
// Feedback
// ---------------------------------------------------------------------------

/** Records the notifications a click produced, in order. */
function stubChrome() {
  const created = [];
  const cleared = [];
  globalThis.chrome = {
    runtime: { getURL: (p) => `chrome-extension://test/${p}` },
    notifications: {
      create: (id, opts) => created.push({ id, ...opts }),
      clear: (id) => cleared.push(id),
    },
  };
  return { created, cleared };
}

const deps = (over = {}) => ({
  startDownload: async () => ({ ok: true }),
  openDownloadsPage: async () => {},
  linksAt: async () => undefined,
  notificationsEnabled: async () => true,
  t,
  ...over,
});

test('a queued download tells the user immediately', async () => {
  const { created } = stubChrome();
  const calls = [];

  await handleContextClick(
    { menuItemId: MENU_MEDIA, srcUrl: 'https://cdn.example.com/Great%20Clip.mp4' },
    { url: 'https://example.com/watch', title: 'Watch' },
    deps({
      startDownload: async (url, opts) => {
        // The notification must already be up: starting the host can take a
        // moment.
        assert.equal(created.length, 1, 'feedback waited for the engine');
        calls.push([url, opts]);
        return { ok: true };
      },
    }),
  );

  assert.deepEqual(calls, [[
    'https://cdn.example.com/Great%20Clip.mp4',
    { pageUrl: 'https://example.com/watch', kind: undefined, title: 'Watch', tabId: undefined },
  ]]);
  assert.equal(created[0].title, 'Download queued');
  assert.equal(created[0].message, 'Great Clip.mp4');
});

test('the page item asks the clicked frame for the links around the click', async () => {
  stubChrome();
  const asked = [];
  const started = [];
  await handleContextClick(
    { menuItemId: MENU_PAGE, pageUrl: 'https://x.com/home', frameId: 0 },
    { id: 7, url: 'https://x.com/home', title: 'Home / X' },
    deps({
      linksAt: async (tabId, frameId) => {
        asked.push([tabId, frameId]);
        return [['/someone/status/1790000000000000000', '/someone']];
      },
      startDownload: async (url, opts) => {
        started.push([url, opts.kind]);
        return { ok: true };
      },
    }),
  );
  assert.deepEqual(asked, [[7, 0]]);
  assert.deepEqual(started, [['https://x.com/someone/status/1790000000000000000', 'site']]);
});

test('a feed with no post link explains itself, even with notifications off', async () => {
  const { created } = stubChrome();
  let started = 0;
  await handleContextClick(
    { menuItemId: MENU_PAGE, pageUrl: 'https://www.instagram.com/' },
    { id: 1, url: 'https://www.instagram.com/' },
    deps({
      notificationsEnabled: async () => false,
      startDownload: async () => { started += 1; return { ok: true }; },
    }),
  );
  assert.equal(started, 0);
  assert.equal(created.length, 1);
  assert.match(created[0].message, /feed/i);
});

test('a missing engine says so, in place', async () => {
  const { created } = stubChrome();
  await handleContextClick(
    { menuItemId: MENU_LINK, linkUrl: 'https://example.com/a.mp4' },
    undefined,
    deps({
      startDownload: async () => ({
        ok: false,
        errorCode: 'host_missing',
        error: 'Specified native messaging host not found.',
      }),
    }),
  );

  assert.equal(created.length, 2, 'the queued card must be corrected');
  // Same id: the second replaces the first rather than stacking on top of it.
  assert.equal(created[1].id, created[0].id);
  assert.match(created[1].title, /could not start/i);
  assert.match(created[1].message, /register-v2\.ps1/);
});

test('notifications can be turned off without breaking the download', async () => {
  const { created } = stubChrome();
  let started = 0;
  await handleContextClick(
    { menuItemId: MENU_LINK, linkUrl: 'https://example.com/a.mp4' },
    undefined,
    deps({
      notificationsEnabled: async () => false,
      startDownload: async () => {
        started += 1;
        return { ok: false, error: 'nope' };
      },
    }),
  );
  assert.equal(started, 1);
  assert.equal(created.length, 0);
});

test('the downloads item opens the page and enqueues nothing', async () => {
  stubChrome();
  let started = 0;
  let opened = 0;
  await handleContextClick({ menuItemId: MENU_DOWNLOADS }, undefined, deps({
    startDownload: async () => { started += 1; return { ok: true }; },
    openDownloadsPage: async () => { opened += 1; },
  }));
  assert.equal(opened, 1);
  assert.equal(started, 0);
});

test('a click with no usable URL is dropped quietly', async () => {
  const { created } = stubChrome();
  let started = 0;
  await handleContextClick({ menuItemId: MENU_MEDIA, srcUrl: 'blob:https://x/1' }, undefined,
    deps({ startDownload: async () => { started += 1; return { ok: true }; } }));
  assert.equal(started, 0);
  assert.equal(created.length, 0, 'nothing was queued, so nothing to announce');
});

test('errorText turns error codes into instructions', () => {
  assert.match(errorText({ errorCode: 'host_missing' }, t), /register-v2\.ps1/);
  assert.match(errorText({ errorCode: 'host_busy' }, t), /few seconds/);
  assert.equal(errorText({ errorCode: 'link_expired', error: 'HTTP 403' }, t), en.errLinkExpired.message);
  // A real engine error is worth showing verbatim.
  assert.equal(errorText({ error: 'yt-dlp is required for site downloads' }, t), 'yt-dlp is required for site downloads');
});
