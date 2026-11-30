/**
 * MSE recorder: EXPERIMENTAL, off unless the user enables it in Settings and
 * then presses "Record" for one tab. It is registered (MAIN world,
 * document_start) only for that tab's site, for as long as the recording
 * lasts, and records only in the tab the extension armed.
 *
 * It copies what the page's player appends to its SourceBuffers, one track
 * per SourceBuffer, and hands the bytes over when the user presses Save.
 * Nothing leaves the page until then, and nothing at all is recorded on a page
 * that uses Encrypted Media Extensions: DRM is reported, never worked around.
 *
 * The build wraps this file in an IIFE; it has no imports or exports.
 */

const MSE_TAG = '__qd_mse_v1';
/** Stop recording past this much (the page holds a copy in memory). */
const MSE_MAX_BYTES = 1536 * 1024 * 1024;
/** Until the extension says this tab is the one, keep at most this much. */
const MSE_PREARM_BYTES = 64 * 1024 * 1024;
const MSE_PIECE_BYTES = 4 * 1024 * 1024;

interface MseGroup {
  init: Uint8Array | null;
  initKey: string;
  parts: Uint8Array[];
  bytes: number;
  keys: Set<string>;
}

interface MseTrack {
  id: number;
  mime: string;
  groups: MseGroup[];
  cur: MseGroup | null;
}

interface MsePlanTrack {
  track: number;
  mime: string;
  bytes: number;
  pieces: number;
}

let mseState: 'pending' | 'armed' | 'off' = 'pending';
let mseDrm = false;
let mseFull = false;
let mseTotal = 0;
const mseTracks = new Map<SourceBuffer, MseTrack>();
const mseList: MseTrack[] = [];
/** Pieces of the export in progress: per track, lists of parts. */
let msePlan: { track: MseTrack; group: MseGroup; pieces: Uint8Array[][] }[] = [];

function mseKey(b: Uint8Array): string {
  // FNV-1a over the length and up to 512 bytes from each end: enough to tell
  // a re-appended segment (players re-buffer after a seek) from a new one.
  let h = 0x811c9dc5 ^ b.length;
  const step = (x: number): void => {
    h ^= x;
    h = Math.imul(h, 0x01000193) >>> 0;
  };
  const n = Math.min(512, b.length);
  for (let i = 0; i < n; i++) step(b[i]);
  for (let i = Math.max(n, b.length - 512); i < b.length; i++) step(b[i]);
  return `${b.length}:${h.toString(36)}`;
}

function mseBoxType(b: Uint8Array, at: number): string {
  return String.fromCharCode(b[at + 4], b[at + 5], b[at + 6], b[at + 7]);
}

/** Splits an append into its initialization part and its media part. */
function mseSplit(b: Uint8Array): { init: Uint8Array | null; media: Uint8Array } {
  // WebM: EBML header ... Tracks, then the first Cluster (1F 43 B6 75).
  if (b.length >= 4 && b[0] === 0x1a && b[1] === 0x45 && b[2] === 0xdf && b[3] === 0xa3) {
    for (let i = 4; i + 3 < b.length; i++) {
      if (b[i] === 0x1f && b[i + 1] === 0x43 && b[i + 2] === 0xb6 && b[i + 3] === 0x75) {
        return { init: b.subarray(0, i), media: b.subarray(i) };
      }
    }
    return { init: b, media: b.subarray(b.length) };
  }
  // ISO BMFF: top-level boxes; ftyp/moov is the init, moof/mdat... the media.
  let at = 0;
  let sawInit = false;
  while (at + 8 <= b.length) {
    const type = mseBoxType(b, at);
    if (!/^[a-z0-9 ]{4}$/i.test(type)) break;
    if (type === 'ftyp' || type === 'moov') sawInit = true;
    else if (['moof', 'styp', 'sidx', 'emsg', 'prft', 'mdat'].includes(type)) {
      return sawInit ? { init: b.subarray(0, at), media: b.subarray(at) } : { init: null, media: b };
    }
    let size = ((b[at] << 24) >>> 0) + (b[at + 1] << 16) + (b[at + 2] << 8) + b[at + 3];
    if (size === 1 && at + 16 <= b.length) {
      size = Number(new DataView(b.buffer, b.byteOffset + at + 8, 8).getBigUint64(0));
    }
    if (size < 8) break;
    at += size;
  }
  return sawInit ? { init: b, media: b.subarray(b.length) } : { init: null, media: b };
}

function mseTrackFor(sb: SourceBuffer, mime = ''): MseTrack {
  let t = mseTracks.get(sb);
  if (!t) {
    t = { id: mseList.length, mime, groups: [], cur: null };
    mseTracks.set(sb, t);
    mseList.push(t);
  }
  return t;
}

function mseClear(): void {
  for (const t of mseList) {
    t.groups = [];
    t.cur = null;
  }
  msePlan = [];
  mseTotal = 0;
}

function mseRecord(sb: SourceBuffer, data: BufferSource): void {
  if (mseState === 'off' || mseDrm) return;
  const view =
    data instanceof ArrayBuffer
      ? new Uint8Array(data)
      : new Uint8Array(data.buffer as ArrayBuffer, data.byteOffset, data.byteLength);
  const t = mseTrackFor(sb);
  const { init, media } = mseSplit(view);
  if (init && init.length) {
    const key = mseKey(init);
    if (!t.cur || t.cur.initKey !== key) {
      // A new init: a quality switch. Each rendition is kept apart; Save takes
      // the one with the most data.
      const existing = t.groups.find((g) => g.initKey === key);
      t.cur = existing ?? { init: init.slice(), initKey: key, parts: [], bytes: 0, keys: new Set() };
      if (!existing) t.groups.push(t.cur);
    }
  }
  if (!media.length) return;
  if (!t.cur) {
    t.cur = { init: null, initKey: '', parts: [], bytes: 0, keys: new Set() };
    t.groups.push(t.cur);
  }
  const limit = mseState === 'armed' ? MSE_MAX_BYTES : MSE_PREARM_BYTES;
  if (mseTotal + media.length > limit) {
    if (mseState === 'armed') mseFull = true;
    return;
  }
  const key = mseKey(media);
  if (t.cur.keys.has(key)) return;
  t.cur.keys.add(key);
  t.cur.parts.push(media.slice());
  t.cur.bytes += media.length;
  mseTotal += media.length;
  mseStatusSoon();
}

function mseBest(t: MseTrack): MseGroup | undefined {
  return t.groups.filter((g) => g.bytes > 0).sort((a, b) => b.bytes - a.bytes)[0];
}

function mseStatus(): Record<string, unknown> {
  return {
    state: mseState,
    drm: mseDrm,
    full: mseFull,
    total: mseTotal,
    tracks: mseList.map((t) => ({ mime: t.mime, bytes: mseBest(t)?.bytes ?? 0 })),
  };
}

function msePost(msg: Record<string, unknown>, transfer: Transferable[] = []): void {
  window.postMessage({ tag: MSE_TAG, from: 'page', ...msg }, location.origin, transfer);
}

let mseStatusTimer: number | undefined;
function mseStatusSoon(): void {
  if (mseStatusTimer !== undefined) return;
  mseStatusTimer = setTimeout(() => {
    mseStatusTimer = undefined;
    msePost({ type: 'status', status: mseStatus() });
  }, 1000) as unknown as number;
}

function mseMarkDrm(): void {
  if (mseDrm) return;
  mseDrm = true;
  mseClear();
  msePost({ type: 'status', status: mseStatus() });
}

function mseMakePlan(): MsePlanTrack[] {
  msePlan = [];
  for (const t of mseList) {
    const g = mseBest(t);
    if (!g) continue;
    const pieces: Uint8Array[][] = [];
    let cur: Uint8Array[] = g.init ? [g.init] : [];
    let size = g.init?.length ?? 0;
    for (const p of g.parts) {
      cur.push(p);
      size += p.length;
      if (size >= MSE_PIECE_BYTES) {
        pieces.push(cur);
        cur = [];
        size = 0;
      }
    }
    if (cur.length) pieces.push(cur);
    msePlan.push({ track: t, group: g, pieces });
  }
  return msePlan.map((p, i) => ({
    track: i,
    mime: p.track.mime,
    bytes: p.group.bytes + (p.group.init?.length ?? 0),
    pieces: p.pieces.length,
  }));
}

function msePiece(track: number, seq: number): ArrayBuffer | undefined {
  const parts = msePlan[track]?.pieces[seq];
  if (!parts) return undefined;
  const out = new Uint8Array(parts.reduce((n, p) => n + p.length, 0));
  let at = 0;
  for (const p of parts) {
    out.set(p, at);
    at += p.length;
  }
  return out.buffer;
}

// ---------------------------------------------------------------- hooks

(() => {
  const MS = window.MediaSource as (typeof MediaSource & { prototype: MediaSource }) | undefined;
  const SB = window.SourceBuffer as (typeof SourceBuffer & { prototype: SourceBuffer }) | undefined;
  if (!MS || !SB) return;

  const addSourceBuffer = MS.prototype.addSourceBuffer;
  MS.prototype.addSourceBuffer = function (this: MediaSource, type: string): SourceBuffer {
    const sb = addSourceBuffer.call(this, type);
    mseTrackFor(sb, String(type));
    return sb;
  };

  const appendBuffer = SB.prototype.appendBuffer;
  SB.prototype.appendBuffer = function (this: SourceBuffer, data: BufferSource): void {
    try {
      mseRecord(this, data);
    } catch {
      // Recording must never break playback.
    }
    return appendBuffer.call(this, data);
  };

  // Encrypted Media Extensions in use: DRM. Stop and drop everything.
  const nav = navigator as unknown as { requestMediaKeySystemAccess?: (...a: unknown[]) => Promise<unknown> };
  if (typeof nav.requestMediaKeySystemAccess === 'function') {
    const request = nav.requestMediaKeySystemAccess;
    nav.requestMediaKeySystemAccess = function (this: unknown, ...args: unknown[]) {
      mseMarkDrm();
      return request.apply(this, args);
    };
  }
  const HME = window.HTMLMediaElement?.prototype as (HTMLMediaElement & { setMediaKeys?: (k: unknown) => Promise<void> }) | undefined;
  if (HME && typeof HME.setMediaKeys === 'function') {
    const setMediaKeys = HME.setMediaKeys;
    HME.setMediaKeys = function (this: HTMLMediaElement, keys: unknown) {
      if (keys) mseMarkDrm();
      return setMediaKeys.call(this, keys);
    };
  }
  document.addEventListener('encrypted', mseMarkDrm, true);

  window.addEventListener('message', (ev: MessageEvent) => {
    const d = ev.data as { tag?: string; from?: string; type?: string; track?: number; seq?: number } | null;
    if (ev.source !== window || !d || d.tag !== MSE_TAG || d.from !== 'relay') return;
    switch (d.type) {
      case 'arm':
        if (mseState === 'pending') mseState = 'armed';
        msePost({ type: 'status', status: mseStatus() });
        break;
      case 'off':
        mseState = 'off';
        mseClear();
        break;
      case 'status':
        msePost({ type: 'status', status: mseStatus() });
        break;
      case 'plan':
        msePost({ type: 'plan', drm: mseDrm, tracks: mseDrm ? [] : mseMakePlan() });
        break;
      case 'pull': {
        const buf = mseDrm ? undefined : msePiece(Number(d.track), Number(d.seq));
        msePost({ type: 'piece', track: d.track, seq: d.seq, data: buf ?? null }, buf ? [buf] : []);
        break;
      }
    }
  });
})();
