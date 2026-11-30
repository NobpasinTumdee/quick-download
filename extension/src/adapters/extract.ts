/**
 * Site adapters: turn a JSON response (or a page's embedded JSON) into the
 * media of the posts in it.
 *
 * Field names and URL templates come from adapters/<site>.json, so a renamed
 * field is a data fix, not a code change. The logic here is the part that
 * stays stable: walk the JSON, recognise a media object by the fields it
 * carries, pick the best rendition, and accept only URLs on the site's CDN.
 *
 * Nothing here keeps the response: the caller passes the text, gets the media
 * back, and drops the text.
 */

import { parseMpd } from './mpd.js';
import type { AdapterMedia, SiteRules } from './types.js';

type Obj = Record<string, unknown>;

const isObj = (v: unknown): v is Obj => typeof v === 'object' && v !== null && !Array.isArray(v);
const str = (v: unknown): string | undefined => (typeof v === 'string' && v ? v : undefined);
const num = (v: unknown): number | undefined => {
  const n = typeof v === 'string' ? Number(v) : v;
  return typeof n === 'number' && Number.isFinite(n) && n > 0 ? n : undefined;
};
const list = (v: unknown): unknown[] => (Array.isArray(v) ? v : []);
const oneOf = (csv: string | undefined, value: unknown): boolean =>
  typeof value === 'string' && (csv ?? '').split(',').map((s) => s.trim()).includes(value);

/** Fills {name} placeholders; returns '' when a value is missing. */
export function fillTemplate(template: string | undefined, values: Record<string, string | undefined>): string {
  if (!template) return '';
  let missing = false;
  const out = template.replace(/\{(\w+)\}/g, (_, k: string) => {
    const v = values[k];
    if (!v) missing = true;
    return encodeURIComponent(v ?? '');
  });
  return missing ? '' : out;
}

export function hostMatches(host: string, suffixes: readonly string[]): boolean {
  const h = host.toLowerCase();
  return suffixes.some((s) => h === s || h.endsWith(`.${s}`));
}

/** An https URL on one of the site's CDN hosts, or undefined. */
export function cdnUrl(rules: SiteRules, raw: unknown): string | undefined {
  const s = str(raw);
  if (!s) return undefined;
  try {
    const u = new URL(s.replace(/\\\//g, '/'));
    if (u.protocol !== 'https:') return undefined;
    return hostMatches(u.hostname, rules.cdnHosts) ? u.href : undefined;
  } catch {
    return undefined;
  }
}

/**
 * Parses what these sites send: plain JSON, JSON behind Facebook's
 * "for (;;);" guard, or several JSON documents one per line (streamed GraphQL).
 */
export function parseJsonish(text: string): unknown[] {
  const body = text.replace(/^\s*for\s*\(;;\);/, '').trim();
  if (!body) return [];
  try {
    return [JSON.parse(body)];
  } catch {
    /* several documents */
  }
  const out: unknown[] = [];
  for (const line of body.split(/\r?\n/)) {
    const l = line.trim();
    if (!l || (l[0] !== '{' && l[0] !== '[')) continue;
    try {
      out.push(JSON.parse(l));
    } catch {
      /* not JSON */
    }
  }
  return out;
}

/** Every object in a JSON tree, breadth-first, with sane limits. */
function* objects(root: unknown, maxNodes = 300_000): Generator<Obj> {
  const queue: unknown[] = [root];
  let seen = 0;
  while (queue.length && seen < maxNodes) {
    const v = queue.shift();
    seen++;
    if (Array.isArray(v)) {
      for (const x of v) if (typeof x === 'object' && x !== null) queue.push(x);
    } else if (isObj(v)) {
      yield v;
      for (const x of Object.values(v)) if (typeof x === 'object' && x !== null) queue.push(x);
    }
  }
}

/** The post/media key a post URL carries, by the site's permalinkKeys. */
export function keyFromUrl(rules: SiteRules, url: string): string | undefined {
  for (const re of rules.permalinkKeys) {
    const m = new RegExp(re).exec(url);
    if (m?.[1]) return m[1];
  }
  return undefined;
}

// ---------------------------------------------------------------------------
// Instagram
// ---------------------------------------------------------------------------

function instagram(rules: SiteRules, root: unknown): AdapterMedia[] {
  const F = rules.fields;
  const out: AdapterMedia[] = [];
  const done = new WeakSet<Obj>();
  // Story items carry no user of their own: the reel around them does.
  const ownerOf = new WeakMap<Obj, string>();

  const bestCandidate = (o: Obj): { url?: string; width?: number; height?: number } => {
    let best: { url?: string; width?: number; height?: number } = {};
    let area = -1;
    const iv = o[F.imageVersions];
    for (const c of list(isObj(iv) ? iv[F.candidates] : undefined)) {
      if (!isObj(c)) continue;
      const url = cdnUrl(rules, c[F.url]);
      const a = (num(c[F.width]) ?? 0) * (num(c[F.height]) ?? 0);
      if (url && a > area) {
        best = { url, width: num(c[F.width]), height: num(c[F.height]) };
        area = a;
      }
    }
    return best;
  };

  const media = (o: Obj, index: number, parent: Obj): AdapterMedia | null => {
    const pk = String(o[F.pk] ?? '').split('_')[0];
    const parentPk = String(parent[F.pk] ?? '').split('_')[0];
    const code = str(parent[F.code]) ?? str(o[F.code]);
    const user = isObj(parent[F.user]) ? (parent[F.user] as Obj) : isObj(o[F.user]) ? (o[F.user] as Obj) : {};
    const username = str(user[F.username]) ?? ownerOf.get(parent) ?? ownerOf.get(o);
    const product = str(parent[F.productType]) ?? str(o[F.productType]);
    const story = oneOf(F.storyProductTypes, product) || o[F.storyHint] !== undefined || parent[F.storyHint] !== undefined;
    const postUrl = story
      ? fillTemplate(rules.permalinks.story, { username, pk: pk || parentPk })
      : fillTemplate(oneOf(F.reelProductTypes, product) ? rules.permalinks.reel : rules.permalinks.post, { code });
    if (!postUrl) return null;

    const thumb = bestCandidate(o);
    const keys = [code, pk, parentPk].filter((k): k is string => !!k);
    const base = {
      site: rules.site,
      keys: [...new Set(keys)],
      mediaId: pk || parentPk || code || postUrl,
      index,
      postUrl,
      owner: username,
      thumbnail: thumb.url,
    };

    const versions = list(o[F.videoVersions]).filter(isObj);
    if (versions.length) {
      let best: Obj | undefined;
      for (const v of versions) {
        const area = (num(v[F.width]) ?? 0) * (num(v[F.height]) ?? 0);
        if (cdnUrl(rules, v[F.url]) && (!best || area > (num(best[F.width]) ?? 0) * (num(best[F.height]) ?? 0))) best = v;
      }
      const progressive = best ? cdnUrl(rules, best[F.url]) : undefined;
      const item: AdapterMedia = {
        ...base,
        kind: 'video',
        url: progressive,
        width: best ? num(best[F.width]) : undefined,
        height: best ? num(best[F.height]) : undefined,
        duration: num(o[F.duration]),
      };
      const mpdText = str(o[F.dashManifest]);
      if (mpdText) {
        const mpd = parseMpd(mpdText);
        if (mpd.drm) item.drm = true;
        const v = mpd.video && cdnUrl(rules, mpd.video.url);
        const a = mpd.audio && cdnUrl(rules, mpd.audio.url);
        // Separate tracks only when they beat the progressive file.
        if (v && a && (!progressive || (mpd.video?.height ?? 0) > (item.height ?? 0))) {
          item.tracks = { video: v, audio: a };
          item.width = mpd.video?.width ?? item.width;
          item.height = mpd.video?.height ?? item.height;
        }
      }
      return item.url || item.tracks ? item : null;
    }
    if (thumb.url) return { ...base, kind: 'image', url: thumb.url, width: thumb.width, height: thumb.height };
    return null;
  };

  for (const o of objects(root)) {
    // Breadth-first, so a reel is seen before its items.
    const reelUser = isObj(o[F.user]) ? str((o[F.user] as Obj)[F.username]) : undefined;
    if (reelUser) {
      for (const v of Object.values(o)) for (const item of list(v)) if (isObj(item)) ownerOf.set(item, reelUser);
    }
    if (done.has(o)) continue;
    const children = list(o[F.carousel]).filter(isObj);
    if (children.length && (o[F.code] !== undefined || o[F.pk] !== undefined)) {
      children.forEach((c, i) => {
        done.add(c);
        const m = media(c, i, o);
        if (m) out.push(m);
      });
      done.add(o);
      continue;
    }
    const hasVideo = Array.isArray(o[F.videoVersions]) && list(o[F.videoVersions]).length > 0;
    const iv = o[F.imageVersions];
    const hasImage = isObj(iv) && Array.isArray(iv[F.candidates]);
    if ((hasVideo || hasImage) && (o[F.pk] !== undefined || o[F.code] !== undefined)) {
      done.add(o);
      const m = media(o, 0, o);
      if (m) out.push(m);
    }
  }
  return out;
}

// ---------------------------------------------------------------------------
// Facebook
// ---------------------------------------------------------------------------

function facebook(rules: SiteRules, root: unknown): AdapterMedia[] {
  const F = rules.fields;
  const byId = new Map<string, AdapterMedia>();
  const score = (m: AdapterMedia): number => (m.tracks ? 2e9 : 0) + (m.height ?? 0) * 1e4 + (m.url ? 1 : 0);

  const put = (m: AdapterMedia): void => {
    const prev = byId.get(m.mediaId);
    if (!prev) {
      byId.set(m.mediaId, m);
      return;
    }
    // The same video appears many times with partial fields: merge.
    const better = score(m) > score(prev) ? m : prev;
    byId.set(m.mediaId, {
      ...prev,
      ...better,
      url: better.url ?? prev.url ?? m.url,
      thumbnail: prev.thumbnail ?? m.thumbnail,
      duration: prev.duration ?? m.duration,
      drm: prev.drm || m.drm,
      postUrl: preferPermalink(prev.postUrl, m.postUrl),
    });
  };

  for (const o of objects(root)) {
    const type = o[F.typename];
    const id = str(o[F.id]) ?? (typeof o[F.id] === 'number' ? String(o[F.id]) : undefined);
    if (!id) continue;

    if (oneOf(F.videoTypes, type)) {
      const legacy = isObj(o[F.legacy]) ? (o[F.legacy] as Obj) : {};
      const fragment = isObj(o[F.deliveryFragment]) ? (o[F.deliveryFragment] as Obj) : {};
      const result = isObj(fragment[F.deliveryResult]) ? (fragment[F.deliveryResult] as Obj) : {};
      const hd: string[] = [];
      const sd: string[] = [];
      for (const p of list(result[F.progressiveUrls]).filter(isObj)) {
        const u = cdnUrl(rules, p[F.progressiveUrl]);
        const meta = isObj(p[F.progressiveMeta]) ? (p[F.progressiveMeta] as Obj) : {};
        if (u) (String(meta[F.quality] ?? '').toUpperCase() === 'HD' ? hd : sd).push(u);
      }
      const url =
        cdnUrl(rules, o[F.playableHd]) ??
        cdnUrl(rules, o[F.nativeHd]) ??
        cdnUrl(rules, legacy[F.nativeHd]) ??
        hd[0] ??
        cdnUrl(rules, o[F.playable]) ??
        cdnUrl(rules, o[F.nativeSd]) ??
        cdnUrl(rules, legacy[F.nativeSd]) ??
        sd[0];
      const mpdText =
        str(o[F.dashManifest]) ??
        list(result[F.dashManifests])
          .filter(isObj)
          .map((d) => str(d[F.manifestXml]))
          .find(Boolean);
      const m: AdapterMedia = {
        site: rules.site,
        keys: [id],
        mediaId: id,
        index: 0,
        kind: 'video',
        url,
        width: num(o[F.width]),
        height: num(o[F.height]),
        duration: num(o[F.durationMs]) ? num(o[F.durationMs])! / 1000 : num(o[F.durationSec]),
        postUrl: permalinkOf(rules, o[F.permalink]) || fillTemplate(rules.permalinks.video, { id }),
        thumbnail: thumbOf(rules, o),
      };
      if (mpdText) {
        const mpd = parseMpd(mpdText);
        if (mpd.drm) m.drm = true;
        const v = mpd.video && cdnUrl(rules, mpd.video.url);
        const a = mpd.audio && cdnUrl(rules, mpd.audio.url);
        if (v && a) {
          m.tracks = { video: v, audio: a };
          m.width = mpd.video?.width ?? m.width;
          m.height = mpd.video?.height ?? m.height;
        }
      }
      if (m.url || m.tracks) put(m);
    } else if (oneOf(F.photoTypes, type)) {
      const image = isObj(o[F.image]) ? (o[F.image] as Obj) : undefined;
      const url = image ? cdnUrl(rules, image[F.uri]) : undefined;
      if (!url) continue;
      put({
        site: rules.site,
        keys: [id],
        mediaId: id,
        index: 0,
        kind: 'image',
        url,
        width: num(image?.[F.width]),
        height: num(image?.[F.height]),
        postUrl: fillTemplate(rules.permalinks.photo, { id }),
        thumbnail: url,
      });
    }
  }
  return [...byId.values()];
}

function permalinkOf(rules: SiteRules, raw: unknown): string {
  const s = str(raw);
  if (!s) return '';
  try {
    const u = new URL(s);
    return hostMatches(u.hostname, rules.hosts) ? u.href : '';
  } catch {
    return '';
  }
}

/** A real permalink beats the /watch/?v= template. */
function preferPermalink(a: string, b: string): string {
  if (!a) return b;
  if (!b) return a;
  return a.includes('/watch/?v=') && !b.includes('/watch/?v=') ? b : a;
}

function thumbOf(rules: SiteRules, o: Obj): string | undefined {
  const F = rules.fields;
  const t = o[F.thumbnail];
  if (isObj(t)) {
    const image = t[F.image];
    if (isObj(image)) return cdnUrl(rules, image[F.uri]);
  }
  return undefined;
}

// ---------------------------------------------------------------------------
// X
// ---------------------------------------------------------------------------

function x(rules: SiteRules, root: unknown): AdapterMedia[] {
  const F = rules.fields;
  const out = new Map<string, AdapterMedia>();
  for (const o of objects(root)) {
    const ee = o[F.extendedEntities];
    if (!isObj(ee)) continue;
    list(ee[F.media])
      .filter(isObj)
      .forEach((m, index) => {
        const expanded = str(m[F.expandedUrl]) ?? '';
        const tweetId = /\/status\/(\d+)/.exec(expanded)?.[1] ?? str(o[F.idStr]);
        const mediaId = str(m[F.idStr]) ?? `${tweetId}-${index}`;
        if (!tweetId || out.has(mediaId)) return;
        const owner = /(?:x|twitter)\.com\/([^/]+)\/status\//.exec(expanded)?.[1];
        const postUrl =
          owner && owner !== 'i'
            ? `https://x.com/${owner}/status/${tweetId}`
            : fillTemplate(rules.permalinks.post, { id: tweetId });
        const info = isObj(m[F.originalInfo]) ? (m[F.originalInfo] as Obj) : {};
        const base = {
          site: rules.site,
          keys: [tweetId],
          mediaId,
          index,
          postUrl,
          owner,
          width: num(info[F.width]),
          height: num(info[F.height]),
          thumbnail: cdnUrl(rules, m[F.mediaUrl]),
        };
        if (oneOf(F.videoTypes, m[F.type])) {
          const vi = isObj(m[F.videoInfo]) ? (m[F.videoInfo] as Obj) : {};
          let best: string | undefined;
          let rate = -1;
          for (const v of list(vi[F.variants]).filter(isObj)) {
            if (v[F.contentType] !== F.progressiveType) continue;
            const u = cdnUrl(rules, v[F.url]);
            const b = num(v[F.bitrate]) ?? 0;
            if (u && b > rate) {
              best = u;
              rate = b;
            }
          }
          if (best) {
            out.set(mediaId, {
              ...base,
              kind: 'video',
              url: best,
              duration: num(vi[F.durationMs]) ? num(vi[F.durationMs])! / 1000 : undefined,
            });
          }
        } else if (oneOf(F.photoTypes, m[F.type])) {
          const photo = cdnUrl(rules, m[F.mediaUrl]);
          if (photo) {
            const u = new URL(photo);
            // "?name=orig" asks for the original upload instead of a resized copy.
            const suffix = new URLSearchParams((F.photoSuffix ?? '').replace(/^\?/, ''));
            suffix.forEach((v, k) => u.searchParams.set(k, v));
            out.set(mediaId, { ...base, kind: 'image', url: u.href });
          }
        }
      });
  }
  return [...out.values()];
}

// ---------------------------------------------------------------------------
// TikTok
// ---------------------------------------------------------------------------

function tiktok(rules: SiteRules, root: unknown): AdapterMedia[] {
  const F = rules.fields;
  const out = new Map<string, AdapterMedia>();
  for (const o of objects(root)) {
    const id = str(o[F.id]);
    const video = isObj(o[F.video]) ? (o[F.video] as Obj) : undefined;
    const author = isObj(o[F.author]) ? (o[F.author] as Obj) : undefined;
    if (!id || !author || out.has(id)) continue;
    const username = str(author[F.uniqueId]);
    const imagePost = isObj(o[F.imagePost]) ? (o[F.imagePost] as Obj) : undefined;

    if (imagePost) {
      const postUrl = fillTemplate(rules.permalinks.photo, { username, id });
      list(imagePost[F.images])
        .filter(isObj)
        .forEach((img, index) => {
          const iu = isObj(img[F.imageURL]) ? (img[F.imageURL] as Obj) : {};
          const url = list(iu[F.urlList]).map((u) => cdnUrl(rules, u)).find(Boolean);
          if (url && postUrl) {
            out.set(`${id}-${index}`, {
              site: rules.site,
              keys: [id],
              mediaId: `${id}-${index}`,
              index,
              kind: 'image',
              url,
              postUrl,
              owner: username,
              thumbnail: url,
            });
          }
        });
      continue;
    }
    if (!video) continue;
    let url: string | undefined;
    let rate = -1;
    for (const b of list(video[F.bitrateInfo]).filter(isObj)) {
      const pa = isObj(b[F.bitratePlayAddr]) ? (b[F.bitratePlayAddr] as Obj) : {};
      const u = list(pa[F.bitrateUrlList]).map((v) => cdnUrl(rules, v)).find(Boolean);
      const r = num(b[F.bitrate]) ?? 0;
      if (u && r > rate) {
        url = u;
        rate = r;
      }
    }
    // playAddr is the stream the player uses; downloadAddr carries a watermark.
    url ??= cdnUrl(rules, video[F.playAddr]);
    const postUrl = fillTemplate(rules.permalinks.video, { username, id });
    if (!url || !postUrl) continue;
    out.set(id, {
      site: rules.site,
      keys: [id],
      mediaId: id,
      index: 0,
      kind: 'video',
      url,
      width: num(video[F.width]),
      height: num(video[F.height]),
      duration: num(video[F.duration]),
      thumbnail: cdnUrl(rules, video[F.cover]),
      postUrl,
      owner: username,
    });
  }
  return [...out.values()];
}

const EXTRACTORS: Record<string, (rules: SiteRules, root: unknown) => AdapterMedia[]> = {
  instagram,
  facebook,
  x,
  tiktok,
};

/** All media in a response body. Never throws; unknown shapes give []. */
export function extractMedia(rules: SiteRules, text: string): AdapterMedia[] {
  const fn = EXTRACTORS[rules.site];
  if (!fn) return [];
  const docs = parseJsonish(text);
  if (!docs.length) return [];
  // All documents at once: a streamed GraphQL reply sends one video in several
  // parts (the URLs in one, the DASH manifest in a later one).
  try {
    return fn(rules, docs.length === 1 ? docs[0] : docs);
  } catch (err) {
    console.debug('[quick-download] adapter %s failed', rules.site, err);
    return [];
  }
}

/** The rules for a page host, if an adapter covers it. */
export function rulesForHost(all: readonly SiteRules[], host: string): SiteRules | undefined {
  return all.find((r) => hostMatches(host, r.hosts));
}

/**
 * Which known media a download of `postUrl` means.
 *   - The post's key (shortcode, video id, tweet id) picks its media.
 *   - On a stories page the URL may not name the visible item (highlights),
 *     so the video on screen is matched by its duration instead.
 */
export function mediaForPost(
  rules: SiteRules,
  known: readonly AdapterMedia[],
  postUrl: string,
  opts: { duration?: number } = {},
): AdapterMedia[] {
  const mine = known.filter((m) => m.site === rules.site);
  const key = keyFromUrl(rules, postUrl);
  if (key) {
    const hit = mine.filter((m) => m.keys.includes(key));
    if (hit.length) return hit.sort((a, b) => a.index - b.index);
  }
  if (rules.storyPage && new RegExp(rules.storyPage).test(postUrl) && opts.duration) {
    const close = mine.filter((m) => m.kind === 'video' && m.duration && Math.abs(m.duration - opts.duration!) < 0.6);
    if (close.length === 1) return close;
  }
  return [];
}

/** A file name for an adapter find: site_owner_key[_n].ext */
export function adapterFilename(m: AdapterMedia, total: number): string {
  const safe = (s: string): string => s.replace(/[\\/:*?"<>|\s]+/g, '_').slice(0, 60);
  const parts = [m.site, m.owner, m.keys[0]].filter(Boolean).map((s) => safe(String(s)));
  if (total > 1) parts.push(String(m.index + 1));
  let ext = m.kind === 'video' ? 'mp4' : 'jpg';
  if (m.kind === 'image' && m.url) {
    const e = /\.(jpe?g|png|webp|heic|avif|gif)(?:$|\?)/i.exec(new URL(m.url).pathname)?.[1];
    if (e) ext = e.toLowerCase() === 'jpeg' ? 'jpg' : e.toLowerCase();
    const fmt = new URL(m.url).searchParams.get('format');
    if (fmt && /^(jpg|png|webp)$/.test(fmt)) ext = fmt;
  }
  return `${parts.join('_')}.${ext}`;
}
