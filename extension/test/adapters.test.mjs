// Site adapters: data files, extraction from fixtures, the CDN allowlist,
// DRM, which media a click means, the debug capture's privacy, and the page
// hook running in a simulated page.
//
// The fixtures are SYNTHETIC ([Unverified]): they follow the public
// descriptions of each site's JSON, not recorded traffic. When a site
// changes, record a capture (Settings > Site adapters > debug), fix the field
// names in adapters/<site>.json, and update the fixture to match.

import { test } from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import vm from 'node:vm';
import { fileURLToPath } from 'node:url';

import { cdnUrl, extractMedia, mediaForPost, adapterFilename, parseJsonish } from '../dist/js/adapters/extract.js';
import { parseMpd, hasDrm } from '../dist/js/adapters/mpd.js';
import { shapeOf, maskSource, appendCapture, CAPTURE_MAX_ENTRIES } from '../dist/js/adapters/capture.js';
import { ADAPTER_RULES } from '../dist/js/adapters/rules.generated.js';
import { itemsFor, pickForPage, mergeMedia, MAX_MEDIA_PER_TAB } from '../dist/js/adapters/registry.js';

const here = path.dirname(fileURLToPath(import.meta.url));
const root = path.resolve(here, '..');
const fixture = (name) => fs.readFileSync(path.join(here, 'fixtures', 'adapters', name), 'utf8');
const rules = (site) => ADAPTER_RULES.find((r) => r.site === site);

// --------------------------------------------------------------- data files

test('every data file is complete, and unverified ones say so', () => {
  const files = fs.readdirSync(path.join(root, 'adapters')).filter((f) => f.endsWith('.json'));
  assert.deepEqual(files.sort(), ['facebook.json', 'instagram.json', 'tiktok.json', 'x.json']);
  for (const r of ADAPTER_RULES) {
    for (const k of ['site', 'label', 'status', 'hosts', 'cdnHosts', 'hook', 'permalinkKeys', 'permalinks', 'fields']) {
      assert.ok(r[k] !== undefined, `${r.site}: missing ${k}`);
    }
    if (!r.verified) assert.match(r.status, /^\[Unverified\]/, `${r.site}: unverified data must be marked`);
    for (const re of [...r.permalinkKeys, ...r.hook.requestPatterns, ...r.hook.denyRequestPatterns, ...r.hook.denyPagePaths]) {
      assert.doesNotThrow(() => new RegExp(re), `${r.site}: bad regex ${re}`);
    }
    assert.ok(r.cdnHosts.length > 0);
    assert.ok(r.hook.markers.length > 0);
  }
});

test('the manifest injects the hook in MAIN world on adapter hosts only', () => {
  const m = JSON.parse(fs.readFileSync(path.join(root, 'manifest.json'), 'utf8'));
  const hook = m.content_scripts.find((c) => c.js.includes('js/hook.js'));
  assert.equal(hook.world, 'MAIN');
  assert.equal(hook.run_at, 'document_start');
  const hosts = ADAPTER_RULES.flatMap((r) => r.hosts);
  assert.deepEqual(
    hook.matches.map((u) => u.replace('https://*.', '').replace('/*', '')).sort(),
    [...hosts].sort(),
  );
  const bridge = m.content_scripts.find((c) => c.js.includes('js/bridge.js'));
  assert.deepEqual(bridge.matches, hook.matches);
  assert.equal(bridge.world, undefined, 'the bridge runs in the isolated world');
});

test('dist has no sources, maps or node_modules', () => {
  const walk = (d) => fs.readdirSync(d, { withFileTypes: true }).flatMap((e) => (e.isDirectory() ? walk(path.join(d, e.name)) : [path.join(d, e.name)]));
  const files = walk(path.join(root, 'dist')).map((f) => path.relative(path.join(root, 'dist'), f).replace(/\\/g, '/'));
  assert.ok(files.includes('manifest.json') && files.includes('js/background.js') && files.includes('js/hook.js'));
  for (const f of files) {
    assert.ok(!f.endsWith('.ts') && !f.endsWith('.map') && !f.startsWith('node_modules') && !f.startsWith('test'), f);
  }
});

// --------------------------------------------------------------- Instagram

test('instagram reel: best progressive file, separate tracks when better, CDN only', () => {
  const [m, ...rest] = extractMedia(rules('instagram'), fixture('instagram_post.json'));
  assert.equal(rest.length, 0);
  assert.equal(m.kind, 'video');
  assert.equal(m.postUrl, 'https://www.instagram.com/reel/C0dEReel01/');
  assert.ok(m.keys.includes('C0dEReel01'));
  assert.equal(m.owner, 'test.creator');
  assert.equal(m.duration, 12.5);
  assert.match(m.url, /reel_720\.mp4/, 'the evil.example.com 4000px variant is ignored');
  assert.deepEqual(m.tracks, {
    video: 'https://scontent-bkk1-1.cdninstagram.com/o1/v/t2/dash_1080.mp4?oe=AAAA&oh=00_d',
    audio: 'https://scontent-bkk1-1.cdninstagram.com/o1/v/t2/audio_128.mp4?oe=AAAA&oh=00_f',
  });
  assert.equal(m.height, 1920);
  assert.match(m.thumbnail, /cover_1080/);
  assert.equal(m.drm, undefined);
});

test('instagram carousel: every child, in order, photos and videos', () => {
  const media = extractMedia(rules('instagram'), fixture('instagram_carousel.json'));
  assert.deepEqual(media.map((m) => [m.index, m.kind]), [[0, 'image'], [1, 'video'], [2, 'image']]);
  assert.match(media[0].url, /p1_1440\.jpg/, 'largest candidate');
  assert.ok(media.every((m) => m.postUrl === 'https://www.instagram.com/p/CaRouSel02/'));
  assert.equal(adapterFilename(media[2], 3), 'instagram_test.photographer_CaRouSel02_3.webp');
  const picked = mediaForPost(rules('instagram'), media, 'https://www.instagram.com/p/CaRouSel02/?img_index=2');
  assert.equal(picked.length, 3);
});

test('instagram story: items keyed by media id; highlights matched by duration', () => {
  const r = rules('instagram');
  const media = extractMedia(r, fixture('instagram_story.json'));
  assert.equal(media.length, 3);
  assert.equal(media[1].postUrl, 'https://www.instagram.com/stories/story.person/3400000000000000002/');
  const byUrl = mediaForPost(r, media, 'https://www.instagram.com/stories/story.person/3400000000000000002/');
  assert.deepEqual(byUrl.map((m) => m.mediaId), ['3400000000000000002']);
  // A highlight URL names the highlight, not the item: the visible video's length decides.
  const hl = mediaForPost(r, media, 'https://www.instagram.com/stories/highlights/17900000000000000/', { duration: 4.1 });
  assert.deepEqual(hl.map((m) => m.mediaId), ['3400000000000000003']);
  assert.deepEqual(mediaForPost(r, media, 'https://www.instagram.com/stories/highlights/1/', { duration: 30 }), []);
});

// --------------------------------------------------------------- Facebook

test('facebook reel: streamed GraphQL parts merged; HD, tracks and permalink; foreign hosts rejected', () => {
  const media = extractMedia(rules('facebook'), fixture('facebook_reel.txt'));
  assert.equal(media.length, 1, 'the attacker.example.net video is not on the CDN allowlist');
  const [m] = media;
  assert.equal(m.mediaId, '1000000000000001');
  assert.equal(m.postUrl, 'https://www.facebook.com/reel/1000000000000001/');
  assert.equal(m.duration, 15.4);
  assert.match(m.url, /hd\.mp4/);
  assert.deepEqual(m.tracks, {
    video: 'https://video-bkk1-1.xx.fbcdn.net/o1/v/t2/v1080.mp4?oe=A&oh=1',
    audio: 'https://video-bkk1-1.xx.fbcdn.net/o1/v/t2/a96.mp4?oe=A&oh=3',
  });
  assert.equal(pickForPage(media, rules('facebook'), 'https://www.facebook.com/reel/1000000000000001').length, 1);
});

test('facebook: guarded JSON, photos, and DRM-protected video flagged', () => {
  const media = extractMedia(rules('facebook'), fixture('facebook_photo_drm.txt'));
  const photo = media.find((m) => m.kind === 'image');
  const video = media.find((m) => m.kind === 'video');
  assert.equal(photo.postUrl, 'https://www.facebook.com/photo/?fbid=2000000000000001');
  assert.equal(photo.width, 2048);
  assert.equal(video.drm, true);
});

// --------------------------------------------------------------- X / TikTok

test('x: highest-bitrate MP4 on video.twimg.com, original photos', () => {
  const media = extractMedia(rules('x'), fixture('x_tweet.json'));
  assert.equal(media.length, 2);
  const v = media.find((m) => m.kind === 'video');
  assert.match(v.url, /1280x720\/b\.mp4$/);
  assert.equal(v.duration, 21);
  assert.equal(v.postUrl, 'https://x.com/test_account/status/1800000000000000001');
  const p = media.find((m) => m.kind === 'image');
  assert.equal(p.url, 'https://pbs.twimg.com/media/AbCdEf.jpg?name=orig');
  assert.equal(mediaForPost(rules('x'), media, 'https://twitter.com/test_account/status/1800000000000000001').length, 2);
});

test('tiktok: best bitrate without watermark, from embedded JSON', () => {
  const [m] = extractMedia(rules('tiktok'), fixture('tiktok_embedded.json'));
  assert.equal(m.url, 'https://v19-webapp-prime.tiktokcdn-us.com/video/tos/1080.mp4');
  assert.equal(m.postUrl, 'https://www.tiktok.com/@tt.user/video/7400000000000000001');
  assert.ok(!/watermark/.test(m.url));
  assert.equal(adapterFilename(m, 1), 'tiktok_tt.user_7400000000000000001.mp4');
});

// --------------------------------------------------------------- shared parts

test('cdnUrl accepts https on the allowlist only', () => {
  const r = rules('instagram');
  assert.ok(cdnUrl(r, 'https://scontent.cdninstagram.com/x.jpg'));
  assert.ok(cdnUrl(r, 'https://video.xx.fbcdn.net/x.mp4'));
  assert.equal(cdnUrl(r, 'http://scontent.cdninstagram.com/x.jpg'), undefined);
  assert.equal(cdnUrl(r, 'https://cdninstagram.com.evil.example/x.jpg'), undefined);
  assert.equal(cdnUrl(r, 'https://evilcdninstagram.com/x.jpg'), undefined);
  assert.equal(cdnUrl(r, 'javascript:alert(1)'), undefined);
  assert.equal(cdnUrl(r, 42), undefined);
});

test('parseJsonish: guarded, single and line-delimited documents; garbage gives nothing', () => {
  assert.equal(parseJsonish('for (;;);{"a":1}').length, 1);
  assert.equal(parseJsonish('{"a":1}\n{"b":2}\nnot json').length, 2);
  assert.deepEqual(parseJsonish('<html>'), []);
  assert.deepEqual(extractMedia(rules('facebook'), '<html>nope'), []);
});

test('DRM detection: Widevine/PlayReady/FairPlay yes, AES-128 HLS no', () => {
  assert.equal(hasDrm('#EXTM3U\n#EXT-X-KEY:METHOD=AES-128,URI="k"\n'), false);
  assert.equal(hasDrm('#EXTM3U\n#EXT-X-KEY:METHOD=SAMPLE-AES,URI="skd://x",KEYFORMAT="com.apple.streamingkeydelivery"\n'), true);
  assert.equal(hasDrm('<ContentProtection schemeIdUri="urn:uuid:9A04F079-9840-4286-AB92-E65BE0885F95"/>'), true);
  assert.equal(parseMpd('<MPD><ContentProtection schemeIdUri="urn:mpeg:dash:mp4protection:2011"/></MPD>').drm, true);
});

test('pickForPage: the clicked video of a carousel by its length', () => {
  const r = rules('instagram');
  const media = extractMedia(r, fixture('instagram_carousel.json'));
  const picked = pickForPage(media, r, 'https://www.instagram.com/p/CaRouSel02/', 7.2);
  assert.deepEqual(picked.map((m) => m.index), [1]);
  assert.deepEqual(pickForPage(media, r, 'https://www.instagram.com/p/Unknown99/', 7.2), []);
});

test('itemsFor: a post page lists that post; a feed lists recent finds; pair items', () => {
  const r = rules('instagram');
  const known = [
    ...extractMedia(r, fixture('instagram_carousel.json')),
    ...extractMedia(r, fixture('instagram_post.json')),
  ];
  const post = itemsFor(known, 'https://www.instagram.com/reel/C0dEReel01/', 7, 'Reel');
  assert.equal(post.length, 1);
  assert.equal(post[0].streamType, 'pair');
  assert.match(post[0].audioUrl, /audio_128/);
  assert.equal(post[0].fallbackUrl, 'https://www.instagram.com/reel/C0dEReel01/');
  assert.equal(post[0].source, 'adapter');
  assert.equal(post[0].filename, 'instagram_test.creator_C0dEReel01.mp4');
  const feed = itemsFor(known, 'https://www.instagram.com/', 7, 'Feed');
  assert.equal(feed.length, 4);
  assert.equal(itemsFor(known, 'https://example.com/', 7, '').length, 0);
});

test('mergeMedia keeps separate tracks over a later progressive-only copy, and caps the list', () => {
  const a = { site: 'instagram', mediaId: '1', keys: ['1'], index: 0, kind: 'video', postUrl: 'p', tracks: { video: 'v', audio: 'a' }, height: 1080 };
  const b = { ...a, tracks: undefined, url: 'u', height: 720 };
  assert.deepEqual(mergeMedia([a], [b])[0].tracks, { video: 'v', audio: 'a' });
  const many = Array.from({ length: MAX_MEDIA_PER_TAB + 10 }, (_, i) => ({ ...b, mediaId: String(i) }));
  assert.equal(mergeMedia([], many).length, MAX_MEDIA_PER_TAB);
});

// --------------------------------------------------------------- debug capture

test('capture keeps structure only: no values, no URLs paths, no ids', () => {
  const docs = parseJsonish(fixture('instagram_post.json'));
  const shape = JSON.stringify(shapeOf(docs[0]));
  assert.ok(shape.includes('"video_versions"') && shape.includes('"candidates"'));
  for (const secret of ['test.creator', 'made-up caption', 'C0dEReel01', '3300000000000000001', 'oh=00_', 'reel_720.mp4']) {
    assert.ok(!shape.includes(secret), `capture leaked ${secret}`);
  }
  assert.ok(shape.includes('url(scontent-bkk1-1.cdninstagram.com)'));
  assert.ok(shape.includes('"product_type":"=clips"'), 'type names are kept');
  assert.ok(shape.includes('xml('), 'embedded manifests are reduced to their length');
  assert.deepEqual(shapeOf({ 123456789: { a: 1 } }), { '<id>': { a: 'num' } });
});

test('capture source masks ids and usernames; the store is bounded', () => {
  assert.equal(maskSource('/api/v1/feed/reels_media/123456/'), '/api/v1/feed/reels_media/<n>/');
  // No user name survives: not as a profile page, not in an API path, not in a query.
  assert.equal(maskSource('embedded:/story.person/reel/abc'), 'embedded:/reel/…');
  assert.equal(maskSource('embedded:/john_smith/'), 'embedded:/<page>/…');
  assert.equal(maskSource('embedded:/reel/abc?igsh=x'), 'embedded:/reel/…');
  assert.equal(maskSource('/api/v1/feed/user/john_smith/username/'), '/api/v1/feed/user/<name>/username/');
  assert.equal(maskSource('/api/v1/users/web_profile_info/?username=john_smith'), '/api/v1/users/<name>/');
  assert.equal(maskSource('/john.smith/videos/'), '/<name>/videos/');
  assert.equal(maskSource('/api/graphql/'), '/api/graphql/');
  // Keys that are user names, addresses or text are not field names.
  assert.deepEqual(shapeOf({ 'john.smith': 1, 'a@b.example': 2, 'ชื่อ': 3, video_versions: [] }), { '<key>': 'num', video_versions: ['empty'] });
  let list = [];
  for (let i = 0; i < CAPTURE_MAX_ENTRIES + 5; i++) list = appendCapture(list, { site: 'x', source: '', at: '', found: 0, shape: 'str' });
  assert.equal(list.length, CAPTURE_MAX_ENTRIES);
});

// --------------------------------------------------------------- the page hook

/** Runs dist/js/hook.js in a fake page and reports what it forwarded. */
async function runHook(pageUrl, requests) {
  const posted = [];
  const page = new URL(pageUrl);
  class FakeXHR {
    open(method, url) { this.url = url; }
    send() {}
    addEventListener() {}
  }
  const sandbox = {
    location: { hostname: page.hostname, pathname: page.pathname, href: page.href, origin: page.origin },
    XMLHttpRequest: FakeXHR,
    URL,
    URLSearchParams,
    console,
  };
  sandbox.window = sandbox;
  sandbox.window.postMessage = (msg) => posted.push(msg);
  sandbox.fetch = async (url) => new Response(requests[String(url)] ?? '', { status: 200 });
  vm.createContext(sandbox);
  vm.runInContext(fs.readFileSync(path.join(root, 'dist', 'js', 'hook.js'), 'utf8'), sandbox);
  for (const url of Object.keys(requests)) await sandbox.window.fetch(url);
  await new Promise((r) => setTimeout(r, 20));
  return posted;
}

test('hook forwards matching media responses, tagged, from the page itself', async () => {
  const body = fixture('instagram_story.json');
  const posted = await runHook('https://www.instagram.com/stories/story.person/1/', {
    'https://www.instagram.com/api/v1/feed/reels_media/?reel_ids=111': body,
  });
  assert.equal(posted.length, 1);
  assert.equal(posted[0].__qd_adapter_v1, 'body');
  assert.equal(posted[0].site, 'instagram');
  assert.equal(posted[0].path, '/api/v1/feed/reels_media/');
});

test('hook never forwards DMs, settings, other paths or bodies without media', async () => {
  const media = fixture('instagram_story.json');
  assert.equal((await runHook('https://www.instagram.com/direct/inbox/', {
    'https://www.instagram.com/api/v1/feed/reels_media/?a=1': media,
  })).length, 0, 'nothing at all while a DM page is open');
  assert.equal((await runHook('https://www.instagram.com/', {
    'https://www.instagram.com/api/v1/direct_v2/inbox/': media,
    'https://www.instagram.com/api/v1/accounts/edit/': media,
    'https://www.instagram.com/api/v1/feed/timeline/': '{"no":"media here"}',
    'https://other.example/api/v1/feed/x': media,
  })).length, 0);
  const fbMedia = fixture('facebook_reel.txt');
  assert.equal((await runHook('https://www.facebook.com/', {
    'https://www.facebook.com/api/graphql/?fb_api_req_friendly_name=MessengerThreadQuery': fbMedia,
  })).length, 0, 'a Messenger operation is denied by name');
  assert.equal((await runHook('https://www.facebook.com/', {
    'https://www.facebook.com/api/graphql/?fb_api_req_friendly_name=CometVideoRootQuery': fbMedia,
  })).length, 1);
  assert.equal((await runHook('https://x.com/messages/123', {
    'https://x.com/i/api/graphql/abc/TweetDetail': fixture('x_tweet.json'),
  })).length, 0);
});

test('hook does nothing on hosts without an adapter', async () => {
  assert.equal((await runHook('https://www.youtube.com/watch?v=x', {
    'https://www.youtube.com/api/v1/feed/x': fixture('instagram_story.json'),
  })).length, 0);
});
