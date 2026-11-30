/**
 * The connection to qd-host, owned by the service worker.
 *
 * One chrome.runtime.connectNative port carries everything: requests with
 * replies matched by id, and the snapshots the host pushes on its own.
 *
 * What the Phase 1 spike measured decides how this behaves:
 *
 *   - While the port is open, Chrome keeps this service worker alive, even
 *     with no traffic at all. So nothing here sends keep-alive pings.
 *   - When the port closes, the host gets EOF, stops its jobs as
 *     "interrupted" (keeping their partial data) and exits. So the port must
 *     stay open while anything is downloading, and closing it is how the
 *     host is told to go away.
 *
 * Hence holds: named reasons to stay connected ('jobs' while the engine is
 * working, 'ui' while a download UI is open, 'rpc' while a request is in
 * flight). The port closes a short while after the last one is released, so
 * an idle browser leaves no host process and lets the worker sleep.
 */

import {
  PROTOCOL_VERSION,
  type HelloInfo,
  type HostReply,
  type HostStatus,
  type JobProgress,
} from './types.js';

/** The slice of chrome.runtime.Port we use, so tests can supply a fake. */
export interface PortLike {
  postMessage(message: unknown): void;
  disconnect(): void;
  onMessage: { addListener(fn: (message: unknown) => void): void };
  onDisconnect: { addListener(fn: () => void): void };
}

export interface HostClientOptions {
  /** Opens the port: chrome.runtime.connectNative(NATIVE_HOST). */
  connect: () => PortLike;
  /** Why the last port closed (chrome.runtime.lastError), if Chrome said. */
  lastError?: () => string | undefined;
  /** Extra fields for the hello message (cleanupDays, extVersion). */
  helloFields?: () => Promise<Record<string, unknown>> | Record<string, unknown>;
  onSnapshot: (jobs: JobProgress[]) => void;
  onStatus?: (status: HostStatus) => void;
  /** Other host events ("update", "updated"). */
  onEvent?: (name: string, data: unknown) => void;
  setTimer?: (fn: () => void, ms: number) => number;
  clearTimer?: (handle: number) => void;
  requestTimeoutMs?: number;
}

/** How long the port lingers after the last hold, so bursts reuse it. */
export const IDLE_LINGER_MS = 20_000;
export const REQUEST_TIMEOUT_MS = 30_000;
const RECONNECT_MIN_MS = 1_000;
const RECONNECT_MAX_MS = 15_000;
/** Give up reconnecting by ourselves after this many failures in a row. */
const MAX_SILENT_RETRIES = 4;

/** States in which the host is still working on a job. */
export const ACTIVE_STATES: ReadonlySet<string> = new Set([
  'queued',
  'probing',
  'downloading',
  'merging',
]);

export const TERMINAL_STATES: ReadonlySet<string> = new Set(['completed', 'failed', 'canceled']);

export function hasActiveJobs(jobs: readonly JobProgress[]): boolean {
  return jobs.some((job) => ACTIVE_STATES.has(job.state));
}

/**
 * Finds the jobs that have just reached a terminal state. Snapshots repeat
 * every job many times a second, so only the transition is news; a job that
 * was already finished when we first saw it is history.
 */
export function terminalTransitions(
  previous: ReadonlyMap<string, string>,
  jobs: readonly JobProgress[],
): JobProgress[] {
  const fresh: JobProgress[] = [];
  for (const job of jobs) {
    if (!TERMINAL_STATES.has(job.state)) continue;
    const before = previous.get(job.id);
    if (before === undefined || before === job.state) continue;
    fresh.push(job);
  }
  return fresh;
}

/** Records the current state of every job, for the next comparison. */
export function snapshotStates(jobs: readonly JobProgress[]): Map<string, string> {
  const map = new Map<string, string>();
  for (const job of jobs) map.set(job.id, job.state);
  return map;
}

/** Turns Chrome's port errors into something a user can act on. */
export function classifyHostError(message: string | undefined): { error: string; errorCode?: string } {
  const text = (message ?? '').trim();
  if (/not found|specified native messaging host|forbidden|access to the specified/i.test(text)) {
    return { error: text || 'native host not found', errorCode: 'host_missing' };
  }
  if (/already in use/i.test(text)) return { error: text, errorCode: 'host_busy' };
  return { error: text || 'the engine closed the connection' };
}

interface Pending {
  resolve: (reply: HostReply) => void;
  timer: number;
}

export class HostClient {
  private port: PortLike | null = null;
  private ready: Promise<HostReply<HelloInfo>> | null = null;
  private readonly pending = new Map<string, Pending>();
  private readonly holds = new Set<string>();
  private seq = 0;
  private linger: number | null = null;
  private reconnect: number | null = null;
  private delay = RECONNECT_MIN_MS;
  private failures = 0;
  private status: HostStatus = { connected: false };

  private readonly setTimer: (fn: () => void, ms: number) => number;
  private readonly clearTimer: (handle: number) => void;

  constructor(private readonly options: HostClientOptions) {
    this.setTimer = options.setTimer ?? ((fn, ms) => setTimeout(fn, ms) as unknown as number);
    this.clearTimer = options.clearTimer ?? ((handle) => clearTimeout(handle));
  }

  get isConnected(): boolean {
    return this.status.connected;
  }

  get currentStatus(): HostStatus {
    return this.status;
  }

  /** Reasons currently holding the port open. */
  get reasons(): string[] {
    return [...this.holds];
  }

  hold(reason: string): void {
    this.holds.add(reason);
    this.cancelLinger();
    this.failures = 0;
    void this.ensure();
  }

  release(reason: string): void {
    if (!this.holds.delete(reason)) return;
    if (this.holds.size === 0) this.startLinger();
  }

  /**
   * Sends one request and resolves with its reply. Never rejects: transport
   * failures come back as { ok: false, error }.
   */
  async request<T = Record<string, unknown>>(
    type: string,
    fields: Record<string, unknown> = {},
  ): Promise<HostReply<T>> {
    const reason = `rpc:${++this.seq}`;
    this.holds.add(reason);
    this.cancelLinger();
    try {
      const hello = await this.ensure();
      if (!hello.ok) return hello as HostReply<T>;
      if (type === 'hello') return hello as unknown as HostReply<T>;
      return (await this.send(type, fields)) as HostReply<T>;
    } finally {
      this.release(reason);
    }
  }

  /** Opens the port if needed and resolves once the host said hello. */
  private ensure(): Promise<HostReply<HelloInfo>> {
    if (this.port && this.ready) return this.ready;
    this.cancelReconnect();

    let port: PortLike;
    try {
      port = this.options.connect();
    } catch (err) {
      this.ready = null;
      const failure = classifyHostError(String(err));
      this.setStatus({ connected: false, ...failure });
      return Promise.resolve({ ok: false, ...failure });
    }
    this.port = port;
    port.onMessage.addListener((message) => this.onMessage(port, message));
    port.onDisconnect.addListener(() => this.onDisconnect(port));

    this.ready = (async () => {
      const extra = (await this.options.helloFields?.()) ?? {};
      const reply = (await this.send('hello', extra)) as unknown as HostReply<HelloInfo>;
      if (this.port !== port) return reply;
      if (reply.ok && reply.data) {
        this.delay = RECONNECT_MIN_MS;
        this.failures = 0;
        this.setStatus({ connected: true, hello: reply.data });
      }
      return reply;
    })();
    return this.ready;
  }

  private send(type: string, fields: Record<string, unknown>): Promise<HostReply> {
    const port = this.port;
    if (!port) {
      // The port dropped before we got to send: report why, when Chrome said.
      const { error, errorCode } = this.status;
      return Promise.resolve(errorCode ? { ok: false, error, errorCode } : { ok: false, error: error || 'not connected' });
    }
    const id = String(++this.seq);
    return new Promise((resolve) => {
      const timer = this.setTimer(() => {
        this.pending.delete(id);
        resolve({ ok: false, error: `the engine did not answer "${type}" in time` });
      }, this.options.requestTimeoutMs ?? REQUEST_TIMEOUT_MS);
      this.pending.set(id, { resolve, timer });
      try {
        port.postMessage({ ...fields, v: PROTOCOL_VERSION, id, type });
      } catch (err) {
        this.clearTimer(timer);
        this.pending.delete(id);
        resolve({ ok: false, error: String(err) });
      }
    });
  }

  private onMessage(port: PortLike, raw: unknown): void {
    if (port !== this.port) return;
    const message = raw as {
      type?: string;
      id?: string;
      ok?: boolean;
      error?: string;
      data?: Record<string, unknown>;
      event?: string;
    };
    if (message?.type === 'result') {
      const entry = message.id !== undefined ? this.pending.get(String(message.id)) : undefined;
      if (!entry) return;
      this.pending.delete(String(message.id));
      this.clearTimer(entry.timer);
      entry.resolve({ ok: message.ok === true, error: message.error, data: message.data });
      return;
    }
    if (message?.type !== 'event') return;
    switch (message.event) {
      case 'snapshot':
        this.options.onSnapshot((message.data?.jobs as JobProgress[] | undefined) ?? []);
        break;
      case 'fatal': {
        const text = String((message.data as { error?: string } | undefined)?.error ?? '');
        this.setStatus({ connected: false, ...classifyHostError(text) });
        break;
      }
      case 'bye':
        // The host is exiting because it was idle; the disconnect follows.
        break;
      default:
        if (message.event) this.options.onEvent?.(message.event, message.data);
    }
  }

  private onDisconnect(port: PortLike): void {
    if (port !== this.port) return;
    const failure = classifyHostError(this.options.lastError?.());
    const wasConnected = this.status.connected;
    this.port = null;
    this.ready = null;
    for (const [id, entry] of this.pending) {
      this.clearTimer(entry.timer);
      entry.resolve({ ok: false, ...failure });
      this.pending.delete(id);
    }
    // A fatal event already set a better explanation; keep it.
    if (this.status.errorCode !== 'host_busy') {
      this.setStatus(wasConnected ? { connected: false } : { connected: false, ...failure });
    } else {
      this.setStatus({ ...this.status, connected: false });
    }
    if (!wasConnected) this.failures++;
    // Reconnect only for someone who still wants the host, and stop guessing
    // after a few failures in a row: the next request or hold tries again.
    const wanted = [...this.holds].some((r) => !r.startsWith('rpc:'));
    if (wanted && this.failures < MAX_SILENT_RETRIES) this.scheduleReconnect();
  }

  /** Closes the port, which tells the host to stop and exit. */
  close(): void {
    this.cancelLinger();
    this.cancelReconnect();
    const port = this.port;
    this.port = null;
    this.ready = null;
    for (const [id, entry] of this.pending) {
      this.clearTimer(entry.timer);
      entry.resolve({ ok: false, error: 'connection closed' });
      this.pending.delete(id);
    }
    if (port) {
      try {
        port.disconnect();
      } catch {
        /* already gone */
      }
    }
    if (this.status.connected) this.setStatus({ connected: false });
  }

  private setStatus(status: HostStatus): void {
    this.status = status;
    this.options.onStatus?.(status);
  }

  private startLinger(): void {
    this.cancelLinger();
    this.linger = this.setTimer(() => {
      this.linger = null;
      if (this.holds.size === 0) this.close();
    }, IDLE_LINGER_MS);
  }

  private cancelLinger(): void {
    if (this.linger !== null) {
      this.clearTimer(this.linger);
      this.linger = null;
    }
  }

  private scheduleReconnect(): void {
    if (this.reconnect !== null) return;
    this.reconnect = this.setTimer(() => {
      this.reconnect = null;
      if (this.holds.size > 0) void this.ensure();
    }, this.delay);
    this.delay = Math.min(this.delay * 2, RECONNECT_MAX_MS);
  }

  private cancelReconnect(): void {
    if (this.reconnect !== null) {
      this.clearTimer(this.reconnect);
      this.reconnect = null;
    }
  }
}
