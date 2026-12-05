/**
 * Debug capture: the STRUCTURE of adapter JSON, never its content.
 *
 * Off by default (Settings > Site adapters). When on, every body an adapter
 * sees is reduced to a shape and kept in chrome.storage.local, so field names
 * can be checked against what the site really sends:
 *
 *   - object keys are kept, except ID-like keys (numbers, long hex/base64),
 *     which become "<id>";
 *   - strings become "str", or "url(host)" for URLs (the host only: no path,
 *     no query), or "xml(N chars)" for embedded manifests;
 *   - numbers, booleans and null become their type;
 *   - arrays become the merged shape of their first few elements;
 *   - the few enum-like fields that say what an object IS (__typename,
 *     media_type, product_type, type, content_type, quality, mimeType) keep
 *     their value, which is a type name, not personal data.
 *
 * No URLs paths, captions, names, IDs, tokens or cookies survive this.
 */

const KEEP_VALUE = new Set(['__typename', 'media_type', 'product_type', 'type', 'content_type', 'quality', 'mimeType', 'mime_type']);
const MAX_DEPTH = 32;
const ARRAY_SAMPLE = 3;

export type Shape = string | Shape[] | { [key: string]: Shape };

export function shapeKey(key: string): string {
  if (/^\d{4,}$/.test(key)) return '<id>';
  // A map keyed by user names, e-mail addresses or free text, not a field name.
  if (/[@.\s]/.test(key) || /[^ -~]/.test(key)) return '<key>';
  if (/^[A-Za-z0-9_-]{20,}$/.test(key) && /\d/.test(key) && /[A-Za-z]/.test(key)) return '<id>';
  if (key.length > 80) return '<long-key>';
  return key;
}

function shapeString(key: string, s: string): string {
  if (KEEP_VALUE.has(key) && s.length <= 40 && /^[\w./+ -]*$/.test(s)) return `=${s}`;
  const t = s.trimStart();
  if (t.startsWith('<?xml') || t.startsWith('<MPD')) return `xml(${s.length} chars)`;
  if (/^https?:\/\//i.test(s)) {
    try {
      return `url(${new URL(s).hostname})`;
    } catch {
      return 'url(?)';
    }
  }
  return 'str';
}

function merge(a: Shape, b: Shape): Shape {
  if (typeof a === 'string' || typeof b === 'string') {
    if (a === b) return a;
    if (typeof a === 'string' && typeof b === 'string') return a.split('|').includes(b) ? a : `${a}|${b}`;
    return typeof a === 'string' ? b : a;
  }
  if (Array.isArray(a) && Array.isArray(b)) return [merge(a[0] ?? 'empty', b[0] ?? 'empty')];
  if (!Array.isArray(a) && !Array.isArray(b)) {
    const out: { [key: string]: Shape } = { ...a };
    for (const [k, v] of Object.entries(b)) out[k] = k in out ? merge(out[k], v) : v;
    return out;
  }
  return a;
}

export function shapeOf(value: unknown, key = '', depth = 0): Shape {
  if (depth > MAX_DEPTH) return '…';
  if (value === null) return 'null';
  switch (typeof value) {
    case 'string':
      return shapeString(key, value);
    case 'number':
      return KEEP_VALUE.has(key) ? `=${value}` : 'num';
    case 'boolean':
      return 'bool';
    case 'object':
      break;
    default:
      return typeof value;
  }
  if (Array.isArray(value)) {
    if (!value.length) return ['empty'];
    let s: Shape = shapeOf(value[0], key, depth + 1);
    for (const v of value.slice(1, ARRAY_SAMPLE)) s = merge(s, shapeOf(v, key, depth + 1));
    return [s];
  }
  const out: { [key: string]: Shape } = {};
  for (const [k, v] of Object.entries(value as Record<string, unknown>)) {
    const sk = shapeKey(k);
    const s = shapeOf(v, k, depth + 1);
    out[sk] = sk in out ? merge(out[sk], s) : s;
  }
  return out;
}

export interface CaptureEntry {
  site: string;
  /** Request path with digits masked, or "embedded:<page kind>". */
  source: string;
  at: string;
  /** How many media the adapter found in it: 0 points at a renamed field. */
  found: number;
  shape: Shape;
}

/** Page kinds that may stay in an "embedded:" source: they say what the page is, not whose. */
const PAGE_KINDS = new Set(['reel', 'reels', 'p', 'tv', 'stories', 'watch', 'videos', 'video', 'share', 'groups', 'photo', 'photos', 'posts', 'permalink.php', 'story.php', 'status', 'explore', 'live', 'search']);
/** API path segments followed by a user name. */
const NAME_AFTER = new Set(['user', 'users', 'username', 'usernames', 'profile', 'profiles', 'u', 'people', 'friends', 'highlights']);

/**
 * /api/v1/feed/reels_media/123/ -> /api/v1/feed/reels_media/<n>/ ; no query or
 * fragment; user names (after "user/", "profile/", ... or with "@" or ".") ->
 * <name>; embedded pages keep only their kind ("embedded:/reel/…").
 */
export function maskSource(path: string): string {
  const embedded = path.startsWith('embedded:');
  const bare = (embedded ? path.slice('embedded:'.length) : path).replace(/[?#][\s\S]*$/, '');
  if (embedded) {
    const segs = bare.split('/').filter(Boolean);
    if (!segs.length) return 'embedded:/';
    const kind = segs.find((seg) => PAGE_KINDS.has(seg.toLowerCase()));
    return `embedded:/${kind ?? '<page>'}/…`;
  }
  const segs = bare.split('/');
  return segs
    .map((seg, i) => {
      if (!seg) return seg;
      if (i > 0 && NAME_AFTER.has(segs[i - 1].toLowerCase())) return '<name>';
      if (/^[A-Za-z0-9_-]{20,}$/.test(seg)) return '<id>';
      if (/[@]/.test(seg) || (/\./.test(seg) && !/\.(php|json|js)$/i.test(seg))) return '<name>';
      return seg.replace(/\d{3,}/g, '<n>');
    })
    .join('/');
}

export const CAPTURE_KEY = 'adapterCapture';
export const CAPTURE_MAX_ENTRIES = 60;
export const CAPTURE_MAX_CHARS = 3_000_000;

/** Adds an entry, dropping the oldest ones past the limits. */
export function appendCapture(list: CaptureEntry[], entry: CaptureEntry): CaptureEntry[] {
  const out = [...list, entry];
  while (out.length > CAPTURE_MAX_ENTRIES) out.shift();
  while (out.length > 1 && JSON.stringify(out).length > CAPTURE_MAX_CHARS) out.shift();
  return out;
}
