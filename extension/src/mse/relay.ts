/**
 * Isolated-world relay for the MSE recorder (experimental). Registered only
 * together with recorder.js, for the site of the tab the user armed.
 *
 *   - asks the service worker whether this tab is the armed one, and arms or
 *     switches off the page recorder accordingly;
 *   - forwards the recorder's status;
 *   - on Save, pulls the recorded pieces one at a time and sends them to the
 *     service worker, which passes them to the host.
 *
 * The build wraps this file in an IIFE; it has no imports or exports.
 */

const RELAY_TAG = '__qd_mse_v1';

interface RelayPlanTrack {
  track: number;
  mime: string;
  bytes: number;
  pieces: number;
}

const relayWaiters = new Map<string, (data: Record<string, unknown>) => void>();

function relayToPage(msg: Record<string, unknown>): void {
  window.postMessage({ tag: RELAY_TAG, from: 'relay', ...msg }, location.origin);
}

function relayAwait(key: string, send: Record<string, unknown>, ms = 30_000): Promise<Record<string, unknown>> {
  return new Promise((resolve, reject) => {
    const timer = setTimeout(() => {
      relayWaiters.delete(key);
      reject(new Error('the page did not answer'));
    }, ms);
    relayWaiters.set(key, (data) => {
      clearTimeout(timer);
      relayWaiters.delete(key);
      resolve(data);
    });
    relayToPage(send);
  });
}

function relayBase64(buf: ArrayBuffer): string {
  const bytes = new Uint8Array(buf);
  let s = '';
  for (let i = 0; i < bytes.length; i += 0x8000) {
    s += String.fromCharCode(...bytes.subarray(i, i + 0x8000));
  }
  return btoa(s);
}

window.addEventListener('message', (ev: MessageEvent) => {
  const d = ev.data as { tag?: string; from?: string; type?: string; track?: number; seq?: number; status?: unknown } | null;
  if (ev.source !== window || !d || d.tag !== RELAY_TAG || d.from !== 'page') return;
  if (d.type === 'status') {
    void chrome.runtime.sendMessage({ kind: 'mseStatus', status: d.status }).catch(() => undefined);
    return;
  }
  const key = d.type === 'piece' ? `piece:${d.track}:${d.seq}` : String(d.type);
  relayWaiters.get(key)?.(d as Record<string, unknown>);
});

chrome.runtime.onMessage.addListener((message: { kind?: string; recId?: string }, _sender, sendResponse) => {
  if (message?.kind === 'msePlan') {
    relayAwait('plan', { type: 'plan' })
      .then((plan) => sendResponse({ ok: true, drm: plan.drm === true, tracks: plan.tracks as RelayPlanTrack[] }))
      .catch((err: Error) => sendResponse({ ok: false, error: err.message }));
    return true;
  }
  if (message?.kind === 'mseExport' && message.recId) {
    const recId = message.recId;
    void (async () => {
      const plan = await relayAwait('plan', { type: 'plan' });
      const tracks = (plan.tracks as RelayPlanTrack[] | undefined) ?? [];
      if (plan.drm === true) throw new Error('drm');
      for (const t of tracks) {
        for (let seq = 0; seq < t.pieces; seq++) {
          const piece = await relayAwait(`piece:${t.track}:${seq}`, { type: 'pull', track: t.track, seq });
          if (!(piece.data instanceof ArrayBuffer)) throw new Error('a recorded piece is missing');
          const res = (await chrome.runtime.sendMessage({
            kind: 'mseChunk',
            recId,
            track: t.track,
            seq,
            data: relayBase64(piece.data),
          })) as { ok?: boolean; error?: string } | undefined;
          if (!res?.ok) throw new Error(res?.error ?? 'the engine refused a piece');
        }
      }
    })()
      .then(() => sendResponse({ ok: true }))
      .catch((err: Error) => sendResponse({ ok: false, error: err.message }));
    return true;
  }
  if (message?.kind === 'mseOff') {
    relayToPage({ type: 'off' });
    sendResponse({ ok: true });
  }
  return false;
});

// Is this the tab the user armed? Only then does the page recorder keep data.
void chrome.runtime
  .sendMessage({ kind: 'mseHello' })
  .then((res: { record?: boolean } | undefined) => relayToPage({ type: res?.record ? 'arm' : 'off' }))
  .catch(() => relayToPage({ type: 'off' }));
