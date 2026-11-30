/**
 * What the downloads list shows for a job: its state, which buttons, and
 * what Resume will really do. Pure, so the rules are tested without a DOM.
 */

import { ERROR_DRM, ERROR_LINK_EXPIRED, ERROR_LIVE, type JobProgress } from './types.js';

export type JobAction = 'cancel' | 'retry' | 'reveal' | 'resume' | 'discard' | 'openPage';

export const ACTIVE: ReadonlySet<string> = new Set(['queued', 'probing', 'downloading', 'merging']);

/** The buttons a job card offers, in display order. */
export function jobActions(job: JobProgress): JobAction[] {
  switch (job.state) {
    case 'queued':
    case 'probing':
    case 'downloading':
    case 'merging':
      return ['cancel'];
    case 'completed':
      return job.path ? ['reveal'] : [];
    case 'interrupted':
      return ['resume', 'discard'];
    case 'failed':
      // Retrying an expired link fetches the same dead URL again. The page
      // has to be reopened for a fresh one, so that is the action offered.
      if (job.errorCode === ERROR_LINK_EXPIRED) return job.referrer ? ['openPage'] : [];
      // DRM is final: retrying cannot help.
      if (job.errorCode === ERROR_DRM) return [];
      return ['retry'];
    case 'canceled':
      return ['retry'];
    default:
      return [];
  }
}

/** Message key for the state label. */
export function stateKey(job: JobProgress): string {
  return `state_${job.state}`;
}

/** Message keys for the phases the host reports; unknown ones show as sent. */
const PHASE_KEYS: Record<string, string> = {
  starting: 'phase_starting',
  preparing: 'phase_preparing',
  downloading: 'phase_downloading',
  'downloading segments': 'phase_segments',
  'stream complete': 'phase_streamComplete',
  merging: 'phase_merging',
};

/** Message key for a phase, or undefined to show the host's text. */
export function phaseKey(phase: string | undefined): string | undefined {
  return phase ? PHASE_KEYS[phase] : undefined;
}

/** Message key explaining a failure, when there is a known cause. */
export function errorKey(job: JobProgress): string | undefined {
  if (job.errorCode === ERROR_LINK_EXPIRED) return 'errLinkExpired';
  if (job.errorCode === ERROR_DRM) return 'errDrm';
  if (job.errorCode === ERROR_LIVE) return 'errLive';
  return undefined;
}

/**
 * Message key saying what Resume will do. The host decides the mode from
 * what it actually kept:
 *   continue - the chunked engine's parts are reused after the server is
 *              checked for the same file (size, ETag, Last-Modified);
 *   restart  - nothing reusable was kept (a small file, or a server without
 *              byte ranges), so it starts at zero;
 *   try      - a yt-dlp job: yt-dlp continues its own partial file if the
 *              site serves the same format again, and starts over if not.
 */
export function resumeNoteKey(job: JobProgress): string | undefined {
  if (job.state !== 'interrupted') return undefined;
  switch (job.resumeMode) {
    case 'continue':
      return 'resumeContinue';
    case 'try':
      return 'resumeTry';
    default:
      return 'resumeRestart';
  }
}

/** Interrupted jobs first (they need a decision), then newest first. */
export function orderJobs(jobs: readonly JobProgress[]): JobProgress[] {
  return [...jobs].sort((a, b) => {
    const ai = a.state === 'interrupted' ? 0 : 1;
    const bi = b.state === 'interrupted' ? 0 : 1;
    if (ai !== bi) return ai - bi;
    return (b.createdAt ?? 0) - (a.createdAt ?? 0);
  });
}

export interface JobTotals {
  active: number;
  done: number;
  interrupted: number;
  speed: number;
  connections: number;
}

export function totals(jobs: readonly JobProgress[]): JobTotals {
  const t: JobTotals = { active: 0, done: 0, interrupted: 0, speed: 0, connections: 0 };
  for (const job of jobs) {
    if (ACTIVE.has(job.state)) {
      t.active++;
      t.speed += job.speed || 0;
      if (job.state === 'downloading') t.connections += job.connections || 0;
    } else if (job.state === 'completed') {
      t.done++;
    } else if (job.state === 'interrupted') {
      t.interrupted++;
    }
  }
  return t;
}

export function bytes(n: number): string {
  if (!n || !Number.isFinite(n) || n < 0) return '';
  const units = ['B', 'KB', 'MB', 'GB', 'TB'];
  const i = Math.min(units.length - 1, Math.floor(Math.log(n) / Math.log(1024)));
  const v = n / 1024 ** i;
  return `${v >= 100 || i === 0 ? Math.round(v) : v.toFixed(1)} ${units[i]}`;
}

export function clock(seconds?: number): string {
  if (!seconds || !Number.isFinite(seconds) || seconds < 0) return '';
  const s = Math.round(seconds);
  const h = Math.floor(s / 3600);
  const m = Math.floor((s % 3600) / 60);
  const sec = s % 60;
  const pad = (n: number): string => String(n).padStart(2, '0');
  return h > 0 ? `${h}:${pad(m)}:${pad(sec)}` : `${m}:${pad(sec)}`;
}

/** "12.3 MB / 40 MB", or just what is known. */
export function sizeText(job: JobProgress): string {
  const done = bytes(job.downloaded);
  const total = bytes(job.size);
  if (done && total) return `${done} / ${total}`;
  return total || done;
}
