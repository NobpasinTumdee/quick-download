/**
 * Detected view: full-size previews (pure logic, no DOM globals, so it is
 * testable in Node).
 *
 * Privacy: previews never carry the user's cookies. An extension page with
 * host permissions sends cookies on <img> and <video> requests, even with
 * crossorigin="anonymous" (measured in Edge 158). The service worker therefore
 * installs PREVIEW_COOKIE_RULE: a session rule that removes the Cookie header
 * from image and media requests that our own pages start. Extension pages also
 * send no Referer, so sites that insist on one simply fail, and the preview
 * falls back to the stored thumbnail.
 */

import type { MediaItem } from './types.js';

export type Layout = 'cards' | 'grid';
export const LAYOUTS: readonly Layout[] = ['cards', 'grid'];

export function normaliseLayout(value: unknown): Layout {
  return value === 'grid' ? 'grid' : 'cards';
}

/** URLs a preview may load: web URLs, inline images and blobs. */
export function isPreviewable(url: string | undefined): url is string {
  return typeof url === 'string' && /^(https?:|data:image\/|blob:)/i.test(url);
}

const unique = (urls: (string | undefined)[]): string[] => [...new Set(urls.filter(isPreviewable))];

/**
 * What a hover preview or the lightbox shows as a picture, best first: the
 * full-size image when the item is one, then the stored thumbnail/poster.
 */
export function previewSources(item: MediaItem): string[] {
  return unique([item.kind === 'image' ? item.url : undefined, item.thumbnail]);
}

/** What a small tile shows, lightest first: the thumbnail, then the image itself. */
export function tileSources(item: MediaItem): string[] {
  return unique([item.thumbnail, item.kind === 'image' ? item.url : undefined]);
}

const PLAYABLE_MIME = /^video\/(mp4|webm)\b/i;
const GENERIC_MIME = /^(|application\/octet-stream|binary\/octet-stream)$/i;
const PLAYABLE_EXT = /\.(mp4|m4v|webm)$/i;

/**
 * Whether an extension page can play the item itself: a single direct MP4 or
 * WebM file. HLS/DASH manifests, V+A pairs (separate video and audio), site
 * pages and DRM never qualify. A URL that needs cookies or a Referer still
 * fails at load time; the caller then falls back to the poster.
 */
export function playableVideo(item: MediaItem): boolean {
  if (item.kind !== 'video' || item.streamType !== 'direct' || item.drm) return false;
  if (!/^https?:/i.test(item.url)) return false;
  const mime = (item.mime ?? '').split(';')[0].trim();
  if (PLAYABLE_MIME.test(mime)) return true;
  if (!GENERIC_MIME.test(mime)) return false;
  try {
    return PLAYABLE_EXT.test(new URL(item.url).pathname);
  } catch {
    return false;
  }
}

/** Shows a ▶ badge: something that plays, even when the preview cannot. */
export function isMotion(item: MediaItem): boolean {
  return item.kind === 'video' || item.kind === 'stream' || item.streamType === 'pair';
}

/** Scales (w × h) to fit inside (maxW × maxH), keeping the aspect ratio, never enlarging. */
export function fitBox(w: number | undefined, h: number | undefined, maxW: number, maxH: number): { width: number; height: number } {
  const bw = Math.max(1, Math.floor(maxW));
  const bh = Math.max(1, Math.floor(maxH));
  if (!w || !h || w <= 0 || h <= 0) {
    // Unknown size: a 16:9 box until the real one is known.
    const width = Math.min(bw, Math.round((bh * 16) / 9));
    return { width, height: Math.round((width * 9) / 16) };
  }
  const scale = Math.min(bw / w, bh / h, 1);
  return { width: Math.max(1, Math.round(w * scale)), height: Math.max(1, Math.round(h * scale)) };
}

/**
 * Places a (w × h) box near the pointer: below-right by default, flipped to
 * the other side when it would leave the viewport, and always kept inside it.
 */
export function placeNear(
  x: number,
  y: number,
  w: number,
  h: number,
  vw: number,
  vh: number,
  gap = 14,
  margin = 8,
): { left: number; top: number } {
  const clamp = (v: number, lo: number, hi: number): number => Math.max(lo, Math.min(v, Math.max(lo, hi)));
  let left = x + gap;
  if (left + w > vw - margin) left = x - gap - w;
  let top = y + gap;
  if (top + h > vh - margin) top = y - gap - h;
  return { left: Math.round(clamp(left, margin, vw - margin - w)), top: Math.round(clamp(top, margin, vh - margin - h)) };
}

/** Next/previous index, wrapping around; -1 for an empty list. */
export function stepIndex(index: number, delta: number, count: number): number {
  if (count <= 0) return -1;
  return (((index + delta) % count) + count) % count;
}

export type LightboxCommand = 'prev' | 'next' | 'close';

export function lightboxKey(key: string): LightboxCommand | undefined {
  if (key === 'ArrowLeft') return 'prev';
  if (key === 'ArrowRight') return 'next';
  if (key === 'Escape' || key === 'Esc') return 'close';
  return undefined;
}

/** The lightbox's position in a fixed snapshot of the list. */
export class LightboxNav<T extends { id: string }> {
  private list: T[] = [];
  index = -1;

  open(list: readonly T[], id: string): T | undefined {
    this.list = [...list];
    this.index = this.list.findIndex((x) => x.id === id);
    return this.current;
  }

  get current(): T | undefined {
    return this.index >= 0 ? this.list[this.index] : undefined;
  }

  get count(): number {
    return this.list.length;
  }

  step(delta: number): T | undefined {
    if (this.index < 0) return undefined;
    this.index = stepIndex(this.index, delta, this.list.length);
    return this.current;
  }

  close(): void {
    this.list = [];
    this.index = -1;
  }
}

/** The smallest surface an <img> needs for loadWithFallback (an HTMLImageElement in the UI). */
export interface ImageLike {
  src: string;
  removeAttribute(name: string): void;
  addEventListener(type: 'load' | 'error', listener: () => void): void;
  removeEventListener(type: 'load' | 'error', listener: () => void): void;
}

/**
 * Loads the first source that works: on an error (hotlink blocking, an
 * expired signed URL, a missing Referer) it moves to the next one. done gets
 * the URL that loaded, or undefined when none did. Returns a cancel function.
 */
export function loadWithFallback(img: ImageLike, sources: readonly string[], done?: (src: string | undefined) => void): () => void {
  let index = 0;
  let active = true;
  const cleanup = (): void => {
    active = false;
    img.removeEventListener('load', onLoad);
    img.removeEventListener('error', onError);
  };
  function onLoad(): void {
    if (!active) return;
    cleanup();
    done?.(sources[index]);
  }
  function onError(): void {
    if (!active) return;
    index += 1;
    if (index < sources.length) {
      img.src = sources[index];
      return;
    }
    cleanup();
    img.removeAttribute('src');
    done?.(undefined);
  }
  if (!sources.length) {
    active = false;
    img.removeAttribute('src');
    done?.(undefined);
    return () => undefined;
  }
  img.addEventListener('load', onLoad);
  img.addEventListener('error', onError);
  img.src = sources[0];
  return cleanup;
}

/**
 * Whether a request came from one of our own pages (popup, side panel,
 * downloads tab): the sniffer must not list our previews as new finds.
 */
export function fromOwnPages(initiator: string | undefined, extensionId: string): boolean {
  return !!initiator && initiator === `chrome-extension://${extensionId}`;
}

/** Session rule id; the static ruleset uses 1-3. */
export const PREVIEW_COOKIE_RULE_ID = 9001;

/** Removes the Cookie header from image/media requests our own pages make. */
export function previewCookieRule(extensionId: string): chrome.declarativeNetRequest.Rule {
  return {
    id: PREVIEW_COOKIE_RULE_ID,
    priority: 1,
    action: {
      type: 'modifyHeaders' as chrome.declarativeNetRequest.RuleActionType,
      requestHeaders: [{ header: 'cookie', operation: 'remove' as chrome.declarativeNetRequest.HeaderOperation }],
    },
    condition: {
      initiatorDomains: [extensionId],
      resourceTypes: ['image', 'media'] as chrome.declarativeNetRequest.ResourceType[],
    },
  };
}
