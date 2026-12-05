/**
 * Quick Download - MV3 service worker.
 *
 * Responsibilities:
 *   1. Sniff network responses for downloadable media, including the streaming
 *      manifests (HLS/DASH) that modern sites hide their video behind.
 *   2. Scan the page (content.ts) when a UI opens: thumbnails, and page images
 *      and videos as entries of their own.
 *   3. Optionally take over downloads Chrome starts itself.
 *   4. Talk to qd-host over one Native Messaging port (hostClient.ts): queue
 *      downloads, relay progress to the UI, announce finished ones.
 *
 * Detection notes (MV3 reality check):
 *   - Blocking webRequest is gone in MV3, but OBSERVING responses is not:
 *     onHeadersReceived still fires and gives us Content-Type and
 *     Content-Length, which a URL pattern alone cannot.
 *   - Streaming video never appears as a single file. The page fetches a
 *     manifest (.m3u8 / .mpd) and then thousands of segments, and plays the
 *     result from a blob: URL. The MANIFEST is the downloadable handle.
 *   - A service worker is killed when idle, so detection state lives in
 *     chrome.storage.session, never in module scope. The host connection is
 *     the exception: while its port is open the worker stays alive.
 */

import {
  captureEntries,
  clearCapture,
  forgetTab,
  ingest,
  itemsFor,
  mediaForTab,
  pickForPage,
  rulesForUrl,
  toItem,
} from './adapters/registry.js';
import type { AdapterMedia } from './adapters/types.js';
import { errorText, installContextMenus, registerContextMenus } from './contextMenu.js';
import { RELOADED_FOR_KEY, shouldReload } from './update.js';
import { createMseControl, isMseMessage } from './mseControl.js';
import { PREVIEW_COOKIE_RULE_ID, fromOwnPages, previewCookieRule } from './preview.js';
import {
  HostClient,
  hasActiveJobs,
  snapshotStates,
  terminalTransitions,
} from './hostClient.js';
import {
  classify,
  cleanPageUrl,
  guessName,
  hostInList,
  isFeedPage,
  isSiteHost,
  isWatchPageUrl,
  isYouTubeHost,
  itemsFromScan,
  MIN_PAGE_IMAGE_EDGE,
  pageDownloadTarget,
  sniffDecision,
  youTubeThumbnail,
  youTubeVideoId,
  IMAGE_EXT_RE,
  MEDIA_EXT_RE,
} from './filters.js';
import { initI18n, t } from './i18n.js';
import {
  ERROR_DRM,
  ERROR_NEED_PERMALINK,
  NATIVE_HOST,
  PROGRESS_PORT,
  migrateSettings,
  type DownloadRequest,
  type HostCookie,
  type HostReply,
  type JobProgress,
  type LinkLevels,
  type MediaItem,
  type ProgressPush,
  type Quality,
  type ScanResult,
  type Settings,
  type StreamType,
  type UiMessage,
} from './types.js';

const STORAGE_KEY = 'mediaItems';
const SETTINGS_KEY = 'settings';
const MAX_ITEMS = 300;
/**
 * Thumbnails are data: URLs. chrome.storage.session has a ~10 MB quota, so we
 * keep only the newest ones and drop the rest to stay far below it.
 */
const MAX_THUMBNAILS = 40;

// ---------------------------------------------------------------------------
// Storage helpers (session storage survives SW restarts, not browser restarts)
// ---------------------------------------------------------------------------

async function getItems(): Promise<MediaItem[]> {
  const bag = await chrome.storage.session.get(STORAGE_KEY);
  return (bag[STORAGE_KEY] as MediaItem[]) ?? [];
}

async function setItems(items: MediaItem[]): Promise<void> {
  const trimmed = items.slice(0, MAX_ITEMS);
  let dataUrls = 0;
  for (const item of trimmed) {
    if (item.thumbnail?.startsWith('data:')) {
      dataUrls++;
      if (dataUrls > MAX_THUMBNAILS) delete item.thumbnail;
    }
  }
  try {
    await chrome.storage.session.set({ [STORAGE_KEY]: trimmed });
  } catch (err) {
    console.warn('[quick-download] session storage full, dropping thumbnails', err);
    for (const item of trimmed) {
      if (item.thumbnail?.startsWith('data:')) delete item.thumbnail;
    }
    await chrome.storage.session.set({ [STORAGE_KEY]: trimmed });
  }
}

async function getSettings(): Promise<Settings> {
  const bag = await chrome.storage.local.get(SETTINGS_KEY);
  return migrateSettings(bag[SETTINGS_KEY] as Partial<Settings> | undefined);
}

async function saveSettings(patch: Partial<Settings>): Promise<Settings> {
  const next = { ...(await getSettings()), ...patch };
  await chrome.storage.local.set({ [SETTINGS_KEY]: next });
  return next;
}

/** Master switch. Every sniffing entry point checks this first. */
async function isEnabled(): Promise<boolean> {
  return (await getSettings()).enabled !== false;
}

/** Loads the UI language; resolves before anything shows text. */
let i18nReady: Promise<unknown> = (async () => initI18n((await getSettings()).language))();

/**
 * Greys out the toolbar icon while sniffing is off, by desaturating the real
 * PNG at runtime with an OffscreenCanvas rather than shipping a second set.
 */
async function paintActionIcon(enabled: boolean): Promise<void> {
  try {
    await i18nReady;
    if (enabled) {
      await chrome.action.setIcon({
        path: { 16: 'icons/icon16.png', 32: 'icons/icon32.png', 48: 'icons/icon48.png', 128: 'icons/icon128.png' },
      });
      await chrome.action.setTitle({ title: t('appName') });
      return;
    }
    const imageData: Record<number, ImageData> = {};
    for (const size of [16, 32, 48]) {
      const response = await fetch(chrome.runtime.getURL(`icons/icon${size}.png`));
      const bitmap = await createImageBitmap(await response.blob());
      const canvas = new OffscreenCanvas(size, size);
      const ctx = canvas.getContext('2d');
      if (!ctx) continue;
      ctx.filter = 'grayscale(1) opacity(0.45)';
      ctx.drawImage(bitmap, 0, 0, size, size);
      imageData[size] = ctx.getImageData(0, 0, size, size);
      bitmap.close();
    }
    await chrome.action.setIcon({ imageData });
    await chrome.action.setTitle({ title: t('actionTitleOff') });
  } catch (err) {
    console.debug('[quick-download] could not repaint the action icon', err);
  }
}

// ---------------------------------------------------------------------------
// The host
// ---------------------------------------------------------------------------

/** The most recent snapshot, replayed to a UI the moment it opens. */
let latestJobs: JobProgress[] = [];

/**
 * The state each job was in when we last looked. In memory on purpose: if
 * the worker restarts, a job that finished meanwhile is history, not news.
 */
let lastStates = new Map<string, string>();

/** UIs currently listening. */
const uiPorts = new Set<chrome.runtime.Port>();

const host = new HostClient({
  connect: () => chrome.runtime.connectNative(NATIVE_HOST) as unknown as import('./hostClient.js').PortLike,
  lastError: () => chrome.runtime.lastError?.message,
  helloFields: async () => {
    const settings = await getSettings();
    return {
      cleanupDays: settings.partialCleanupDays,
      extVersion: chrome.runtime.getManifest().version,
      autoUpdate: settings.autoUpdate !== false,
    };
  },
  onSnapshot: (jobs) => void onSnapshot(jobs),
  onStatus: (status) => {
    pushToUi();
    if (status.hello?.installedExtension) void maybeReload(status.hello.installedExtension);
  },
  onEvent: (name, data) => {
    if (name === 'updated' && (data as { extension?: boolean } | undefined)?.extension) {
      void maybeReload((data as { host?: string }).host);
    }
  },
});

// ---------------------------------------------------------------------------
// Self-update: the host replaced the extension files; reload into them
// ---------------------------------------------------------------------------

let reloadWanted: string | undefined;

async function maybeReload(installed: string | undefined): Promise<void> {
  const got = await chrome.storage.local.get(RELOADED_FOR_KEY);
  if (!shouldReload(installed, chrome.runtime.getManifest().version, got[RELOADED_FOR_KEY] as string | undefined)) return;
  reloadWanted = installed;
  reloadWhenQuiet();
}

/** Reloading closes every open panel, so wait until none is open. */
function reloadWhenQuiet(): void {
  if (!reloadWanted || uiPorts.size > 0) return;
  const version = reloadWanted;
  reloadWanted = undefined;
  void chrome.storage.local.set({ [RELOADED_FOR_KEY]: version }).then(() => {
    console.info('[quick-download] extension files updated to %s; reloading', version);
    chrome.runtime.reload();
  });
}

async function onSnapshot(jobs: JobProgress[]): Promise<void> {
  latestJobs = jobs;
  const finished = terminalTransitions(lastStates, jobs);
  lastStates = snapshotStates(jobs);
  for (const job of finished) await announce(job);

  // While the host works, the port stays open: closing it would stop the
  // downloads (the host treats EOF as "the browser went away").
  if (hasActiveJobs(jobs)) {
    host.hold('jobs');
    host.release('enqueue');
  } else {
    host.release('jobs');
  }
  pushToUi();
}

/** Keeps the port up between queuing a download and the host reporting it. */
function holdForEnqueue(): void {
  host.hold('enqueue');
  setTimeout(() => host.release('enqueue'), ENQUEUE_HOLD_MS);
}
const ENQUEUE_HOLD_MS = 30_000;

/** One notification per job, per outcome. */
async function announce(job: JobProgress): Promise<void> {
  if (job.state === 'canceled') return; // the user did that on purpose
  const settings = await getSettings();
  if (settings.notifyOnComplete === false) return;
  if (await alreadyNotified(job.id)) return;
  await i18nReady;
  const ok = job.state === 'completed';
  const name = job.filename || job.url;
  const why = job.errorCode ? errorText({ errorCode: job.errorCode, error: job.error }, t) : job.error ?? '';
  try {
    chrome.notifications.create(`qd-${job.id}`, {
      type: 'basic',
      iconUrl: chrome.runtime.getURL('icons/icon128.png'),
      title: ok ? t('notifyComplete') : t('notifyFailed'),
      message: ok ? name : `${name}\n${why}`.trim(),
      silent: false,
    });
  } catch (err) {
    console.debug('[quick-download] notification failed', err);
  }
}

/** Job ids already announced, in session storage so a respawn cannot repeat them. */
const NOTIFIED_KEY = 'notifiedJobs';

async function alreadyNotified(id: string): Promise<boolean> {
  try {
    const bag = await chrome.storage.session.get(NOTIFIED_KEY);
    const ids = (bag[NOTIFIED_KEY] as string[] | undefined) ?? [];
    if (ids.includes(id)) return true;
    await chrome.storage.session.set({ [NOTIFIED_KEY]: [...ids, id].slice(-200) });
    return false;
  } catch {
    return false;
  }
}

/**
 * Cookies for a download, only for domains the user allowed.
 *
 * Forwarding a session to a local process is the most sensitive thing this
 * extension does, and most media needs none; on YouTube cookies even trip the
 * anti-bot check. So nothing is sent unless the download URL or the page it
 * came from is on the allowlist (default: Instagram and Facebook). Both sets
 * are sent with their domains: the host's HTTP engine sends each cookie only
 * where it belongs, and yt-dlp gets them as a private cookies.txt.
 */
/**
 * The cookie store a tab uses. An incognito tab (or a profile's other store)
 * has its own cookies: reading the default store there would send the wrong
 * session, or none - which is how a logged-in Instagram story fails with
 * "You need to log in".
 */
async function storeIdFor(tabId: number | undefined): Promise<string | undefined> {
  if (tabId === undefined || tabId < 0) return undefined;
  try {
    const stores = await chrome.cookies.getAllCookieStores();
    return stores.find((s) => s.tabIds.includes(tabId))?.id;
  } catch {
    return undefined;
  }
}

async function cookiesFor(settings: Settings, url: string, pageUrl?: string, tabId?: number): Promise<HostCookie[]> {
  const storeId = await storeIdFor(tabId);
  const allowlist = settings.cookieAllowlist ?? [];
  const targets = [url, pageUrl].filter((u): u is string => !!u && hostInList(u, allowlist));
  const out = new Map<string, HostCookie>();
  for (const target of targets) {
    try {
      for (const c of await chrome.cookies.getAll(storeId ? { url: target, storeId } : { url: target })) {
        out.set(`${c.domain}|${c.path}|${c.name}`, {
          domain: c.domain,
          hostOnly: c.hostOnly,
          path: c.path,
          secure: c.secure,
          httpOnly: c.httpOnly,
          name: c.name,
          value: c.value,
          expirationDate: c.expirationDate,
        });
      }
    } catch {
      /* no access to that URL's cookies */
    }
  }
  return [...out.values()];
}

/**
 * Sends one URL to the engine, carrying the browser context (referrer,
 * cookies, user agent) so protected media resolves the way it did in the page.
 */
async function startDownload(
  url: string,
  opts: {
    filename?: string;
    pageUrl?: string;
    kind?: StreamType;
    mime?: string;
    title?: string;
    quality?: Quality;
    /** The tab it came from, so its own cookie store is used. */
    tabId?: number;
    /** A 'pair' job's audio track. */
    audioUrl?: string;
    /** The post page, for the host's one-time yt-dlp fallback. */
    fallbackUrl?: string;
  } = {},
): Promise<HostReply> {
  const settings = await getSettings();
  const request: DownloadRequest = {
    url,
    filename: opts.filename,
    referrer: opts.pageUrl,
    cookies: await cookiesFor(settings, url, opts.pageUrl, opts.tabId),
    userAgent: navigator.userAgent,
    kind: opts.kind ?? classify(url, opts.mime ?? ''),
    mime: opts.mime,
    title: opts.title,
    quality: opts.quality ?? settings.defaultQuality,
    savePath: settings.savePath || undefined,
    audioUrl: opts.audioUrl,
    fallbackUrl: opts.fallbackUrl,
  };
  const reply = await host.request('enqueue', { request });
  if (reply.ok) holdForEnqueue();
  const result: HostReply = { ...reply, errorCode: reply.errorCode ?? host.currentStatus.errorCode };
  await flash(reply.ok ? '✓' : '!', reply.ok ? '#22c55e' : '#ef4444');
  if (!reply.ok) console.warn('[quick-download] the engine refused the job:', reply.error);
  return result;
}

/** Resume, retry and the rest; resume and retry carry fresh cookies. */
async function jobAction(action: string, jobId: string): Promise<HostReply> {
  if (action === 'resume' || action === 'retry') {
    const job = latestJobs.find((j) => j.id === jobId);
    const cookies = job ? await cookiesFor(await getSettings(), job.url, job.referrer) : [];
    const reply = await host.request(action, { jobId, cookies });
    if (reply.ok) holdForEnqueue();
    return reply;
  }
  return host.request(action, { jobId });
}

async function flash(text: string, color: string): Promise<void> {
  await chrome.action.setBadgeText({ text });
  await chrome.action.setBadgeBackgroundColor({ color });
  setTimeout(() => void refreshBadge(), 1500);
}

async function refreshBadge(): Promise<void> {
  const [tab] = await chrome.tabs.query({ active: true, currentWindow: true });
  const items = await getItems();
  const mine = tab?.id ? items.filter((i) => i.tabId === tab.id) : items;
  await chrome.action.setBadgeText({ text: mine.length ? String(mine.length) : '' });
  await chrome.action.setBadgeBackgroundColor({ color: '#6ea8fe' });
}

function labelKeyFor(streamType: StreamType): string | undefined {
  switch (streamType) {
    case 'hls':
      return 'labelHls';
    case 'dash':
      return 'labelDash';
    case 'site':
      return 'labelPage';
    default:
      return undefined;
  }
}

// ---------------------------------------------------------------------------
// Detection
// ---------------------------------------------------------------------------

async function remember(...found: MediaItem[]): Promise<void> {
  if (!found.length) return;
  const items = await getItems();
  for (const item of found) {
    // Same URL in the same tab is the same file: refresh it instead of piling
    // up. This stops a live HLS playlist, re-fetched every few seconds, from
    // producing hundreds of identical entries.
    const existing = items.findIndex((i) => i.url === item.url && i.tabId === item.tabId);
    if (existing >= 0) {
      const prev = items[existing];
      items[existing] = {
        ...prev,
        ...item,
        id: prev.id,
        // A network find knows the size and type; keep them.
        size: item.size || prev.size,
        mime: item.mime || prev.mime,
        source: prev.source === 'network' ? 'network' : item.source,
        thumbnail: prev.thumbnail ?? item.thumbnail,
      };
    } else {
      items.unshift(item);
    }
  }
  await setItems(items);
  await refreshBadge();
}

chrome.webRequest.onHeadersReceived.addListener(
  (details) => {
    // Fire and forget: an observer must never delay the response.
    void inspect(details);
  },
  { urls: ['http://*/*', 'https://*/*'] },
  ['responseHeaders'],
);

async function inspect(details: chrome.webRequest.WebResponseHeadersDetails): Promise<void> {
  try {
    if (details.statusCode >= 400) return;
    // Our own pages' thumbnails and previews are not new finds.
    if (fromOwnPages(details.initiator, chrome.runtime.id)) return;
    if (!(await isEnabled())) return;

    const headers = details.responseHeaders ?? [];
    const header = (name: string): string => headers.find((h) => h.name.toLowerCase() === name)?.value ?? '';
    const mime = header('content-type').split(';')[0].trim().toLowerCase();
    const size = Number.parseInt(header('content-length') || '0', 10) || 0;
    const settings = await getSettings();

    const decision = sniffDecision(details.url, mime, size, {
      smartFilter: settings.smartFilter !== false,
      minBytes: Math.max(0, (settings.minFileSizeKB ?? 0) * 1024),
      imageMinBytes: settings.minImageBytes ?? 0,
      captureImages: settings.captureImages,
      captureStreams: settings.captureStreams,
    });
    if (!decision.keep) {
      console.debug('[quick-download] ignored (%s): %s', decision.reason, details.url);
      return;
    }
    const { streamType, kind } = decision;

    let pageUrl = '';
    let pageTitle = '';
    if (details.tabId >= 0) {
      try {
        const tab = await chrome.tabs.get(details.tabId);
        pageUrl = tab.url ?? '';
        pageTitle = tab.title ?? '';
      } catch {
        /* tab already gone */
      }
    }

    // On a video page of an extractor site, a stray media/manifest request is
    // not the download the user wants - the page entry is, so YouTube shows
    // one row instead of a dozen CDN URLs. Images stay: a photo post's photos
    // are exactly what the user came for, and yt-dlp cannot fetch them.
    if (kind !== 'image' && pageUrl && isSiteHost(pageUrl) && isWatchPageUrl(pageUrl)) {
      console.debug('[quick-download] ignored (extractor page owns this tab): %s', details.url);
      return;
    }

    await remember({
      id: `${details.tabId}:${details.url}`,
      url: details.url,
      filename: guessName(details.url, kind, pageTitle),
      kind,
      streamType,
      mime,
      size,
      tabId: details.tabId,
      pageUrl,
      pageTitle,
      seenAt: Date.now(),
      labelKey: labelKeyFor(streamType),
      source: 'network',
    });
  } catch (e) {
    console.debug('[quick-download] inspect failed', e);
  }
}

// Forget a tab's finds when it goes away.
chrome.tabs.onRemoved.addListener(async (tabId) => {
  await forgetTab(tabId);
  await mse.tabClosed(tabId);
  const items = await getItems();
  await setItems(items.filter((i) => i.tabId !== tabId));
  await refreshBadge();
});

chrome.tabs.onActivated.addListener(() => void refreshBadge());

// ---------------------------------------------------------------------------
// Page scan: thumbnails and page media
// ---------------------------------------------------------------------------

/** Injects content.ts (idempotent) and asks it to scan the DOM. */
async function scanTab(tabId: number): Promise<ScanResult | null> {
  if (!(await isEnabled())) return null;
  try {
    await chrome.scripting.executeScript({ target: { tabId }, files: ['js/content.js'] });
  } catch (err) {
    // chrome:// pages, the web store and PDFs refuse injection.
    console.debug('[quick-download] cannot inject scanner', err);
    return null;
  }
  try {
    return (await chrome.tabs.sendMessage(tabId, { kind: 'qd-scan' }, { frameId: 0 })) as ScanResult;
  } catch (err) {
    console.debug('[quick-download] scanner did not answer', err);
    return null;
  }
}

/**
 * Adds the page's own images and videos to the list, and gives sniffed
 * entries a preview. A sniffed HLS manifest and the <video> playing it share
 * no URL (the element plays a blob:), so streams take the page's video frame,
 * or its artwork when the frame is cross-origin.
 */
async function scanAndMerge(tabId: number): Promise<void> {
  const settings = await getSettings();
  if (!settings.captureThumbnails) return;
  const scan = await scanTab(tabId);
  if (!scan) return;

  await remember(
    ...itemsFromScan(scan, tabId, { captureImages: settings.captureImages, minImageEdge: MIN_PAGE_IMAGE_EDGE }),
  );

  if (!scan.media?.length && !scan.pageThumbnail) return;
  const items = await getItems();
  const videoThumb = scan.media.find((m) => m.tag === 'video' && m.thumbnail)?.thumbnail;
  const videoMeta = scan.media.find((m) => m.tag === 'video');
  let changed = false;
  for (const item of items) {
    if (item.tabId !== tabId || item.thumbnail) continue;
    const exact = scan.media.find((m) => m.src && m.src === item.url);
    if (exact?.thumbnail) {
      item.thumbnail = exact.thumbnail;
      item.duration ??= exact.duration;
      item.width ??= exact.width;
      item.height ??= exact.height;
      changed = true;
      continue;
    }
    if (item.kind === 'stream') {
      const thumb = videoThumb ?? scan.pageThumbnail;
      if (thumb) {
        item.thumbnail = thumb;
        item.duration ??= videoMeta?.duration;
        item.width ??= videoMeta?.width;
        item.height ??= videoMeta?.height;
        changed = true;
      }
      continue;
    }
    if (item.kind === 'image') {
      item.thumbnail = item.url;
      changed = true;
    }
  }
  if (changed) await setItems(items);
}

/** A page on a known site is itself downloadable via yt-dlp. */
async function pageItemFor(tabId: number): Promise<MediaItem | null> {
  try {
    const tab = await chrome.tabs.get(tabId);
    const raw = tab.url ?? '';
    if (!isWatchPageUrl(raw)) return null;
    const url = cleanPageUrl(raw);
    return {
      id: `site:${tabId}:${url}`,
      url,
      filename: guessName(url, 'stream', tab.title),
      kind: 'stream',
      streamType: 'site',
      mime: '',
      size: 0,
      tabId,
      pageUrl: url,
      pageTitle: tab.title ?? '',
      seenAt: Date.now(),
      thumbnail: youTubeThumbnail(youTubeVideoId(url)) ?? tab.favIconUrl,
      labelKey: isYouTubeHost(url) ? 'labelYouTube' : 'labelThisPage',
    };
  } catch {
    return null;
  }
}

// ---------------------------------------------------------------------------
// Taking over Chrome's own downloads (opt-in, IDM style)
// ---------------------------------------------------------------------------

chrome.downloads.onDeterminingFilename.addListener((item, suggest) => {
  void (async () => {
    const settings = await getSettings();
    const eligible =
      settings.enabled !== false &&
      settings.interceptChromeDownloads &&
      /^https?:/.test(item.url) &&
      (MEDIA_EXT_RE.test(item.url) ||
        IMAGE_EXT_RE.test(item.url) ||
        item.mime?.startsWith('video/') ||
        item.mime?.startsWith('audio/'));
    // We owe Chrome exactly one suggest() call either way; an unanswered
    // callback wedges the download system for every other listener.
    suggest();
    if (!eligible) return;
    await chrome.downloads.cancel(item.id).catch(() => undefined);
    await chrome.downloads.erase({ id: item.id }).catch(() => undefined);
    await startDownload(item.finalUrl || item.url, {
      filename: item.filename ? item.filename.split(/[\\/]/).pop() : undefined,
      pageUrl: item.referrer,
      mime: item.mime,
    });
  })();
  return true;
});

// ---------------------------------------------------------------------------
// Lifecycle, side panel and context menu
// ---------------------------------------------------------------------------

const DOWNLOADS_PAGE = 'panel.html?view=downloads&page=1';

async function openDownloadsPage(): Promise<void> {
  const url = chrome.runtime.getURL(DOWNLOADS_PAGE);
  const [existing] = await chrome.tabs.query({ url: chrome.runtime.getURL('panel.html*') });
  if (existing?.id !== undefined) {
    await chrome.tabs.update(existing.id, { active: true });
    if (existing.windowId !== undefined) await chrome.windows.update(existing.windowId, { focused: true });
    return;
  }
  await chrome.tabs.create({ url });
}

async function configureSidePanel(): Promise<void> {
  try {
    await chrome.sidePanel.setOptions({ path: 'panel.html?panel=1', enabled: true });
  } catch (err) {
    console.debug('[quick-download] side panel unavailable', err);
  }
}

async function setUp(): Promise<void> {
  await i18nReady;
  await paintActionIcon(await isEnabled());
  await configureSidePanel();
  // installContextMenus clears before it creates, so replaying it repairs a
  // profile whose menus were lost and applies the current language.
  installContextMenus((key) => t(key));
}

/**
 * Previews in our own pages (thumbnails, hover, lightbox) must not carry the
 * user's cookies: Chrome sends them from an extension page even for
 * crossorigin="anonymous". A session rule strips them. Session rules last
 * until the browser closes, so it is (re)installed every time the worker starts.
 */
async function installPreviewCookieRule(): Promise<void> {
  try {
    await chrome.declarativeNetRequest.updateSessionRules({
      removeRuleIds: [PREVIEW_COOKIE_RULE_ID],
      addRules: [previewCookieRule(chrome.runtime.id)],
    });
  } catch (err) {
    console.warn('[quick-download] preview cookie rule not installed', err);
  }
}
void installPreviewCookieRule();

chrome.runtime.onStartup.addListener(() => void setUp());
chrome.runtime.onInstalled.addListener(() => {
  void (async () => {
    // Store migrated settings once, so v1's values are converted for good.
    await saveSettings({});
    await setUp();
  })();
});

/**
 * Registered at the top level: a context-menu click is one of the events that
 * wakes a sleeping worker, and a listener added later would miss it.
 */
registerContextMenus({
  startDownload: (url, opts) => startDownload(url, opts),
  openDownloadsPage,
  linksAt: async (tabId, frameId) => {
    const reply = (await chrome.tabs.sendMessage(tabId, { kind: 'qd-links' }, { frameId })) as
      | { links?: LinkLevels }
      | undefined;
    return reply?.links;
  },
  notificationsEnabled: async () => (await getSettings()).notifyOnComplete !== false,
  t: (key, ...subs) => t(key, ...subs),
});

// ---------------------------------------------------------------------------
// Fan-out to the UI
// ---------------------------------------------------------------------------

let pushPending = false;
/** ~4 repaints a second is smooth; the host's full rate is not worth relaying. */
const UI_PUSH_MS = 250;

function pushToUi(): void {
  if (uiPorts.size === 0 || pushPending) return;
  pushPending = true;
  setTimeout(() => {
    pushPending = false;
    const message: ProgressPush = { type: 'snapshot', jobs: latestJobs, status: host.currentStatus };
    for (const port of uiPorts) {
      try {
        port.postMessage(message);
      } catch {
        uiPorts.delete(port);
      }
    }
  }, UI_PUSH_MS);
}

chrome.runtime.onConnect.addListener((port) => {
  if (port.name !== PROGRESS_PORT) return;
  uiPorts.add(port);
  // An open download UI is the second reason to keep the host connected:
  // the user is looking at the list and expects it to be live.
  host.hold('ui');
  void (async () => {
    const hello = await host.request('list');
    if (hello.ok) latestJobs = ((hello.data as { jobs?: JobProgress[] })?.jobs ?? latestJobs);
    lastStates = snapshotStates(latestJobs);
    try {
      port.postMessage({ type: 'snapshot', jobs: latestJobs, status: host.currentStatus } satisfies ProgressPush);
    } catch {
      /* closed already */
    }
  })();
  port.onDisconnect.addListener(() => {
    uiPorts.delete(port);
    if (uiPorts.size === 0) {
      host.release('ui');
      reloadWhenQuiet();
    }
  });
});

// ---------------------------------------------------------------------------
// UI requests
// ---------------------------------------------------------------------------

// ---------------------------------------------------------------------------
// Site adapters (Instagram, Facebook, X, TikTok)
// ---------------------------------------------------------------------------

/** Adapter finds for a tab's Detected list; asks the page to re-read its embedded JSON first. */
async function adapterItems(tabId: number): Promise<MediaItem[]> {
  const settings = await getSettings();
  if (!settings.siteAdapters) return [];
  let tab: chrome.tabs.Tab;
  try {
    tab = await chrome.tabs.get(tabId);
  } catch {
    return [];
  }
  if (!rulesForUrl(tab.url)) return [];
  try {
    await chrome.tabs.sendMessage(tabId, { kind: 'adapterRescan' }, { frameId: 0 });
    // Let the bodies it sent be ingested before reading them back.
    await new Promise((r) => setTimeout(r, 150));
  } catch {
    /* no bridge in this tab yet (opened before the extension loaded) */
  }
  return itemsFor(await mediaForTab(tabId), tab.url ?? '', tabId, tab.title ?? '');
}

/** Sends one adapter find to the engine. */
async function startAdapterDownload(m: AdapterMedia, total: number, tabId: number | undefined, title?: string): Promise<HostReply> {
  if (m.drm) return { ok: false, errorCode: ERROR_DRM, error: t('errDrm') };
  const item = toItem(m, tabId ?? -1, title ?? '', total);
  return startDownload(item.url, {
    filename: item.filename,
    pageUrl: m.postUrl,
    kind: item.streamType,
    title,
    tabId,
    audioUrl: item.audioUrl,
    fallbackUrl: m.postUrl,
  });
}

/**
 * The floating button on an adapter site: the post's media from the adapter,
 * when it has them. null = the adapter found nothing; the caller goes on to
 * yt-dlp exactly as before.
 */
async function adapterDownloadFromPage(
  message: Extract<UiMessage, { kind: 'downloadFromPage' }>,
  tabId: number | undefined,
): Promise<HostReply | null> {
  const settings = await getSettings();
  const rules = rulesForUrl(message.pageUrl);
  if (!settings.siteAdapters || !rules || tabId === undefined) return null;
  const target = pageDownloadTarget({ ...message, streamType: 'site' });
  const postUrl = target.url ?? message.pageUrl ?? '';
  const known = await mediaForTab(tabId);
  let picked = pickForPage(known, rules, postUrl, message.duration);
  // A direct <video src> on the page that the adapter also knows: same media.
  if (!picked.length && message.streamType !== 'site') {
    picked = known.filter((m) => m.url === message.url || m.tracks?.video === message.url).slice(0, 1);
  }
  if (!picked.length) {
    console.debug('[quick-download] adapter %s: nothing known for %s; using yt-dlp', rules.site, postUrl);
    return null;
  }
  let last: HostReply = { ok: false };
  for (const m of picked) {
    last = await startAdapterDownload(m, picked.length, tabId, message.title);
    if (!last.ok) break;
  }
  return last;
}

// Experimental MSE recorder (off unless enabled in Settings).
const mse = createMseControl({
  request: (type, fields) => host.request(type, fields),
  hold: (reason) => host.hold(reason),
  release: (reason) => host.release(reason),
  enabled: async () => (await getSettings()).mseRecorder === true,
  text: (key) => t(key),
});

chrome.runtime.onMessage.addListener((message: UiMessage, sender, sendResponse) => {
  if (isMseMessage(message as { kind?: unknown })) {
    void mse
      .handle(message as unknown as Parameters<typeof mse.handle>[0], sender)
      .then(sendResponse, (err: Error) => sendResponse({ ok: false, error: err.message }));
    return true;
  }
  void (async () => {
    switch (message.kind) {
      case 'list': {
        if (message.withThumbnails && message.tabId !== undefined) await scanAndMerge(message.tabId);
        const items = await getItems();
        const scoped = message.tabId ? items.filter((i) => i.tabId === message.tabId) : items;
        const extras: MediaItem[] = [];
        if (message.tabId !== undefined) extras.push(...(await adapterItems(message.tabId)));
        if (message.tabId !== undefined) {
          const page = await pageItemFor(message.tabId);
          if (page && !scoped.some((i) => i.url === page.url)) extras.push(page);
        }
        sendResponse([...extras, ...scoped]);
        break;
      }

      case 'download':
        if (message.item.drm) {
          sendResponse({ ok: false, errorCode: ERROR_DRM, error: t('errDrm') } satisfies HostReply);
          break;
        }
        sendResponse(
          await startDownload(message.item.url, {
            filename: message.item.kind === 'stream' || message.item.source === 'adapter' ? message.item.filename : undefined,
            audioUrl: message.item.audioUrl,
            fallbackUrl: message.item.fallbackUrl,
            pageUrl: message.item.pageUrl,
            kind: message.item.streamType,
            mime: message.item.mime,
            title: message.item.pageTitle || message.item.filename,
            quality: message.quality,
            tabId: message.item.tabId,
          }),
        );
        break;

      case 'clearAll': {
        // Items still downloading stay: hiding a row mid-transfer would leave
        // a job running that the user can no longer see.
        const keep = new Set(message.keepIds);
        const remaining = (await getItems()).filter(
          (i) => keep.has(i.id) || (message.tabId !== undefined && i.tabId !== message.tabId),
        );
        await setItems(remaining);
        await refreshBadge();
        sendResponse({ ok: true });
        break;
      }

      case 'forget': {
        const drop = new Set(message.ids);
        await setItems((await getItems()).filter((i) => !drop.has(i.id)));
        await refreshBadge();
        sendResponse({ ok: true });
        break;
      }

      case 'downloadUrl': {
        // A pasted YouTube link usually carries &list= from the address bar.
        const cleaned = cleanPageUrl(message.url.trim());
        if (isFeedPage(cleaned)) {
          sendResponse({ ok: false, errorCode: ERROR_NEED_PERMALINK } satisfies HostReply);
          break;
        }
        sendResponse(
          await startDownload(cleaned, {
            pageUrl: message.pageUrl,
            kind: isWatchPageUrl(cleaned) ? 'site' : undefined,
          }),
        );
        break;
      }

      case 'downloadPage': {
        const page = await pageItemFor(message.tabId);
        if (!page) {
          sendResponse({ ok: false, errorCode: ERROR_NEED_PERMALINK } satisfies HostReply);
          break;
        }
        sendResponse(
          await startDownload(page.url, { pageUrl: page.url, kind: 'site', title: page.pageTitle, tabId: message.tabId }),
        );
        break;
      }

      case 'adapterBody': {
        const settings = await getSettings();
        const found = await ingest(sender, message.site, message.path, message.text, {
          enabled: settings.enabled && settings.siteAdapters,
          capture: settings.adapterDebugCapture,
        });
        sendResponse({ ok: true, found });
        break;
      }

      case 'adapterCapture': {
        if (message.action === 'clear') {
          await clearCapture();
          sendResponse({ ok: true, count: 0 });
        } else {
          const entries = await captureEntries();
          sendResponse({ ok: true, count: entries.length, entries: message.action === 'export' ? entries : undefined });
        }
        break;
      }

      case 'downloadFromPage': {
        const viaAdapter = await adapterDownloadFromPage(message, sender.tab?.id);
        if (viaAdapter) {
          sendResponse(viaAdapter);
          break;
        }
        const target = pageDownloadTarget(message);
        if (!target.url) {
          sendResponse({ ok: false, errorCode: target.errorCode, error: t('errNeedPermalink') } satisfies HostReply);
          break;
        }
        sendResponse(
          await startDownload(target.url, {
            pageUrl: message.pageUrl,
            kind: target.kind,
            title: message.title,
            tabId: sender.tab?.id,
          }),
        );
        break;
      }

      case 'clear': {
        const items = await getItems();
        await setItems(message.tabId ? items.filter((i) => i.tabId !== message.tabId) : []);
        await refreshBadge();
        sendResponse({ ok: true });
        break;
      }

      case 'hostStatus':
        sendResponse(host.currentStatus);
        break;

      case 'update':
        sendResponse(await host.request(`update.${message.action}`, {}));
        break;

      case 'progress':
        sendResponse({ jobs: latestJobs, status: host.currentStatus });
        break;

      case 'job':
        sendResponse(await jobAction(message.action, message.jobId));
        break;

      case 'clearFinished':
        sendResponse(await host.request('clear'));
        break;

      case 'roots': {
        const type = `roots.${message.action}`;
        const reply = await host.request(type, message.path ? { path: message.path } : {});
        // Removing the folder downloads go to falls back to the default.
        if (reply.ok && message.action === 'remove') {
          const settings = await getSettings();
          if (settings.savePath && settings.savePath === message.path) await saveSettings({ savePath: '' });
        }
        sendResponse(reply);
        break;
      }

      case 'openDownloadsPage':
        await openDownloadsPage();
        sendResponse({ ok: true });
        break;

      case 'getSettings':
        sendResponse(await getSettings());
        break;

      case 'setSettings': {
        const next = await saveSettings(message.settings);
        if (message.settings.enabled !== undefined) {
          await paintActionIcon(next.enabled);
          if (!next.enabled) await chrome.action.setBadgeText({ text: '' });
        }
        if (message.settings.language !== undefined) {
          i18nReady = initI18n(next.language);
          await i18nReady;
          installContextMenus((key) => t(key));
          await paintActionIcon(next.enabled);
        }
        sendResponse(next);
        break;
      }

      default:
        sendResponse({ ok: false, error: 'unknown message' });
    }
  })();
  // true = "I will call sendResponse asynchronously".
  return true;
});

