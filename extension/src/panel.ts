/**
 * Popup / side panel / downloads page controller.
 *
 * One document serves three surfaces:
 *   - the toolbar popup (no parameters),
 *   - the side panel (?panel=1), and
 *   - the full downloads page in a tab (?view=downloads&page=1), which
 *     replaces v1's dashboard on http://127.0.0.1:9090.
 * Each has three views: Detected (what the sniffer and the page scan found),
 * Downloads (the engine's jobs) and Settings.
 */

import { ADAPTER_RULES } from './adapters/rules.generated.js';
import { errorText } from './contextMenu.js';
import { parseDomainList } from './filters.js';
import { applyI18n, initI18n, t } from './i18n.js';
import {
  ACTIVE,
  bytes,
  clock,
  errorKey,
  jobActions,
  orderJobs,
  phaseKey,
  resumeNoteKey,
  sizeText,
  stateKey,
  totals,
  type JobAction,
} from './jobView.js';
import { normaliseLayout, isMotion, loadWithFallback, tileSources, type Layout } from './preview.js';
import { createHoverPreview, createLightbox } from './previewUi.js';
import { normaliseUrl, toProgressMap, type ProgressMap } from './progress.js';
import {
  AUTO_CLEANUP_DELAY_MS,
  FLOATING_BUTTON_MARGIN_MAX,
  FLOATING_BUTTON_MARGIN_MIN,
  PROGRESS_PORT,
  QUALITY_OPTIONS,
  type FloatingButtonPosition,
  type HostReply,
  type HostStatus,
  type JobProgress,
  type LanguagePreference,
  type MediaItem,
  type MediaKind,
  type ProgressPush,
  type Quality,
  type Settings,
  type UpdateStatus,
  type ThemePreference,
  type UiMessage,
} from './types.js';

const $ = <T extends HTMLElement>(id: string): T => document.getElementById(id) as T;

const params = new URLSearchParams(location.search);
const IS_PANEL = params.get('panel') === '1';
const IS_PAGE = params.get('page') === '1';

type View = 'detected' | 'downloads' | 'settings';

let view: View = (['detected', 'downloads', 'settings'] as const).find((v) => v === params.get('view')) ?? 'detected';
let scope: 'tab' | 'all' = 'tab';
let currentTabId: number | undefined;
let items: MediaItem[] = [];
let jobs: JobProgress[] = [];
let progress: ProgressMap = new Map();
let status: HostStatus = { connected: false };
let progressPort: chrome.runtime.Port | null = null;
let closing = false;
let settings: Settings | undefined;

/** Job ids for downloads started from this UI, so they match immediately. */
const startedJobs = new Map<string, string>();
/** Pending auto-cleanup timers, keyed by item id. */
const cleanupTimers = new Map<string, ReturnType<typeof setTimeout>>();
/** Rendered job cards, keyed by job id. */
const jobCards = new Map<string, HTMLElement>();

function ask<T>(message: UiMessage): Promise<T> {
  return new Promise((resolve) => {
    chrome.runtime.sendMessage(message, (response) => {
      void chrome.runtime.lastError; // swallow "no receiver" noise
      resolve(response as T);
    });
  });
}

// ----------------------------------------------------------------------- views

function showView(next: View): void {
  view = next;
  document.querySelectorAll<HTMLButtonElement>('.view-tab').forEach((tab) => {
    const on = tab.dataset.view === next;
    tab.classList.toggle('active', on);
    tab.setAttribute('aria-selected', String(on));
  });
  for (const v of ['detected', 'downloads', 'settings'] as const) $(`view-${v}`).hidden = v !== next;
  if (next === 'downloads') renderJobs();
}

document.querySelectorAll<HTMLButtonElement>('.view-tab').forEach((tab) => {
  tab.addEventListener('click', () => showView(tab.dataset.view as View));
});

// -------------------------------------------------------------------- Detected

const ICONS: Record<MediaKind, string> = { video: '🎬', audio: '🎵', image: '🖼️', stream: '📡', other: '📦' };

function subtitle(item: MediaItem): string {
  const parts: string[] = [];
  if (item.labelKey) parts.push(t(item.labelKey));
  else if (item.mime) parts.push(item.mime);
  else parts.push(t(`kind_${item.kind}`));
  if (item.width && item.height) parts.push(`${item.width}×${item.height}`);
  const size = bytes(item.size);
  if (size) parts.push(size);
  try {
    parts.push(new URL(item.url).hostname);
  } catch {
    /* not a parseable URL */
  }
  return parts.join(' · ');
}

function jobFor(item: MediaItem): JobProgress | undefined {
  const startedId = startedJobs.get(item.id);
  if (startedId) {
    const byId = progress.get(startedId);
    if (byId) return byId;
  }
  return progress.get(normaliseUrl(item.url));
}

function qualityOptions(select: HTMLSelectElement, value: Quality): void {
  select.replaceChildren(
    ...QUALITY_OPTIONS.map(({ value: v, key }) => {
      const option = document.createElement('option');
      option.value = v;
      option.textContent = t(key);
      return option;
    }),
  );
  select.value = value;
}

// ------------------------------------------- previews, lightbox and layout

const hover = createHoverPreview($('hover-preview'), { clock });

/** Starts a download for an item; remembers the job so its progress matches at once. */
async function requestDownload(item: MediaItem, quality?: Quality): Promise<HostReply<{ jobId?: string }> | undefined> {
  const res = await ask<HostReply<{ jobId?: string }>>({ kind: 'download', item, quality });
  if (res?.ok && res.data?.jobId) startedJobs.set(item.id, res.data.jobId);
  return res;
}

const lightbox = createLightbox($<HTMLDialogElement>('lightbox'), {
  t,
  bytes,
  clock,
  download: async (item) => {
    const res = await requestDownload(item, item.kind === 'stream' ? (settings?.defaultQuality ?? 'best') : undefined);
    return { ok: !!res?.ok, error: res && !res.ok ? errorText(res, t) : res ? undefined : t('errHostMissing') };
  },
  openPage: (url) => void chrome.tabs.create({ url }),
  onToggle: (open) => {
    hover.suspend(open);
    document.documentElement.classList.toggle('lightbox-open', open);
  },
});

let layout: Layout = 'cards';

function applyLayout(next: Layout): void {
  layout = next;
  $('list').classList.toggle('grid', next === 'grid');
  document.querySelectorAll<HTMLButtonElement>('[data-layout]').forEach((btn) => {
    const on = btn.dataset.layout === next;
    btn.classList.toggle('active', on);
    btn.setAttribute('aria-pressed', String(on));
  });
}

document.querySelectorAll<HTMLButtonElement>('[data-layout]').forEach((btn) => {
  btn.addEventListener('click', () => {
    const next = normaliseLayout(btn.dataset.layout);
    if (next === layout) return;
    hover.hide();
    applyLayout(next);
    void save({ detectedLayout: next });
  });
});

/** The small type badge on a grid tile. */
function kindLabel(item: MediaItem): string {
  if (item.streamType === 'pair') return t('badgePair');
  return t(`kind_${item.kind === 'stream' ? 'video' : item.kind}`);
}

function renderItems(): void {
  const list = $<HTMLUListElement>('list');
  const tpl = $<HTMLTemplateElement>('item-tpl');
  hover.hide();
  list.replaceChildren();
  $('empty').hidden = items.length > 0;

  for (const item of items) {
    const node = tpl.content.firstElementChild!.cloneNode(true) as HTMLLIElement;
    applyI18n(node);
    const q = <T extends HTMLElement>(sel: string): T => node.querySelector(sel) as T;

    const thumbBox = q<HTMLDivElement>('.thumb');
    const img = q<HTMLImageElement>('[data-thumb]');
    q<HTMLSpanElement>('[data-fallback]').textContent = ICONS[item.kind] ?? ICONS.other;
    // Reveal the <img> only once it decodes (a dead URL would leave a
    // broken-image glyph); a failing thumbnail falls back to the image itself.
    img.alt = item.filename;
    loadWithFallback(img, tileSources(item), (src) => thumbBox.classList.toggle('has-image', !!src));
    q<HTMLSpanElement>('[data-kind]').textContent = kindLabel(item);
    q<HTMLSpanElement>('[data-tile-play]').hidden = !isMotion(item);
    hover.attach(thumbBox, item);
    const openLightbox = (): void => {
      hover.hide();
      lightbox.open(items, item.id);
    };
    thumbBox.addEventListener('click', openLightbox);
    thumbBox.addEventListener('keydown', (e) => {
      if (e.key !== 'Enter' && e.key !== ' ') return;
      e.preventDefault();
      openLightbox();
    });

    const badge = q<HTMLSpanElement>('[data-badge]');
    if (item.streamType !== 'direct') {
      badge.textContent =
        item.streamType === 'site' ? t('badgePage') : item.streamType === 'pair' ? t('badgePair') : item.streamType;
      badge.hidden = false;
    }
    const duration = q<HTMLSpanElement>('[data-duration]');
    const clockText = clock(item.duration);
    if (clockText) {
      duration.textContent = clockText;
      duration.hidden = false;
    }

    q<HTMLParagraphElement>('[data-name]').textContent = item.filename;
    q<HTMLParagraphElement>('[data-name]').title = item.url;
    q<HTMLParagraphElement>('[data-sub]').textContent = subtitle(item);

    // Resolutions only for yt-dlp items: a direct file has one representation.
    const quality = q<HTMLSelectElement>('[data-quality]');
    if (item.kind === 'stream') {
      qualityOptions(quality, settings?.defaultQuality ?? 'best');
      quality.hidden = false;
    }

    const btn = q<HTMLButtonElement>('[data-download]');
    if (item.drm) {
      // Reported, never downloaded.
      btn.disabled = true;
      btn.textContent = t('btnDrm');
      btn.title = t('errDrm');
      q<HTMLParagraphElement>('[data-sub]').textContent = t('errDrm');
    }
    btn.addEventListener('click', async () => {
      btn.disabled = true;
      btn.textContent = '…';
      const res = await requestDownload(item, quality.hidden ? undefined : (quality.value as Quality));
      if (res?.ok) {
        btn.textContent = t('btnQueued');
      } else {
        btn.textContent = t('btnFailed');
        btn.disabled = false;
        btn.title = res ? errorText(res, t) : '';
      }
    });

    paintItemProgress(node, item);
    list.append(node);
  }
}

function paintItemProgress(node: HTMLElement, item: MediaItem): void {
  const box = node.querySelector('[data-progress]') as HTMLDivElement;
  const job = jobFor(item);
  if (!job) {
    box.hidden = true;
    return;
  }
  box.hidden = false;
  box.dataset.state = job.state;
  const pct = Math.max(0, Math.min(100, job.progress || 0));
  (node.querySelector('[data-fill]') as HTMLElement).style.width = `${pct.toFixed(1)}%`;
  (node.querySelector('[data-pstate]') as HTMLElement).textContent =
    job.state === 'downloading' && job.phase ? phaseText(job.phase) : t(stateKey(job));
  (node.querySelector('[data-ppercent]') as HTMLElement).textContent = ACTIVE.has(job.state) ? `${pct.toFixed(0)}%` : '';
  (node.querySelector('[data-pspeed]') as HTMLElement).textContent =
    job.state === 'downloading' && job.speed > 0 ? `${bytes(job.speed)}/s` : '';
  (node.querySelector('[data-peta]') as HTMLElement).textContent =
    job.state === 'downloading' && job.eta > 0 ? t('eta', clock(job.eta)) : '';

  const btn = node.querySelector('[data-download]') as HTMLButtonElement;
  if (ACTIVE.has(job.state)) {
    btn.disabled = true;
    btn.textContent = t('btnDownloading');
  } else if (job.state === 'completed') {
    btn.disabled = true;
    btn.textContent = t('btnDone');
  } else if (job.state === 'failed' || job.state === 'canceled') {
    btn.disabled = false;
    btn.textContent = t('actionRetry');
    btn.title = errorKey(job) ? t(errorKey(job)!) : job.error ?? '';
  }
}

function repaintItemProgress(): void {
  $('list').querySelectorAll('li').forEach((node, index) => {
    const item = items[index];
    if (!item) return;
    paintItemProgress(node as HTMLElement, item);
    const job = jobFor(item);
    if (job?.state === 'completed' && settings?.autoCleanup !== false) scheduleCleanup(item, node as HTMLElement);
  });
}

function scheduleCleanup(item: MediaItem, node: HTMLElement): void {
  if (cleanupTimers.has(item.id)) return;
  const timer = setTimeout(() => {
    cleanupTimers.delete(item.id);
    node.classList.add('leaving');
    setTimeout(() => void forget([item.id]), 260);
  }, AUTO_CLEANUP_DELAY_MS);
  cleanupTimers.set(item.id, timer);
}

async function forget(ids: string[]): Promise<void> {
  if (!ids.length) return;
  for (const id of ids) {
    const timer = cleanupTimers.get(id);
    if (timer !== undefined) clearTimeout(timer);
    cleanupTimers.delete(id);
    startedJobs.delete(id);
  }
  await ask({ kind: 'forget', ids });
  items = items.filter((i) => !ids.includes(i.id));
  renderItems();
}

async function refreshItems(withScan = false): Promise<void> {
  const result = await ask<MediaItem[]>({
    kind: 'list',
    tabId: scope === 'tab' ? currentTabId : undefined,
    withThumbnails: withScan && scope === 'tab',
  });
  items = result ?? [];
  renderItems();
}

document.querySelectorAll<HTMLButtonElement>('.tab').forEach((tab) => {
  tab.addEventListener('click', () => {
    document.querySelectorAll('.tab').forEach((x) => {
      x.classList.remove('active');
      x.setAttribute('aria-selected', 'false');
    });
    tab.classList.add('active');
    tab.setAttribute('aria-selected', 'true');
    scope = tab.dataset.scope === 'all' ? 'all' : 'tab';
    void refreshItems();
  });
});

$<HTMLButtonElement>('refresh').addEventListener('click', async (event) => {
  const btn = event.currentTarget as HTMLButtonElement;
  btn.disabled = true;
  await refreshItems(true);
  btn.disabled = false;
});

$<HTMLButtonElement>('clear').addEventListener('click', async () => {
  // Anything still downloading stays visible, so it can still be watched.
  const active = items.filter((item) => {
    const job = jobFor(item);
    return job !== undefined && ACTIVE.has(job.state);
  });
  const keepIds = active.map((item) => item.id);
  for (const timer of cleanupTimers.values()) clearTimeout(timer);
  cleanupTimers.clear();
  await ask({ kind: 'clearAll', tabId: scope === 'tab' ? currentTabId : undefined, keepIds });
  items = active;
  renderItems();
});

$<HTMLButtonElement>('clear-done').addEventListener('click', async () => {
  const done = items
    .filter((item) => {
      const job = jobFor(item);
      return job && (job.state === 'completed' || job.state === 'canceled');
    })
    .map((item) => item.id);
  await forget(done);
});

$<HTMLFormElement>('manual').addEventListener('submit', async (event) => {
  event.preventDefault();
  const input = $<HTMLInputElement>('manual-url');
  const url = input.value.trim();
  if (!url) return;
  const res = await ask<HostReply>({ kind: 'downloadUrl', url });
  const note = $<HTMLParagraphElement>('manual-status');
  note.hidden = false;
  note.className = `inline-status ${res?.ok ? 'good' : 'bad'}`;
  note.textContent = res?.ok ? t('manualQueued') : res ? errorText(res, t) : t('errHostMissing');
  if (res?.ok) input.value = '';
});

// ------------------------------------------------------------------- Downloads

function iconFor(job: JobProgress): string {
  if (job.engine === 'yt-dlp') return job.kind === 'site' ? '🌐' : '📡';
  const name = (job.filename || job.url).toLowerCase();
  if (/\.(mp4|webm|mkv|mov|avi|m4v|flv)(\?|$)/.test(name)) return '🎬';
  if (/\.(mp3|m4a|aac|ogg|wav|flac|opus)(\?|$)/.test(name)) return '🎵';
  if (/\.(jpe?g|png|gif|webp|avif|svg|bmp)(\?|$)/.test(name)) return '🖼️';
  if (/\.(zip|rar|7z|tar|gz)(\?|$)/.test(name)) return '🗜️';
  return '📦';
}

function renderJobs(): void {
  const container = $('jobs');
  const ordered = orderJobs(jobs);
  const seen = new Set<string>();
  let previous: HTMLElement | null = null;
  for (const job of ordered) {
    seen.add(job.id);
    let card = jobCards.get(job.id);
    if (!card) {
      card = $<HTMLTemplateElement>('job-tpl').content.firstElementChild!.cloneNode(true) as HTMLElement;
      applyI18n(card);
      card.dataset.id = job.id;
      card.addEventListener('click', onJobClick);
      jobCards.set(job.id, card);
    }
    paintJob(card, job);
    // Keep DOM order in step with the sorted list without rebuilding it.
    const want: Element | null = previous ? previous.nextElementSibling : container.firstElementChild;
    if (want !== card) container.insertBefore(card, want);
    previous = card;
  }
  for (const [id, card] of jobCards) {
    if (!seen.has(id)) {
      card.remove();
      jobCards.delete(id);
    }
  }
  $('jobs-empty').hidden = jobs.length > 0;

  const sum = totals(jobs);
  $('stat-active').textContent = String(sum.active);
  $('stat-done').textContent = String(sum.done);
  $('stat-speed').textContent = `${bytes(sum.speed) || '0 B'}/s`;
  $('stat-conns').textContent = String(sum.connections);
  const count = $('downloads-count');
  const badge = sum.active + sum.interrupted;
  count.hidden = badge === 0;
  count.textContent = String(badge);
  count.classList.toggle('attention', sum.interrupted > 0);
}

function paintJob(card: HTMLElement, job: JobProgress): void {
  const q = <T extends HTMLElement>(sel: string): T => card.querySelector(sel) as T;
  card.dataset.state = job.state;
  q('[data-icon]').textContent = iconFor(job);
  q('[data-name]').textContent = job.filename || job.title || t('resolving');
  q('[data-name]').title = job.path || job.filename || '';
  q('[data-url]').textContent = job.url;
  q('[data-url]').title = job.url;
  q('[data-state]').textContent = t(stateKey(job));

  const pct = job.state === 'completed' ? 100 : Math.max(0, Math.min(100, job.progress || 0));
  q('[data-fill]').style.width = `${pct.toFixed(1)}%`;
  q('[data-size]').textContent = sizeText(job);
  q('[data-speed]').textContent = job.state === 'downloading' && job.speed > 0 ? `${bytes(job.speed)}/s` : '';
  q('[data-eta]').textContent = job.state === 'downloading' && job.eta > 0 ? t('eta', clock(job.eta)) : '';
  q('[data-phase]').textContent = job.state === 'downloading' && job.phase ? phaseText(job.phase) : '';

  paintChunks(q('[data-chunks]'), job);

  const note = q<HTMLParagraphElement>('[data-note]');
  const noteKey = resumeNoteKey(job);
  note.hidden = !noteKey;
  note.textContent = noteKey ? t(noteKey, bytes(job.downloaded) || '0 B') : '';

  const err = q<HTMLParagraphElement>('[data-error]');
  const key = errorKey(job);
  const message = job.state === 'failed' ? (key ? t(key) : job.error ?? '') : '';
  err.hidden = !message;
  err.textContent = message;
  err.title = key && job.error ? job.error : '';

  const allowed = new Set<JobAction>(jobActions(job));
  card.querySelectorAll<HTMLButtonElement>('[data-action]').forEach((btn) => {
    btn.hidden = !allowed.has(btn.dataset.action as JobAction);
  });
}

function paintChunks(container: HTMLElement, job: JobProgress): void {
  const chunks = job.chunks ?? [];
  if (chunks.length <= 1 || !ACTIVE.has(job.state)) {
    container.replaceChildren();
    return;
  }
  if (container.children.length !== chunks.length) {
    container.replaceChildren(
      ...chunks.map(() => {
        const seg = document.createElement('span');
        seg.className = 'chunk';
        seg.append(document.createElement('i'));
        return seg;
      }),
    );
  }
  chunks.forEach((c, i) => {
    const seg = container.children[i] as HTMLElement;
    seg.classList.toggle('done', c.done);
    (seg.firstElementChild as HTMLElement).style.width = `${Math.min(100, c.progress || 0).toFixed(1)}%`;
    seg.title = t('chunkTitle', c.index + 1, bytes(c.downloaded) || '0 B', bytes(c.total));
  });
}

/** Delete asks twice: it removes partial data that cannot be recovered. */
const confirmTimers = new WeakMap<HTMLButtonElement, ReturnType<typeof setTimeout>>();

async function onJobClick(event: Event): Promise<void> {
  const btn = (event.target as HTMLElement).closest<HTMLButtonElement>('[data-action]');
  if (!btn) return;
  const card = event.currentTarget as HTMLElement;
  const id = card.dataset.id!;
  const action = btn.dataset.action as JobAction;
  const job = jobs.find((j) => j.id === id);

  if (action === 'openPage') {
    if (job?.referrer) await chrome.tabs.create({ url: job.referrer });
    return;
  }
  if (action === 'discard' && btn.dataset.confirm !== '1') {
    btn.dataset.confirm = '1';
    btn.textContent = t('actionDeleteConfirm');
    confirmTimers.set(
      btn,
      setTimeout(() => {
        delete btn.dataset.confirm;
        btn.textContent = t('actionDelete');
      }, 4000),
    );
    return;
  }
  clearTimeout(confirmTimers.get(btn));
  delete btn.dataset.confirm;

  btn.disabled = true;
  const reply = await ask<HostReply>({ kind: 'job', action, jobId: id });
  btn.disabled = false;
  if (action === 'discard') btn.textContent = t('actionDelete');
  const err = card.querySelector('[data-error]') as HTMLElement;
  if (!reply?.ok) {
    err.hidden = false;
    err.textContent = reply ? errorText(reply, t) : t('errHostMissing');
  }
}

$<HTMLButtonElement>('clear-finished-jobs').addEventListener('click', () => {
  void ask({ kind: 'clearFinished' });
});

// ------------------------------------------------------------------- the host

function showStatus(next: HostStatus): void {
  status = next;
  const engine = $('engine');
  engine.classList.toggle('online', next.connected);
  engine.classList.toggle('offline', !next.connected);
  engine.textContent = next.connected
    ? next.hello?.host === 'qd-host'
      ? t('engineVersion', next.hello.hostVersion)
      : t('engineUnexpected', next.hello?.hostVersion ?? '?')
    : next.errorCode
      ? t('engineUnavailable')
      : t('engineIdle');
  engine.title = next.error ?? '';

  const problem = !next.connected && !!next.errorCode;
  $('host-problem').hidden = !problem;
  $('host-problem-text').textContent = problem ? errorText(next, t) : '';
  $('tools-warning').hidden = !next.connected || next.hello?.toolsReady !== false;

  if (next.hello) {
    if (!rootsFetched) renderRoots(next.hello.roots, next.hello.defaultRoot);
    $('about').textContent = t('aboutText', chrome.runtime.getManifest().version, next.hello.hostVersion);
  }
}

function onSnapshot(message: ProgressPush): void {
  jobs = message.jobs ?? [];
  progress = toProgressMap(jobs);
  showStatus(message.status ?? status);
  repaintItemProgress();
  renderJobs();
}

/**
 * Subscribes to the worker's feed. The port is also how the worker knows a UI
 * is open, which keeps the host connected while it is.
 */
function subscribe(): void {
  if (closing) return;
  let port: chrome.runtime.Port;
  try {
    port = chrome.runtime.connect({ name: PROGRESS_PORT });
  } catch {
    setTimeout(subscribe, RESUBSCRIBE_MS);
    return;
  }
  progressPort = port;
  port.onMessage.addListener((message: ProgressPush) => {
    if (message?.type === 'snapshot') onSnapshot(message);
  });
  port.onDisconnect.addListener(() => {
    progressPort = null;
    // A worker that went idle is normal; reconnecting wakes it.
    if (!closing) setTimeout(subscribe, RESUBSCRIBE_MS);
  });
}
const RESUBSCRIBE_MS = 600;

// -------------------------------------------------------------------- settings

function resolveTheme(preference: ThemePreference): 'dark' | 'light' {
  if (preference === 'dark' || preference === 'light') return preference;
  return matchMedia('(prefers-color-scheme: light)').matches ? 'light' : 'dark';
}

function applyTheme(preference: ThemePreference): void {
  const resolved = resolveTheme(preference);
  document.documentElement.dataset.theme = resolved;
  const btn = $<HTMLButtonElement>('theme-btn');
  btn.textContent = resolved === 'dark' ? '🌙' : '☀️';
}

function applyEnabled(enabled: boolean): void {
  $<HTMLInputElement>('master-toggle').checked = enabled;
  document.body.classList.toggle('disabled', !enabled);
  $('paused').hidden = enabled;
}

function save(patch: Partial<Settings>): Promise<Settings> {
  if (settings) Object.assign(settings, patch);
  return ask<Settings>({ kind: 'setSettings', settings: patch });
}

function fillSettings(s: Settings): void {
  applyEnabled(s.enabled !== false);
  applyTheme(s.theme ?? 'system');
  $<HTMLSelectElement>('set-language').value = s.language ?? 'auto';
  $<HTMLInputElement>('set-intercept').checked = s.interceptChromeDownloads;
  $<HTMLInputElement>('set-images').checked = s.captureImages;
  $<HTMLInputElement>('set-streams').checked = s.captureStreams;
  $<HTMLInputElement>('set-thumbs').checked = s.captureThumbnails;
  $<HTMLSelectElement>('set-minimage').value = String(s.minImageBytes);
  qualityOptions($<HTMLSelectElement>('set-quality'), s.defaultQuality ?? 'best');
  $<HTMLInputElement>('set-fab').checked = s.floatingButtonEnabled !== false;
  $<HTMLSelectElement>('set-fab-position').value = s.floatingButtonPosition ?? 'top-right';
  $<HTMLInputElement>('set-fab-margin').value = String(s.floatingButtonMargin ?? 10);
  $<HTMLInputElement>('set-notify').checked = s.notifyOnComplete !== false;
  $<HTMLInputElement>('set-autoclean').checked = s.autoCleanup !== false;
  $<HTMLInputElement>('set-cleanup-days').value = String(s.partialCleanupDays ?? 7);
  $<HTMLInputElement>('set-smart').checked = s.smartFilter !== false;
  $<HTMLInputElement>('set-adapters').checked = s.siteAdapters !== false;
  $<HTMLInputElement>('set-adapter-capture').checked = s.adapterDebugCapture === true;
  $<HTMLInputElement>('set-autoupdate').checked = s.autoUpdate !== false;
  applyLayout(normaliseLayout(s.detectedLayout));
  void refreshUpdateStatus();
  showAdapterStatus();
  void refreshCaptureCount();
  $<HTMLInputElement>('set-minsize').value = String(s.minFileSizeKB ?? 0);
  $<HTMLTextAreaElement>('set-cookies').value = (s.cookieAllowlist ?? []).join('\n');
  showCookieStatus(s.cookieAllowlist ?? []);
}

/** Which adapters there are, and which still have unverified field names. */
function showAdapterStatus(): void {
  const unverified = ADAPTER_RULES.filter((r) => !r.verified).map((r) => r.label);
  $<HTMLParagraphElement>('adapter-status').textContent = unverified.length
    ? t('adapterUnverified', unverified.join(', '))
    : t('adapterVerified');
}

async function refreshCaptureCount(): Promise<void> {
  const res = await ask<{ ok: boolean; count?: number }>({ kind: 'adapterCapture', action: 'count' });
  $<HTMLSpanElement>('capture-count').textContent = t('captureCount', String(res?.count ?? 0));
}

/** Spells out what the allowlist means, since it governs credential sharing. */
function showCookieStatus(domains: readonly string[]): void {
  const el = $<HTMLSpanElement>('cookie-status');
  el.className = `path-status ${domains.length ? '' : 'good'}`;
  el.textContent = domains.length ? t('cookiesOnlyTo', domains.join(', ')) : t('cookiesNone');
}

let roots: string[] = [];
/** Hello carries the list as it was at connect time; after a change, ours is newer. */
let rootsFetched = false;
let defaultRoot = '';

function renderRoots(list: string[], fallback: string): void {
  roots = list;
  defaultRoot = fallback;
  const select = $<HTMLSelectElement>('set-savepath');
  const first = document.createElement('option');
  first.value = '';
  first.textContent = t('defaultFolder', fallback);
  select.replaceChildren(
    first,
    ...list
      .filter((r) => r.toLowerCase() !== fallback.toLowerCase())
      .map((r) => {
        const o = document.createElement('option');
        o.value = r;
        o.textContent = r;
        return o;
      }),
  );
  const wanted = settings?.savePath ?? '';
  select.value = list.some((r) => r === wanted) ? wanted : '';

  const ul = $<HTMLUListElement>('roots');
  ul.replaceChildren(
    ...list.map((r) => {
      const li = document.createElement('li');
      const span = document.createElement('span');
      span.textContent = r;
      span.title = r;
      const remove = document.createElement('button');
      remove.className = 'btn ghost tiny';
      remove.textContent = t('removeFolder');
      remove.addEventListener('click', () => void changeRoots('remove', r));
      li.append(span, remove);
      return li;
    }),
  );
  $('folder-note').textContent = t('savingTo', (settings?.savePath || fallback) ?? '');
}

async function changeRoots(action: 'add' | 'remove', path: string): Promise<void> {
  const statusEl = $<HTMLSpanElement>('root-status');
  const reply = await ask<HostReply<{ roots?: string[] }>>({ kind: 'roots', action, path });
  if (!reply?.ok) {
    statusEl.className = 'path-status bad';
    statusEl.textContent = reply ? errorText(reply, t) : t('errHostMissing');
    return;
  }
  statusEl.className = 'path-status good';
  statusEl.textContent = action === 'add' ? t('folderAdded') : t('folderRemoved');
  if (action === 'remove' && settings?.savePath === path) settings.savePath = '';
  const list = await ask<HostReply<{ roots?: string[]; defaultRoot?: string }>>({ kind: 'roots', action: 'list' });
  rootsFetched = true;
  renderRoots(list?.data?.roots ?? reply.data?.roots ?? roots, list?.data?.defaultRoot ?? defaultRoot);
}

$<HTMLFormElement>('add-root').addEventListener('submit', (event) => {
  event.preventDefault();
  const input = $<HTMLInputElement>('root-input');
  const path = input.value.trim();
  if (!path) return;
  void changeRoots('add', path).then(() => {
    if ($('root-status').classList.contains('good')) input.value = '';
  });
});

$<HTMLSelectElement>('set-savepath').addEventListener('change', (e) => {
  const savePath = (e.target as HTMLSelectElement).value;
  void save({ savePath });
  $('folder-note').textContent = t('savingTo', savePath || defaultRoot);
});

$<HTMLSelectElement>('set-language').addEventListener('change', async (e) => {
  const language = (e.target as HTMLSelectElement).value as LanguagePreference;
  await save({ language });
  await retranslate(language);
});

async function retranslate(language: LanguagePreference): Promise<void> {
  await initI18n(language);
  applyI18n();
  jobCards.forEach((card) => applyI18n(card));
  if (settings) fillSettings(settings);
  showStatus(status);
  renderItems();
  renderJobs();
}

$<HTMLInputElement>('master-toggle').addEventListener('change', (e) => {
  const enabled = (e.target as HTMLInputElement).checked;
  applyEnabled(enabled);
  void save({ enabled });
});

$<HTMLButtonElement>('theme-btn').addEventListener('click', () => {
  const next: ThemePreference = document.documentElement.dataset.theme === 'dark' ? 'light' : 'dark';
  applyTheme(next);
  void save({ theme: next });
});

$<HTMLButtonElement>('panel-btn').addEventListener('click', async () => {
  try {
    const [tab] = await chrome.tabs.query({ active: true, currentWindow: true });
    // sidePanel.open() needs the click's user gesture; nothing slow before it.
    if (tab?.windowId !== undefined) await chrome.sidePanel.open({ windowId: tab.windowId });
    window.close();
  } catch (err) {
    $('panel-btn').title = String(err);
  }
});

$<HTMLButtonElement>('page-btn').addEventListener('click', async () => {
  await ask({ kind: 'openDownloadsPage' });
  if (!IS_PANEL) window.close();
});

const toggles: Array<[string, keyof Settings]> = [
  ['set-intercept', 'interceptChromeDownloads'],
  ['set-images', 'captureImages'],
  ['set-streams', 'captureStreams'],
  ['set-thumbs', 'captureThumbnails'],
  ['set-smart', 'smartFilter'],
  ['set-fab', 'floatingButtonEnabled'],
  ['set-notify', 'notifyOnComplete'],
  ['set-autoclean', 'autoCleanup'],
  ['set-adapters', 'siteAdapters'],
  ['set-adapter-capture', 'adapterDebugCapture'],
  ['set-autoupdate', 'autoUpdate'],
  ['set-mse', 'mseRecorder'],
];

// ------------------------------------------------ player recorder (experimental)

interface MseView {
  armed: { tabId: number; origin: string } | null;
  status: { drm?: boolean; full?: boolean; total?: number; tracks?: { mime: string; bytes: number }[] } | null;
}

let mseTimer: number | undefined;

async function activeTabId(): Promise<number | undefined> {
  const [tab] = await chrome.tabs.query({ active: true, currentWindow: true });
  return tab?.id;
}

async function refreshMse(): Promise<void> {
  const s = await ask<Settings>({ kind: 'getSettings' } as UiMessage);
  const card = $<HTMLDivElement>('mse-card');
  card.hidden = s?.mseRecorder !== true;
  if (card.hidden) return;
  const view = await ask<MseView & { ok: boolean }>({ kind: 'mseState' } as unknown as UiMessage);
  const tabId = await activeTabId();
  const here = !!view?.armed && view.armed.tabId === tabId;
  $<HTMLButtonElement>('mse-arm').hidden = here;
  $<HTMLButtonElement>('mse-save').hidden = !here;
  $<HTMLButtonElement>('mse-stop').hidden = !view?.armed;
  const st = view?.status;
  let text = '';
  if (view?.armed && !here) text = t('mseOtherTab');
  else if (here && st?.drm) text = t('errDrm');
  else if (here && st) {
    const mb = ((st.total ?? 0) / 1048576).toFixed(1);
    text = t('mseRecording', String(st.tracks?.filter((x) => x.bytes > 0).length ?? 0), mb) + (st.full ? ` · ${t('mseFull')}` : '');
  } else if (here) text = t('mseWaiting');
  $<HTMLSpanElement>('mse-status').textContent = text;
  $<HTMLButtonElement>('mse-save').disabled = !!st?.drm || !(st?.total ?? 0);
}

function startMsePolling(): void {
  if (mseTimer !== undefined) return;
  void refreshMse();
  mseTimer = setInterval(() => void refreshMse(), 1500) as unknown as number;
}

$<HTMLButtonElement>('mse-arm').addEventListener('click', async () => {
  const tabId = await activeTabId();
  if (tabId === undefined) return;
  const res = await ask<{ ok: boolean; error?: string }>({ kind: 'mseArm', tabId } as unknown as UiMessage);
  if (!res?.ok) $<HTMLSpanElement>('mse-status').textContent = res?.error ?? '';
  void refreshMse();
});
$<HTMLButtonElement>('mse-save').addEventListener('click', async () => {
  const btn = $<HTMLButtonElement>('mse-save');
  btn.disabled = true;
  $<HTMLSpanElement>('mse-status').textContent = t('mseSaving');
  const res = await ask<{ ok: boolean; error?: string }>({ kind: 'mseSave' } as unknown as UiMessage);
  $<HTMLSpanElement>('mse-status').textContent = res?.ok ? t('mseSaved') : (res?.error ?? '');
  void refreshMse();
});
$<HTMLButtonElement>('mse-stop').addEventListener('click', async () => {
  await ask({ kind: 'mseDisarm' } as unknown as UiMessage);
  void refreshMse();
});
startMsePolling();

/** A host phase in the UI language. */
function phaseText(phase: string): string {
  const key = phaseKey(phase);
  return key ? t(key) : phase;
}

function showUpdateStatus(st: UpdateStatus | undefined): void {
  const el = $<HTMLParagraphElement>('update-status');
  const rollback = $<HTMLButtonElement>('update-rollback');
  if (!st?.available) {
    el.textContent = t('updateUnavailable');
    rollback.hidden = true;
    return;
  }
  const lines: string[] = [];
  if (st.checking) lines.push(t('updateChecking'));
  lines.push(t('updateVersions', st.hostVersion ?? '?', st.ytdlp || '–'));
  if (st.hostStaged || st.ytdlpStaged) lines.push(t('updateStaged', [st.hostStaged, st.ytdlpStaged && `yt-dlp ${st.ytdlpStaged}`].filter(Boolean).join(', ')));
  if (st.hostApplied) lines.push(t('updateApplied', st.hostApplied));
  if (st.lastCheck && !st.lastCheck.startsWith('0001')) lines.push(t('updateLastCheck', new Date(st.lastCheck).toLocaleString()));
  if (!st.installed) lines.push(t('updateDevCopy'));
  if (st.lastError) lines.push(t('updateError', st.lastError.slice(0, 160)));
  el.textContent = lines.join(' · ');
  rollback.hidden = !st.hostPrevious || !st.installed;
}

async function refreshUpdateStatus(): Promise<UpdateStatus | undefined> {
  const res = await ask<HostReply<UpdateStatus>>({ kind: 'update', action: 'status' });
  showUpdateStatus(res?.ok ? res.data : undefined);
  return res?.data;
}

$<HTMLButtonElement>('update-check').addEventListener('click', async () => {
  const btn = $<HTMLButtonElement>('update-check');
  btn.disabled = true;
  const res = await ask<HostReply<UpdateStatus>>({ kind: 'update', action: 'check' });
  showUpdateStatus(res?.data);
  // The check runs in the host; poll until its time stamp moves.
  const before = res?.data?.lastCheck;
  for (let i = 0; i < 60; i++) {
    await new Promise((r) => setTimeout(r, 3000));
    const st = await refreshUpdateStatus();
    if (st?.lastCheck !== before) break;
  }
  btn.disabled = false;
});
$<HTMLButtonElement>('update-rollback').addEventListener('click', async () => {
  const res = await ask<HostReply<UpdateStatus>>({ kind: 'update', action: 'rollback' });
  if (res?.ok) showUpdateStatus(res.data);
  else $<HTMLParagraphElement>('update-status').textContent = t('updateError', res?.error ?? '');
});

$<HTMLButtonElement>('capture-export').addEventListener('click', async () => {
  const res = await ask<{ ok: boolean; entries?: unknown[] }>({ kind: 'adapterCapture', action: 'export' });
  const entries = res?.entries ?? [];
  const file = {
    note: 'Quick Download adapter capture: JSON structure only (keys and value types). No values, cookies or personal data.',
    extensionVersion: chrome.runtime.getManifest().version,
    adapters: ADAPTER_RULES.map((r) => ({ site: r.site, verified: r.verified })),
    entries,
  };
  const url = URL.createObjectURL(new Blob([JSON.stringify(file, null, 1)], { type: 'application/json' }));
  const a = document.createElement('a');
  a.href = url;
  a.download = `quick-download-adapter-capture-${new Date().toISOString().slice(0, 10)}.json`;
  a.click();
  setTimeout(() => URL.revokeObjectURL(url), 5000);
});
$<HTMLButtonElement>('capture-clear').addEventListener('click', async () => {
  await ask({ kind: 'adapterCapture', action: 'clear' });
  await refreshCaptureCount();
});
for (const [id, key] of toggles) {
  $<HTMLInputElement>(id).addEventListener('change', (e) => {
    void save({ [key]: (e.target as HTMLInputElement).checked } as Partial<Settings>);
  });
}

function numberSetting(id: string, key: keyof Settings, min: number, max: number): void {
  $<HTMLInputElement>(id).addEventListener('change', (e) => {
    const input = e.target as HTMLInputElement;
    const value = Math.min(max, Math.max(min, Math.round(Number(input.value) || 0)));
    input.value = String(value);
    void save({ [key]: value } as Partial<Settings>);
  });
}
numberSetting('set-minsize', 'minFileSizeKB', 0, 1048576);
numberSetting('set-cleanup-days', 'partialCleanupDays', 0, 365);
numberSetting('set-fab-margin', 'floatingButtonMargin', FLOATING_BUTTON_MARGIN_MIN, FLOATING_BUTTON_MARGIN_MAX);

$<HTMLSelectElement>('set-minimage').addEventListener('change', (e) => {
  void save({ minImageBytes: Number((e.target as HTMLSelectElement).value) });
});
$<HTMLSelectElement>('set-quality').addEventListener('change', (e) => {
  void save({ defaultQuality: (e.target as HTMLSelectElement).value as Quality });
  renderItems();
});
$<HTMLSelectElement>('set-fab-position').addEventListener('change', (e) => {
  void save({ floatingButtonPosition: (e.target as HTMLSelectElement).value as FloatingButtonPosition });
});
$<HTMLTextAreaElement>('set-cookies').addEventListener('change', (e) => {
  const area = e.target as HTMLTextAreaElement;
  const cookieAllowlist = parseDomainList(area.value);
  area.value = cookieAllowlist.join('\n');
  showCookieStatus(cookieAllowlist);
  void save({ cookieAllowlist });
});

// Keep every open surface in step (popup, side panel, downloads page).
chrome.storage.onChanged.addListener((changes, area) => {
  if (area !== 'local' || !changes.settings) return;
  const next = changes.settings.newValue as Settings | undefined;
  if (!next) return;
  const languageChanged = next.language !== settings?.language;
  settings = next;
  applyEnabled(next.enabled !== false);
  applyTheme(next.theme ?? 'system');
  if (normaliseLayout(next.detectedLayout) !== layout) applyLayout(normaliseLayout(next.detectedLayout));
  if (languageChanged) void retranslate(next.language);
});

addEventListener('pagehide', () => {
  closing = true;
  hover.hide();
  lightbox.close();
  for (const timer of cleanupTimers.values()) clearTimeout(timer);
  cleanupTimers.clear();
  progressPort?.disconnect();
  progressPort = null;
});

// ------------------------------------------------------------------------ boot

void (async () => {
  if (IS_PANEL) document.documentElement.classList.add('panel');
  if (IS_PAGE) document.documentElement.classList.add('page');
  if (IS_PANEL || IS_PAGE) $('panel-btn').hidden = true;
  if (IS_PAGE) $('page-btn').hidden = true;

  settings = await ask<Settings>({ kind: 'getSettings' });
  await initI18n(settings?.language);
  applyI18n();
  if (settings) fillSettings(settings);
  showView(view);

  const [tab] = await chrome.tabs.query({ active: true, currentWindow: true });
  // The downloads page is itself the active tab; its Detected view shows all.
  currentTabId = IS_PAGE ? undefined : tab?.id;
  if (IS_PAGE) scope = 'all';

  const snapshot = await ask<{ jobs?: JobProgress[]; status?: HostStatus }>({ kind: 'progress' });
  if (snapshot) onSnapshot({ type: 'snapshot', jobs: snapshot.jobs ?? [], status: snapshot.status ?? status });
  subscribe();
  await refreshItems(settings?.enabled !== false && !IS_PAGE);
})();
