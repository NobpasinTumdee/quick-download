// The experimental MSE recorder, run in a fake page (vm) against fake
// MediaSource/SourceBuffer objects.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import vm from 'node:vm';

const SCRIPT = fs.readFileSync(new URL('../dist/js/mse-recorder.js', import.meta.url), 'utf8');
const TAG = '__qd_mse_v1';

function page() {
  const listeners = { message: [], encrypted: [] };
  const posted = [];
  const appended = [];
  class SourceBuffer {
    appendBuffer(data) {
      appended.push(data);
    }
  }
  class MediaSource {
    addSourceBuffer() {
      return new SourceBuffer();
    }
  }
  class HTMLMediaElement {
    setMediaKeys() {
      return Promise.resolve();
    }
  }
  const win = {
    MediaSource,
    SourceBuffer,
    HTMLMediaElement,
    navigator: { requestMediaKeySystemAccess: () => Promise.resolve('access') },
    document: { addEventListener: (t, fn) => listeners[t]?.push(fn) },
    location: { origin: 'https://video.example' },
    addEventListener: (t, fn) => listeners[t]?.push(fn),
    postMessage: (msg) => posted.push(msg),
    setTimeout: (fn) => (fn(), 1),
    Uint8Array,
    ArrayBuffer,
    DataView,
    Number,
    String,
    Map,
    Set,
  };
  win.window = win;
  vm.createContext(win);
  vm.runInContext(SCRIPT, win);
  // Inside the context, window is the context's global proxy, not win itself.
  const self = vm.runInContext('window', win);
  const send = (msg) => {
    for (const fn of listeners.message) fn({ source: self, data: { tag: TAG, from: 'relay', ...msg } });
  };
  // Objects from the vm realm are copied into this realm for deepEqual (pieces
  // keep their ArrayBuffer).
  const last = (type) => {
    const m = posted.filter((x) => x.type === type).at(-1);
    return type === 'piece' ? m : JSON.parse(JSON.stringify(m ?? null));
  };
  return { win, send, last, posted, appended, listeners };
}

function box(type, payload = 8, fill = 0) {
  const b = new Uint8Array(8 + payload).fill(fill);
  new DataView(b.buffer).setUint32(0, b.length);
  for (let i = 0; i < 4; i++) b[4 + i] = type.charCodeAt(i);
  return b;
}
const cat = (...parts) => {
  const out = new Uint8Array(parts.reduce((n, p) => n + p.length, 0));
  let at = 0;
  for (const p of parts) {
    out.set(p, at);
    at += p.length;
  }
  return out;
};

test('records each SourceBuffer as a track: init once, fragments in order, duplicates dropped', () => {
  const p = page();
  const ms = new p.win.MediaSource();
  const v = ms.addSourceBuffer('video/mp4; codecs="avc1.64001f"');
  const a = ms.addSourceBuffer('audio/mp4; codecs="mp4a.40.2"');
  p.send({ type: 'arm' });

  const vInit = cat(box('ftyp'), box('moov', 32));
  const f1 = cat(box('moof', 16, 1), box('mdat', 100, 1));
  const f2 = cat(box('moof', 16, 2), box('mdat', 100, 2));
  v.appendBuffer(vInit.buffer);
  v.appendBuffer(f1);
  v.appendBuffer(f1); // re-buffered after a seek
  v.appendBuffer(f2);
  // Audio: init and first fragment in one append.
  const aInit = cat(box('ftyp'), box('moov', 16, 7));
  const af = cat(box('moof', 16, 9), box('mdat', 50, 9));
  a.appendBuffer(cat(aInit, af));
  assert.equal(p.appended.length, 5, 'every append still reaches the real SourceBuffer');

  p.send({ type: 'plan' });
  const plan = p.last('plan');
  assert.equal(plan.drm, false);
  assert.deepEqual(
    plan.tracks.map((t) => [t.mime.split(';')[0], t.bytes, t.pieces]),
    [
      ['video/mp4', vInit.length + f1.length + f2.length, 1],
      ['audio/mp4', aInit.length + af.length, 1],
    ],
  );
  p.send({ type: 'pull', track: 0, seq: 0 });
  assert.deepEqual(new Uint8Array(p.last('piece').data), cat(vInit, f1, f2));
  p.send({ type: 'pull', track: 1, seq: 0 });
  assert.deepEqual(new Uint8Array(p.last('piece').data), cat(aInit, af));
});

test('a quality switch starts a new rendition; Save takes the larger one', () => {
  const p = page();
  const v = new p.win.MediaSource().addSourceBuffer('video/mp4');
  p.send({ type: 'arm' });
  const low = cat(box('ftyp'), box('moov', 8, 1));
  const high = cat(box('ftyp'), box('moov', 8, 2));
  v.appendBuffer(low);
  v.appendBuffer(cat(box('moof'), box('mdat', 10, 1)));
  v.appendBuffer(high);
  const big = cat(box('moof'), box('mdat', 500, 3));
  v.appendBuffer(big);
  p.send({ type: 'plan' });
  p.send({ type: 'pull', track: 0, seq: 0 });
  assert.deepEqual(new Uint8Array(p.last('piece').data), cat(high, big));
});

test('WebM: EBML header up to the first Cluster is the init', () => {
  const p = page();
  const v = new p.win.MediaSource().addSourceBuffer('video/webm; codecs="vp9"');
  p.send({ type: 'arm' });
  const init = Uint8Array.from([0x1a, 0x45, 0xdf, 0xa3, 1, 2, 3]);
  const cluster = Uint8Array.from([0x1f, 0x43, 0xb6, 0x75, 9, 9, 9]);
  v.appendBuffer(cat(init, cluster));
  p.send({ type: 'plan' });
  assert.equal(p.last('plan').tracks[0].bytes, init.length + cluster.length);
});

test('DRM (EME) stops the recording and drops what it had', () => {
  const p = page();
  const v = new p.win.MediaSource().addSourceBuffer('video/mp4');
  p.send({ type: 'arm' });
  v.appendBuffer(cat(box('ftyp'), box('moov'), box('moof'), box('mdat', 20)));
  p.win.navigator.requestMediaKeySystemAccess('com.widevine.alpha', []);
  assert.equal(p.last('status').status.drm, true);
  v.appendBuffer(cat(box('moof'), box('mdat', 20, 5)));
  p.send({ type: 'plan' });
  assert.equal(p.last('plan').drm, true);
  assert.deepEqual(p.last('plan').tracks, []);
  p.send({ type: 'pull', track: 0, seq: 0 });
  assert.equal(p.last('piece').data, null);
});

test('setMediaKeys and the encrypted event also count as DRM', () => {
  const p = page();
  new p.win.HTMLMediaElement().setMediaKeys({});
  assert.equal(p.last('status').status.drm, true);
  const q = page();
  for (const fn of q.listeners.encrypted) fn({});
  assert.equal(q.last('status').status.drm, true);
});

test('a tab that is not the armed one keeps nothing', () => {
  const p = page();
  const v = new p.win.MediaSource().addSourceBuffer('video/mp4');
  p.send({ type: 'off' });
  v.appendBuffer(cat(box('ftyp'), box('moov'), box('moof'), box('mdat', 20)));
  p.send({ type: 'plan' });
  assert.deepEqual(p.last('plan').tracks, []);
});

test('messages from anywhere but the page window itself are ignored', () => {
  const p = page();
  const v = new p.win.MediaSource().addSourceBuffer('video/mp4');
  for (const fn of p.listeners.message) fn({ source: {}, data: { tag: TAG, from: 'relay', type: 'off' } });
  p.send({ type: 'arm' });
  v.appendBuffer(cat(box('ftyp'), box('moov'), box('moof'), box('mdat', 20)));
  p.send({ type: 'plan' });
  assert.equal(p.last('plan').tracks.length, 1);
});

test('recorder control helpers', async () => {
  const { originOf, isMseMessage } = await import('../dist/js/mseControl.js');
  assert.equal(originOf('https://video.example/watch?v=1'), 'https://video.example');
  assert.equal(originOf('chrome://extensions'), undefined);
  assert.equal(originOf('file:///c:/x.html'), undefined);
  assert.equal(isMseMessage({ kind: 'mseSave' }), true);
  assert.equal(isMseMessage({ kind: 'list' }), false);
  assert.equal(isMseMessage({ kind: 'msexyz' }), false);
});

test('live streams and phases have their own UI text', async () => {
  const { errorKey, phaseKey } = await import('../dist/js/jobView.js');
  assert.equal(errorKey({ errorCode: 'live' }), 'errLive');
  assert.equal(phaseKey('preparing'), 'phase_preparing');
  assert.equal(phaseKey('downloading segments'), 'phase_segments');
  assert.equal(phaseKey('something new'), undefined);
  const en = JSON.parse(fs.readFileSync(new URL('../_locales/en/messages.json', import.meta.url), 'utf8'));
  const th = JSON.parse(fs.readFileSync(new URL('../_locales/th/messages.json', import.meta.url), 'utf8'));
  for (const key of ['errLive', 'phase_preparing', 'mseTitle', 'mseSave', 'settingMse']) {
    assert.ok(en[key]?.message && th[key]?.message, key);
  }
});
