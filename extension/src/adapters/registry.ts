/**
 * Service-worker side of the site adapters.
 *
 *   ingest()       a body from a page hook -> media, kept per tab (bodies are
 *                  dropped right here; only the small media records stay, in
 *                  chrome.storage.session, which dies with the browser);
 *   itemsForTab()  those media as Detected-list items;
 *   pickForPage()  which media a floating-button click on a post means.
 *
 * Every media URL has already passed the site's CDN allowlist in extract.ts.
 */

import { appendCapture, CAPTURE_KEY, maskSource, shapeOf, type CaptureEntry } from './capture.js';
import { adapterFilename, extractMedia, hostMatches, mediaForPost, parseJsonish, rulesForHost } from './extract.js';
import { ADAPTER_RULES } from './rules.generated.js';
import type { AdapterMedia, SiteRules } from './types.js';
import type { MediaItem } from '../types.js';

export { ADAPTER_RULES };

const KEY_PREFIX = 'adapterMedia:';
/** Per tab. A long feed session must not grow without bound. */
export const MAX_MEDIA_PER_TAB = 120;

export function rulesForUrl(url: string | undefined): SiteRules | undefined {
  if (!url) return undefined;
  try {
    return rulesForHost(ADAPTER_RULES, new URL(url).hostname);
  } catch {
    return undefined;
  }
}

/** Newer finds replace older ones with the same id; the oldest fall off. */
export function mergeMedia(known: readonly AdapterMedia[], fresh: readonly AdapterMedia[]): AdapterMedia[] {
  const byId = new Map<string, AdapterMedia>();
  for (const m of known) byId.set(`${m.site}:${m.mediaId}`, m);
  for (const m of fresh) {
    const k = `${m.site}:${m.mediaId}`;
    const prev = byId.get(k);
    // Keep the richer record (separate tracks beat a progressive file).
    if (prev && prev.tracks && !m.tracks && (prev.height ?? 0) >= (m.height ?? 0)) {
      byId.delete(k);
      byId.set(k, { ...prev, duration: prev.duration ?? m.duration, thumbnail: prev.thumbnail ?? m.thumbnail });
      continue;
    }
    byId.delete(k);
    byId.set(k, prev ? { ...m, duration: m.duration ?? prev.duration, thumbnail: m.thumbnail ?? prev.thumbnail } : m);
  }
  const all = [...byId.values()];
  return all.slice(Math.max(0, all.length - MAX_MEDIA_PER_TAB));
}

export async function mediaForTab(tabId: number): Promise<AdapterMedia[]> {
  const key = KEY_PREFIX + tabId;
  const got = await chrome.storage.session.get(key);
  return (got[key] as AdapterMedia[] | undefined) ?? [];
}

export async function forgetTab(tabId: number): Promise<void> {
  await chrome.storage.session.remove(KEY_PREFIX + tabId);
}

/**
 * Takes one body from a tab. The sender must be the top frame of a page on
 * the adapter's own host; anything else is ignored.
 */
export async function ingest(
  sender: chrome.runtime.MessageSender,
  site: string,
  path: string,
  text: string,
  opts: { enabled: boolean; capture: boolean },
): Promise<number> {
  if (!opts.enabled || sender.id !== chrome.runtime.id) return 0;
  const tabId = sender.tab?.id;
  if (tabId === undefined || (sender.frameId ?? 0) !== 0) return 0;
  const rules = rulesForUrl(sender.url ?? sender.tab?.url);
  if (!rules || rules.site !== site) return 0;

  const found = extractMedia(rules, text);
  if (opts.capture) await capture(rules.site, path, text, found.length);
  if (!found.length) return 0;

  // A single read-modify-write per message. Two bodies racing may each miss
  // the other's finds for one round; the next body or scan brings them back.
  const merged = mergeMedia(await mediaForTab(tabId), found);
  await chrome.storage.session.set({ [KEY_PREFIX + tabId]: merged });
  return found.length;
}

async function capture(site: string, path: string, text: string, found: number): Promise<void> {
  const docs = parseJsonish(text);
  if (!docs.length) return;
  const entry: CaptureEntry = {
    site,
    source: maskSource(path),
    at: new Date().toISOString(),
    found,
    shape: shapeOf(docs.length === 1 ? docs[0] : docs),
  };
  const got = await chrome.storage.local.get(CAPTURE_KEY);
  await chrome.storage.local.set({ [CAPTURE_KEY]: appendCapture((got[CAPTURE_KEY] as CaptureEntry[]) ?? [], entry) });
}

export async function captureEntries(): Promise<CaptureEntry[]> {
  const got = await chrome.storage.local.get(CAPTURE_KEY);
  return (got[CAPTURE_KEY] as CaptureEntry[]) ?? [];
}

export async function clearCapture(): Promise<void> {
  await chrome.storage.local.remove(CAPTURE_KEY);
}

/** A Detected-list item for one adapter find. */
export function toItem(m: AdapterMedia, tabId: number, pageTitle: string, total: number): MediaItem {
  const rules = ADAPTER_RULES.find((r) => r.site === m.site);
  return {
    id: `adapter:${m.site}:${m.mediaId}`,
    url: m.tracks?.video ?? m.url ?? m.postUrl,
    audioUrl: m.tracks?.audio,
    fallbackUrl: m.postUrl,
    filename: adapterFilename(m, total),
    kind: m.kind,
    streamType: m.tracks ? 'pair' : 'direct',
    mime: '',
    size: 0,
    tabId,
    pageUrl: m.postUrl,
    pageTitle,
    seenAt: Date.now(),
    thumbnail: m.thumbnail ?? (m.kind === 'image' ? m.url : undefined),
    duration: m.duration,
    width: m.width,
    height: m.height,
    labelKey: rules ? `adapter_${rules.site}` : undefined,
    source: 'adapter',
    drm: m.drm,
  };
}

/**
 * What the Detected list shows for a tab on an adapter site:
 *   - on a post / reel / story page, that post's media;
 *   - on a feed, the most recently seen media, newest first (capped).
 */
export function itemsFor(
  known: readonly AdapterMedia[],
  tabUrl: string,
  tabId: number,
  pageTitle: string,
  limit = 24,
): MediaItem[] {
  const rules = rulesForUrl(tabUrl);
  if (!rules) return [];
  const onPost = mediaForPost(rules, known, tabUrl);
  const chosen = onPost.length ? onPost : known.filter((m) => m.site === rules.site).slice(-limit).reverse();
  const perPost = new Map<string, number>();
  for (const m of chosen) perPost.set(m.postUrl, (perPost.get(m.postUrl) ?? 0) + 1);
  return chosen.map((m) => toItem(m, tabId, pageTitle, perPost.get(m.postUrl) ?? 1));
}

/**
 * The media a floating-button click means.
 *   postUrl  - the permalink the content script resolved (or the page URL);
 *   duration - the length of the video under the button.
 * For a carousel the video whose length matches wins; with no match, every
 * video of the post (the user clicked a video, so photos are left out).
 */
export function pickForPage(
  known: readonly AdapterMedia[],
  rules: SiteRules,
  postUrl: string,
  duration?: number,
): AdapterMedia[] {
  const hits = mediaForPost(rules, known, postUrl, { duration });
  const videos = hits.filter((m) => m.kind === 'video');
  if (!videos.length) return [];
  if (videos.length === 1) return videos;
  if (duration) {
    const close = videos.filter((m) => m.duration && Math.abs(m.duration - duration) < 0.6);
    if (close.length === 1) return close;
  }
  return videos;
}

export function isAdapterHost(url: string | undefined): boolean {
  try {
    return !!url && ADAPTER_RULES.some((r) => hostMatches(new URL(url).hostname, r.hosts));
  } catch {
    return false;
  }
}
