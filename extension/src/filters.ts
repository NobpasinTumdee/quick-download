/**
 * URL filtering and classification.
 *
 * Split out of background.ts so the rules are unit-testable: this is where the
 * difference between "a video you can download" and "the 200 telemetry beacons
 * a video page fires" is decided, and getting it wrong fills the popup with
 * junk.
 *
 * Pure functions only — no chrome.* access — so `node --test` can exercise them.
 */

import { ERROR_NEED_PERMALINK, type LinkLevels, type MediaItem, type MediaKind, type ScanResult, type StreamType } from './types.js';

/** Streaming manifests — the handle to an entire adaptive stream. */
export const HLS_EXT_RE = /\.(m3u8|m3u)(\?|#|$)/i;
export const DASH_EXT_RE = /\.mpd(\?|#|$)/i;

export const MEDIA_EXT_RE =
  /\.(mp4|webm|m4v|mov|mkv|avi|flv|m4a|mp3|aac|ogg|opus|wav|flac)(\?|#|$)/i;
export const IMAGE_EXT_RE = /\.(jpe?g|png|gif|webp|avif|bmp|svg|tiff?)(\?|#|$)/i;

/**
 * Individual stream segments. A one-hour HLS video is ~900 of these; putting
 * them in the list would be useless and would blow the storage quota.
 */
export const SEGMENT_EXT_RE = /\.(ts|m4s|cmfv|cmfa|vtt|key)(\?|#|$)/i;

/** Content-Types that identify a manifest even when the URL looks like nothing. */
export const HLS_MIME = new Set([
  'application/vnd.apple.mpegurl',
  'application/x-mpegurl',
  'application/mpegurl',
  'audio/mpegurl',
  'audio/x-mpegurl',
  'vnd.apple.mpegurl',
]);
export const DASH_MIME = new Set(['application/dash+xml', 'video/vnd.mpeg.dash.mpd']);

/** Sites where the page URL itself is the download handle (yt-dlp extracts). */
export const SITE_HOSTS = [
  'youtube.com', 'youtu.be', 'youtube-nocookie.com',
  'vimeo.com', 'dailymotion.com', 'twitch.tv',
  'twitter.com', 'x.com', 'tiktok.com',
  'instagram.com', 'facebook.com', 'fb.watch',
  'reddit.com', 'soundcloud.com', 'bilibili.com',
  'nicovideo.jp', 'odysee.com', 'rumble.com',
  'streamable.com', 'bitchute.com', 'ted.com',
  'dai.ly', 'redd.it', 'b23.tv',
];

/**
 * Hosts that only ever serve telemetry, auth or ad traffic. Nothing here is
 * ever downloadable, on any site.
 */
const NOISE_HOSTS = [
  'accounts.google.com', 'accounts.youtube.com',
  'google-analytics.com', 'googletagmanager.com', 'analytics.google.com',
  'doubleclick.net', 'googlesyndication.com', 'googleadservices.com',
  'scorecardresearch.com', 'adservice.google.com',
  'play.google.com', 'ogs.google.com', 'gstatic.com',
  'sentry.io', 'bugsnag.com', 'segment.io', 'amplitude.com',
];

/**
 * Request paths that are API/telemetry endpoints rather than media.
 *
 * The YouTube entries are the ones that motivated this: a watch page fires
 * `/youtubei/v1/*`, `/api/stats/*`, `/ptracking`, `/generate_204` and
 * `accounts.youtube.com/RotateCookiesPage` continuously, and every one of them
 * used to land in the popup as a "site" download.
 */
const NOISE_PATH_RE = new RegExp(
  [
    '/api/stats/',        // youtube: /api/stats/atr, /api/stats/watchtime, qoe
    '/youtubei/v1/',      // youtube internal JSON API
    '/rotatecookiespage', // youtube account cookie refresh
    '/generate_204',
    '/gen_204',
    '/error_204',
    '/csi_204',
    '/log_event',
    '/ptracking',
    '/pagead/',
    '/videogoodput',
    '/att/get',
    '/youtubei/',
    '/beacon',
    '/telemetry',
    '/analytics',
  ].join('|'),
  'i',
);

/**
 * Hosts whose media URLs exist but are useless on their own: single-use,
 * IP-locked and short-lived. Only the extractor can turn the page into a file,
 * so these must never appear as separate entries.
 *
 * googlevideo.com is YouTube's media CDN — the very `videoplayback` URLs a
 * naive sniffer would proudly capture, which then 403 minutes later.
 */
const EXTRACTOR_ONLY_HOSTS = ['googlevideo.com', 'c.youtube.com'];

/**
 * Advertising and tracking networks. These never serve media the user wants,
 * but unlike NOISE_HOSTS they do sometimes serve real video files (ad creatives),
 * so they cannot be caught by the "not media" rule alone.
 */
const AD_HOSTS = [
  'doubleclick.net', 'googlesyndication.com', 'googleadservices.com',
  'adservice.google.com', 'adnxs.com', 'adsrvr.org', 'rubiconproject.com',
  'pubmatic.com', 'criteo.com', 'criteo.net', 'taboola.com', 'outbrain.com',
  'moatads.com', 'adform.net', 'casalemedia.com', 'openx.net',
  'smartadserver.com', 'teads.tv', 'spotxchange.com', 'innovid.com',
  'serving-sys.com', 'flashtalking.com', 'ad.doubleclick.net',
  'amazon-adsystem.com', 'bidswitch.net', 'yieldmo.com',
];

/** True when a URL belongs to an advertising or tracking network. */
export function isAdHost(url: string): boolean {
  return hostMatches(hostOf(url), AD_HOSTS);
}

/** True when a host appears in a user-supplied allowlist. */
export function hostInList(url: string, list: readonly string[]): boolean {
  const host = hostOf(url);
  if (!host) return false;
  return list.some((raw) => {
    const entry = raw.trim().toLowerCase().replace(/^\*\./, '').replace(/^www\./, '');
    if (!entry) return false;
    return host === entry || host.endsWith(`.${entry}`);
  });
}

/** Parses the settings textarea: one domain per line, commas also accepted. */
export function parseDomainList(raw: string): string[] {
  return raw
    .split(/[\s,]+/)
    .map((d) => d.trim().toLowerCase().replace(/^https?:\/\//, '').replace(/^www\./, '').replace(/\/.*$/, ''))
    .filter((d) => d.length > 0 && d.includes('.'));
}

function hostOf(url: string): string {
  try {
    return new URL(url).hostname.toLowerCase().replace(/^www\./, '');
  } catch {
    return '';
  }
}

function hostMatches(host: string, list: string[]): boolean {
  return list.some((h) => host === h || host.endsWith(`.${h}`));
}

/** True when a URL is telemetry, auth or advertising traffic. */
export function isNoiseUrl(url: string): boolean {
  const host = hostOf(url);
  if (!host) return true;
  if (hostMatches(host, NOISE_HOSTS)) return true;

  try {
    // Match on path + query: some endpoints are identified by a query key.
    const u = new URL(url);
    return NOISE_PATH_RE.test(u.pathname + u.search);
  } catch {
    return true;
  }
}

/** True when only the extractor can use this host's media URLs. */
export function isExtractorOnlyHost(url: string): boolean {
  return hostMatches(hostOf(url), EXTRACTOR_ONLY_HOSTS);
}

/** True for hosts where the page URL itself is the download handle. */
export function isSiteHost(url: string): boolean {
  return hostMatches(hostOf(url), SITE_HOSTS);
}

export function isYouTubeHost(url: string): boolean {
  return hostMatches(hostOf(url), ['youtube.com', 'youtu.be', 'youtube-nocookie.com']);
}

/**
 * True when a URL is a *page* showing one video, as opposed to any other
 * request that merely happens to hit the same domain.
 *
 * This is the fix for the core bug: membership of SITE_HOSTS alone used to be
 * enough to call something downloadable, so every XHR on youtube.com became an
 * entry in the popup.
 */
export function isWatchPageUrl(url: string): boolean {
  let u: URL;
  try {
    u = new URL(url);
  } catch {
    return false;
  }
  if (u.protocol !== 'http:' && u.protocol !== 'https:') return false;
  if (isNoiseUrl(url)) return false;

  const host = hostOf(url);
  const path = u.pathname;
  const is = (...domains: string[]): boolean => hostMatches(host, domains);

  // youtube.com covers www., m. and music.
  if (is('youtube.com', 'youtube-nocookie.com')) {
    if (path === '/watch' && u.searchParams.get('v')) return true;
    return /^\/(shorts|live|embed|v)\/[\w-]+/.test(path);
  }
  if (host === 'youtu.be') return /^\/[\w-]{6,}/.test(path);

  if (host === 'player.vimeo.com') return /^\/video\/\d+/.test(path);
  if (is('vimeo.com')) {
    return /^\/(\d+|channels\/[\w-]+\/\d+|groups\/[\w-]+\/videos\/\d+)\/?$/.test(path) ||
      /^\/[\w-]+\/[\w-]+/.test(path);
  }
  if (is('dailymotion.com')) return /^\/video\//.test(path);
  if (host === 'dai.ly') return /^\/\w+/.test(path);
  if (host === 'clips.twitch.tv') return /^\/[\w-]+/.test(path);
  if (is('twitch.tv')) return /^\/videos\/\d+/.test(path) || /^\/[\w-]+\/clip\//.test(path);
  // /<user>/status/<id>, /i/status/<id>, .../status/<id>/video/1
  if (is('twitter.com', 'x.com')) return /\/status\/\d+/.test(path);
  if (host === 'vm.tiktok.com' || host === 'vt.tiktok.com') return /^\/\w+/.test(path);
  if (is('tiktok.com')) {
    return /^\/@[^/]+\/video\/\d+/.test(path) || /^\/(t|embed(\/v2)?)\/\w+/.test(path);
  }
  if (is('instagram.com')) {
    // /p/<code>, /reel/<code>, /reels/<code>, /tv/<code>, the same under a
    // /<user>/ prefix, and a single story: /stories/<user>/<id>.
    return /^\/([\w.]+\/)?(p|reels?|tv)\/[\w-]+/.test(path) ||
      /^\/stories\/[\w.]+\/\d+/.test(path);
  }
  if (host === 'fb.watch') return /^\/[\w-]+/.test(path);
  if (is('facebook.com')) {
    if (/^\/watch\/?$/.test(path)) return !!u.searchParams.get('v');
    if (/^\/(story|permalink|video)\.php$/.test(path)) {
      return !!(u.searchParams.get('story_fbid') || u.searchParams.get('v'));
    }
    return /\/(videos|reel|reels)\/[\w.-]+/.test(path) ||
      /^\/share\/(v|r|p)\/\w+/.test(path) ||
      /^\/stories\/\d+\/[\w=-]+/.test(path) ||
      /^\/groups\/[\w.]+\/(permalink|posts)\/\d+/.test(path) ||
      /^\/[\w.]+\/posts\/[\w]+/.test(path);
  }
  if (is('reddit.com')) return /\/comments\//.test(path) || /^\/r\/\w+\/s\/\w+/.test(path);
  if (host === 'v.redd.it' || host === 'redd.it') return /^\/\w+/.test(path);
  if (is('soundcloud.com')) return /^\/[\w-]+\/[\w-]+/.test(path);
  if (is('bilibili.com')) return /^\/video\//.test(path);
  if (host === 'b23.tv') return /^\/\w+/.test(path);
  if (is('nicovideo.jp')) return /^\/watch\//.test(path);
  if (is('odysee.com', 'rumble.com', 'streamable.com', 'bitchute.com')) {
    return path.length > 1;
  }
  if (is('ted.com')) return /^\/talks\//.test(path);

  return false;
}

/**
 * True on a page of a supported site that is not itself one post: a feed, a
 * profile, a search. Its URL is never a download - the post's is.
 */
export function isFeedPage(url: string): boolean {
  return isSiteHost(url) && !isWatchPageUrl(url);
}

/**
 * Reduces a post URL to its identity, so the same post linked three times
 * (timestamp, caption, comments) counts as one, and tracking parameters do
 * not reach yt-dlp.
 */
export function canonicalPermalink(raw: string): string {
  let u: URL;
  try {
    u = new URL(raw);
  } catch {
    return raw;
  }
  if (isYouTubeHost(raw)) return cleanPageUrl(raw);
  u.hash = '';
  const host = hostOf(raw);
  if (hostMatches(host, ['facebook.com'])) {
    // Facebook keeps the identity in the query on some URL shapes.
    const keep = new URLSearchParams();
    for (const key of ['v', 'story_fbid', 'id']) {
      const value = u.searchParams.get(key);
      if (value) keep.set(key, value);
    }
    u.search = keep.toString();
  } else if (hostMatches(host, ['instagram.com', 'tiktok.com', 'twitter.com', 'x.com', 'reddit.com'])) {
    u.search = '';
  }
  return u.toString();
}

/**
 * Finds the post a video in a feed belongs to.
 *
 * In a feed (instagram.com/, facebook.com/, x.com/home, tiktok.com/foryou)
 * the page URL names no video, and v1 sent it to yt-dlp anyway. The post's own
 * link is in the DOM around the video, though: the timestamp or the "..."
 * menu of the card. The content script collects the links of each ancestor,
 * nearest first; the first level that holds a post link wins, and among
 * several the one linked most often (a card links its own post repeatedly,
 * other posts at most once).
 */
export function resolvePermalink(levels: LinkLevels | undefined, base: string): string | null {
  for (const level of levels ?? []) {
    const counts = new Map<string, number>();
    for (const href of level) {
      let abs: string;
      try {
        abs = new URL(href, base).href;
      } catch {
        continue;
      }
      if (!isWatchPageUrl(abs)) continue;
      const key = canonicalPermalink(abs);
      counts.set(key, (counts.get(key) ?? 0) + 1);
    }
    let best: string | null = null;
    let bestCount = 0;
    for (const [url, count] of counts) {
      if (count > bestCount) {
        best = url;
        bestCount = count;
      }
    }
    if (best) return best;
  }
  return null;
}

/**
 * Picks the largest candidate of a srcset, which is the full-size photo; the
 * <img src> is often a small preview. Follows the HTML parsing rules closely
 * enough for real sites: a URL runs to the next whitespace and may itself
 * contain commas (Instagram's do), descriptors run to the next comma.
 */
export function pickLargestSrcset(srcset: string | undefined, fallback: string): string {
  if (!srcset) return fallback;
  let best = fallback;
  let bestScore = 0;
  let i = 0;
  const s = srcset;
  while (i < s.length) {
    while (i < s.length && /[\s,]/.test(s[i])) i++;
    if (i >= s.length) break;
    let start = i;
    while (i < s.length && !/\s/.test(s[i])) i++;
    let url = s.slice(start, i);
    let descriptor = '';
    if (url.endsWith(',')) {
      url = url.replace(/,+$/, '');
    } else {
      start = i;
      let depth = 0;
      while (i < s.length && (s[i] !== ',' || depth > 0)) {
        if (s[i] === '(') depth++;
        if (s[i] === ')') depth--;
        i++;
      }
      descriptor = s.slice(start, i).trim();
    }
    if (!url) continue;
    const m = descriptor.match(/^(\d+(?:\.\d+)?)([wx])$/i);
    // Width descriptors outrank density ones; 1x is the implicit default.
    const score = m ? (m[2].toLowerCase() === 'w' ? Number(m[1]) : Number(m[1]) * 1000) : 1000;
    if (score > bestScore) {
      best = url;
      bestScore = score;
    }
  }
  return best;
}

/** A filename for a URL before the engine knows better. */
export function guessName(url: string, kind: MediaKind, title?: string): string {
  // Manifests are named master.m3u8 / index.mpd on every site in the world,
  // so the page title is the only useful name for a stream.
  if (kind === 'stream') {
    const base = (title ?? '').trim().replace(/[\\/:*?"<>|]/g, '_').slice(0, 120);
    return base || 'stream';
  }
  try {
    const path = new URL(url).pathname;
    const base = decodeURIComponent(path.split('/').filter(Boolean).pop() ?? '');
    if (base && base.includes('.')) return base;
  } catch {
    /* fall through */
  }
  return `${kind}-${Date.now()}`;
}

/** What turning page findings into list entries needs from settings. */
export interface PageItemOptions {
  captureImages: boolean;
  /** Smallest edge, in CSS pixels of the intrinsic size, an image must have. */
  minImageEdge: number;
}

export const MIN_PAGE_IMAGE_EDGE = 200;

/**
 * Turns what the page scanner found into list entries of their own.
 *
 * In v1 the DOM only decorated network finds with thumbnails, so a photo
 * served from cache, or with no Content-Length, never appeared at all. Here
 * every sizeable image is an entry (at its largest srcset size), and so is a
 * <video>/<audio> with a real http(s) source. A blob: source is not a
 * downloadable URL; that video is reached through its page instead.
 */
export function itemsFromScan(scan: ScanResult, tabId: number, opts: PageItemOptions): MediaItem[] {
  const out: MediaItem[] = [];
  const seen = new Set<string>();
  const now = Date.now();
  for (const m of scan.media ?? []) {
    let url = m.tag === 'image' ? pickLargestSrcset(m.srcset, m.src) : m.src;
    if (!/^https?:/i.test(url)) continue;
    try {
      url = new URL(url, scan.pageUrl).href;
    } catch {
      continue;
    }
    if (seen.has(url) || isNoiseUrl(url) || isAdHost(url) || isExtractorOnlyHost(url)) continue;

    let kind: MediaKind;
    let streamType: StreamType = 'direct';
    if (m.tag === 'image') {
      if (!opts.captureImages) continue;
      const edge = Math.max(m.width ?? 0, m.height ?? 0);
      if (edge && edge < opts.minImageEdge) continue;
      kind = 'image';
    } else {
      streamType = classify(url, '');
      if (streamType === 'site') continue;
      kind = streamType === 'direct' ? (m.tag === 'audio' ? 'audio' : 'video') : 'stream';
    }
    seen.add(url);
    out.push({
      id: `page:${tabId}:${url}`,
      url,
      filename: guessName(url, kind, m.title || scan.pageTitle),
      kind,
      streamType,
      mime: '',
      size: 0,
      tabId,
      pageUrl: scan.pageUrl,
      pageTitle: scan.pageTitle,
      seenAt: now,
      // The small src is a cheap preview; the full-size URL is the download.
      thumbnail: m.tag === 'image' ? m.src || url : m.thumbnail,
      width: m.width,
      height: m.height,
      duration: m.duration,
      labelKey: 'labelOnPage',
      source: 'page',
    });
  }
  return out;
}

/**
 * Reduces a video page URL to the canonical form the downloader should receive.
 *
 * For YouTube this strips `&list=`, `&index=`, `&t=`, `&pp=` and friends. A
 * `list` parameter makes yt-dlp route through its *playlist* extractor, which
 * then fails with "Playlists that require authentication" on mixes and
 * auto-generated radio lists — even though the user only wanted the one video
 * they were watching.
 */
export function cleanPageUrl(url: string): string {
  let u: URL;
  try {
    u = new URL(url);
  } catch {
    return url;
  }
  if (!isYouTubeHost(url)) return url;

  u.hash = '';
  const host = hostOf(url);

  // youtu.be/<id> -> the canonical watch URL.
  if (host === 'youtu.be') {
    const id = u.pathname.replace(/^\//, '').split('/')[0];
    return id ? `https://www.youtube.com/watch?v=${id}` : url;
  }

  const v = u.searchParams.get('v');
  if (u.pathname === '/watch' && v) {
    // Keep the video id and nothing else.
    return `https://www.youtube.com/watch?v=${v}`;
  }

  // /shorts/<id>, /live/<id>, /embed/<id>: the path is the whole identity.
  if (/^\/(shorts|live|embed|v)\/[\w-]+/.test(u.pathname)) {
    u.search = '';
    return u.toString();
  }

  // Anything else (a real /playlist or /channel URL) is left alone.
  return url;
}

/** Mirrors downloader.Classify on the Go side. */
export function classify(url: string, mime: string): StreamType {
  const clean = mime.split(';')[0].trim().toLowerCase();
  if (HLS_MIME.has(clean)) return 'hls';
  if (DASH_MIME.has(clean)) return 'dash';
  if (HLS_EXT_RE.test(url)) return 'hls';
  if (DASH_EXT_RE.test(url)) return 'dash';
  // Only a genuine watch PAGE is a "site" download — not every request that
  // happens to hit the same domain.
  if (isWatchPageUrl(url)) return 'site';
  return 'direct';
}

export function kindFor(streamType: StreamType, mime: string, url: string): MediaKind {
  if (streamType !== 'direct') return 'stream';
  if (mime.startsWith('video/')) return 'video';
  if (mime.startsWith('audio/')) return 'audio';
  if (mime.startsWith('image/')) return 'image';
  if (MEDIA_EXT_RE.test(url)) return 'video';
  if (IMAGE_EXT_RE.test(url)) return 'image';
  return 'other';
}

/** Everything the sniffer needs to know from user settings. */
export interface SniffOptions {
  /** Reject ad/tracking/telemetry hosts and extractor-only CDNs. */
  smartFilter: boolean;
  /** Floor for audio and video, in bytes. Only applied when the size is known. */
  minBytes: number;
  /**
   * Floor for images, in bytes. It replaces minBytes for images rather than
   * adding to it: v1 took the larger of the two, so the 500 KB video floor
   * hid nearly every photo.
   */
  imageMinBytes: number;
  captureImages: boolean;
  captureStreams: boolean;
}

export type SniffDecision =
  | { keep: false; reason: string }
  | { keep: true; streamType: StreamType; kind: MediaKind };

/**
 * The single decision the sniffer asks about every response.
 *
 * Returning a reason rather than a bare boolean keeps "why did my video not
 * show up" answerable from the service worker log.
 *
 * Two rules are deliberately NOT behind the smart filter, because they are
 * structural rather than a matter of taste:
 *
 *   - stream segments can never be downloaded on their own, and
 *   - a watch page is already offered as the tab's own entry.
 *
 * Note that turning the smart filter off does not flood the list with beacons:
 * telemetry endpoints answer with JSON, which fails the "is this media" test
 * regardless.
 */
export function sniffDecision(
  url: string,
  mime: string,
  size: number,
  options: SniffOptions,
): SniffDecision {
  if (!/^https?:/i.test(url)) return { keep: false, reason: 'not http(s)' };
  if (SEGMENT_EXT_RE.test(url)) return { keep: false, reason: 'stream segment' };

  if (options.smartFilter) {
    if (isNoiseUrl(url)) return { keep: false, reason: 'telemetry/auth endpoint' };
    if (isAdHost(url)) return { keep: false, reason: 'ad/tracking network' };
    if (isExtractorOnlyHost(url)) return { keep: false, reason: 'extractor-only CDN' };
  }

  const streamType = classify(url, mime);

  // A watch page arrives here as a main_frame request. The page entry is built
  // from the tab itself (with its title and favicon), so capturing the request
  // as well would just duplicate it.
  if (streamType === 'site') return { keep: false, reason: 'page URL, offered via the tab entry' };

  const kind = kindFor(streamType, mime, url);

  if (streamType !== 'direct') {
    if (!options.captureStreams) return { keep: false, reason: 'stream capture disabled' };
    // A manifest is a few hundred bytes of text that stands for a whole movie.
    // Applying a file-size floor to it would filter out every stream there is.
    return { keep: true, streamType, kind };
  }

  if (kind === 'other') return { keep: false, reason: 'not media' };

  if (kind === 'image') {
    if (!options.captureImages) return { keep: false, reason: 'image capture disabled' };
    const floor = Math.max(0, options.imageMinBytes);
    if (size > 0 && size < floor) return { keep: false, reason: `image below ${floor} bytes` };
    // An image of unknown size is almost always a tracking pixel or a lazily
    // streamed sprite, so images alone are required to declare a size.
    if (size === 0) return { keep: false, reason: 'image of unknown size' };
    return { keep: true, streamType, kind };
  }

  // Audio and video. Chunked responses carry no Content-Length, and dropping
  // every unsized video would lose exactly the long ones worth keeping, so the
  // floor only applies when the server actually told us the size.
  if (size > 0 && size < options.minBytes) {
    return { keep: false, reason: `below the ${Math.round(options.minBytes / 1024)} KB floor` };
  }
  return { keep: true, streamType, kind };
}

/**
 * Extracts the video id from any YouTube URL shape: /watch?v=, youtu.be/,
 * /shorts/, /live/, /embed/.
 */
export function youTubeVideoId(raw: string): string | undefined {
  if (!isYouTubeHost(raw)) return undefined;
  let u: URL;
  try {
    u = new URL(raw);
  } catch {
    return undefined;
  }
  if (hostOf(raw) === 'youtu.be') {
    const id = u.pathname.replace(/^\//, '').split('/')[0];
    return /^[\w-]{6,}$/.test(id) ? id : undefined;
  }
  const v = u.searchParams.get('v');
  if (v && /^[\w-]{6,}$/.test(v)) return v;
  const m = u.pathname.match(/^\/(?:shorts|live|embed|v)\/([\w-]{6,})/);
  return m ? m[1] : undefined;
}

/**
 * YouTube's predictable still for a video id. hqdefault exists for every video,
 * unlike maxresdefault which 404s on anything not uploaded in HD.
 */
export function youTubeThumbnail(id: string | undefined): string | undefined {
  return id ? `https://img.youtube.com/vi/${id}/hqdefault.jpg` : undefined;
}

/**
 * What the floating button downloads. A video with an http(s) source is that
 * file. A blob: video is reached through its page - and in a feed, through the
 * post's own link found around it, never the feed URL itself (v1 sent the
 * feed URL to yt-dlp, which then failed or fetched the wrong thing).
 */
export function pageDownloadTarget(source: {
  url: string;
  pageUrl?: string;
  streamType?: StreamType;
  links?: LinkLevels;
}): { url?: string; kind?: StreamType; errorCode?: string } {
  if (source.streamType !== 'site') return { url: source.url, kind: source.streamType };
  const page = source.pageUrl || source.url;
  if (isWatchPageUrl(page)) return { url: cleanPageUrl(page), kind: 'site' };
  const post = resolvePermalink(source.links, page);
  if (post) return { url: post, kind: 'site' };
  if (isFeedPage(page)) return { errorCode: ERROR_NEED_PERMALINK };
  return { url: page, kind: 'site' };
}
