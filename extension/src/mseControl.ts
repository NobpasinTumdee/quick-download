/**
 * Service-worker side of the experimental MSE recorder.
 *
 * Arm (user, one tab) -> the page script and relay are registered for that
 * tab's site only, and the tab reloads so they run from document_start. The
 * relay asks "mseHello"; only the armed tab records. Save -> the relay's plan
 * (tracks), record.begin on the host, the pieces (relay -> here -> host),
 * record.finish (a normal job). Stop, Save, or closing the tab disarms:
 * the scripts are unregistered.
 */

import type { HostReply } from './types.js';

export const MSE_SCRIPT_IDS = ['qd-mse-page', 'qd-mse-relay'];
const ARMED_KEY = 'mseArmed';

export interface MseArmed {
  tabId: number;
  origin: string;
}

export interface MseStatus {
  state?: string;
  drm?: boolean;
  full?: boolean;
  total?: number;
  tracks?: { mime: string; bytes: number }[];
}

export interface MseDeps {
  request: (type: string, fields: Record<string, unknown>) => Promise<HostReply<Record<string, unknown>>>;
  hold: (reason: string) => void;
  release: (reason: string) => void;
  enabled: () => Promise<boolean>;
  text: (key: string) => string;
}

export type MseMessage =
  | { kind: 'mseArm'; tabId: number }
  | { kind: 'mseDisarm' }
  | { kind: 'mseState' }
  | { kind: 'mseSave' }
  | { kind: 'mseHello' }
  | { kind: 'mseStatus'; status: MseStatus }
  | { kind: 'mseChunk'; recId: string; track: number; seq: number; data: string };

/** The http(s) origin of a page, or undefined. */
export function originOf(url: string | undefined): string | undefined {
  try {
    const u = new URL(url ?? '');
    return u.protocol === 'http:' || u.protocol === 'https:' ? u.origin : undefined;
  } catch {
    return undefined;
  }
}

export function createMseControl(deps: MseDeps) {
  let status: MseStatus | undefined;
  /** The recording being sent to the host, so chunks can be checked against it. */
  let sending: { recId: string; tabId: number } | undefined;

  const armed = async (): Promise<MseArmed | undefined> =>
    ((await chrome.storage.session.get(ARMED_KEY))[ARMED_KEY] as MseArmed | undefined) ?? undefined;

  async function unregister(): Promise<void> {
    try {
      await chrome.scripting.unregisterContentScripts({ ids: MSE_SCRIPT_IDS });
    } catch {
      // Not registered.
    }
  }

  async function disarm(): Promise<void> {
    const a = await armed();
    await unregister();
    await chrome.storage.session.remove(ARMED_KEY);
    status = undefined;
    if (a) await chrome.tabs.sendMessage(a.tabId, { kind: 'mseOff' }, { frameId: 0 }).catch(() => undefined);
  }

  async function arm(tabId: number): Promise<Record<string, unknown>> {
    if (!(await deps.enabled())) return { ok: false, error: deps.text('mseDisabled') };
    const tab = await chrome.tabs.get(tabId);
    const origin = originOf(tab.url);
    if (!origin) return { ok: false, error: deps.text('mseBadPage') };
    await disarm();
    const matches = [`${origin}/*`];
    await chrome.scripting.registerContentScripts([
      { id: MSE_SCRIPT_IDS[0], matches, js: ['js/mse-recorder.js'], world: 'MAIN', runAt: 'document_start', allFrames: false, persistAcrossSessions: false },
      { id: MSE_SCRIPT_IDS[1], matches, js: ['js/mse-relay.js'], runAt: 'document_start', allFrames: false, persistAcrossSessions: false },
    ]);
    await chrome.storage.session.set({ [ARMED_KEY]: { tabId, origin } satisfies MseArmed });
    await chrome.tabs.reload(tabId);
    return { ok: true };
  }

  async function save(): Promise<Record<string, unknown>> {
    const a = await armed();
    if (!a) return { ok: false, error: deps.text('mseNotArmed') };
    const tab = await chrome.tabs.get(a.tabId).catch(() => undefined);
    if (!tab || originOf(tab.url) !== a.origin) return { ok: false, error: deps.text('mseNotArmed') };
    const plan = (await chrome.tabs.sendMessage(a.tabId, { kind: 'msePlan' }, { frameId: 0 }).catch(() => undefined)) as
      | { ok?: boolean; drm?: boolean; tracks?: { mime: string; bytes: number }[]; error?: string }
      | undefined;
    if (plan?.drm) return { ok: false, errorCode: 'drm', error: deps.text('errDrm') };
    const tracks = plan?.tracks ?? [];
    if (!plan?.ok || tracks.length === 0) return { ok: false, error: deps.text('mseNothing') };

    deps.hold('record');
    try {
      const begin = await deps.request('record.begin', {
        request: { url: tab.url, title: tab.title ?? '' },
        tracks: tracks.map((t) => t.mime),
      });
      const recId = begin.ok ? String(begin.data?.recId ?? '') : '';
      if (!recId) return { ok: false, error: begin.error ?? 'record.begin failed' };
      sending = { recId, tabId: a.tabId };
      const exp = (await chrome.tabs.sendMessage(a.tabId, { kind: 'mseExport', recId }, { frameId: 0 }).catch((e: Error) => ({
        ok: false,
        error: e.message,
      }))) as { ok?: boolean; error?: string };
      sending = undefined;
      if (!exp?.ok) {
        await deps.request('record.abort', { recId });
        return { ok: false, error: exp?.error === 'drm' ? deps.text('errDrm') : (exp?.error ?? 'export failed') };
      }
      const fin = await deps.request('record.finish', { recId });
      if (!fin.ok) return { ok: false, error: fin.error };
      await disarm();
      return { ok: true, jobId: fin.data?.jobId };
    } finally {
      sending = undefined;
      deps.release('record');
    }
  }

  async function handle(message: MseMessage, sender: chrome.runtime.MessageSender): Promise<unknown> {
    const fromTab = sender.tab?.id;
    switch (message.kind) {
      case 'mseArm':
        return arm(message.tabId);
      case 'mseDisarm':
        await disarm();
        return { ok: true };
      case 'mseState': {
        const a = await armed();
        return { ok: true, armed: a ?? null, status: a ? (status ?? null) : null };
      }
      case 'mseSave':
        return save();
      case 'mseHello': {
        const a = await armed();
        const record = !!a && fromTab === a.tabId && sender.frameId === 0 && originOf(sender.url) === a.origin;
        if (record) status = undefined;
        return { record };
      }
      case 'mseStatus': {
        const a = await armed();
        if (a && fromTab === a.tabId && sender.frameId === 0) status = message.status;
        return { ok: true };
      }
      case 'mseChunk': {
        if (!sending || fromTab !== sending.tabId || message.recId !== sending.recId) return { ok: false, error: 'no recording is being saved' };
        const res = await deps.request('record.chunk', { recId: message.recId, track: message.track, seq: message.seq, data: message.data });
        return { ok: res.ok, error: res.error };
      }
    }
    return { ok: false, error: 'unknown message' };
  }

  /** The armed tab closed: drop everything. */
  async function tabClosed(tabId: number): Promise<void> {
    if ((await armed())?.tabId === tabId) await disarm();
  }

  return { handle, tabClosed, disarm };
}

export function isMseMessage(message: { kind?: unknown } | undefined): message is MseMessage {
  return typeof message?.kind === 'string' && /^mse[A-Z]/.test(message.kind);
}
