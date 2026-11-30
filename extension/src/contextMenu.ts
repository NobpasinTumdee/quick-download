/**
 * Right-click integration.
 *
 * The side panel is the discovery surface: it lists what the sniffer saw. The
 * context menu is the deliberate one - the user already knows what they want,
 * points at it, and expects the download to start without a UI opening.
 *
 * That difference drives two decisions here:
 *
 *   - The master switch is not consulted. It governs passive sniffing; an
 *     explicit right-click is intent, and silently ignoring it would look like
 *     a bug.
 *   - Every click gets a notification. With no UI open there is nowhere else
 *     for feedback to go.
 */

import { cleanPageUrl, isFeedPage, isWatchPageUrl, resolvePermalink } from './filters.js';
import {
  ERROR_HOST_BUSY,
  ERROR_HOST_MISSING,
  ERROR_DRM,
  ERROR_LINK_EXPIRED,
  ERROR_NEED_PERMALINK,
  type HostReply,
  type LinkLevels,
  type StreamType,
} from './types.js';

// ---------------------------------------------------------------------------
// Menu definition
// ---------------------------------------------------------------------------

export const MENU_PARENT = 'qd-root';
export const MENU_LINK = 'qd-link';
export const MENU_MEDIA = 'qd-media';
export const MENU_IMAGE = 'qd-image';
export const MENU_PAGE = 'qd-page';
export const MENU_DOWNLOADS = 'qd-downloads';

/** Pages the menu appears on. chrome:// and the Web Store are not downloadable. */
const PAGE_PATTERNS = ['http://*/*', 'https://*/*'];

/**
 * Targets we will hand to the engine. A blob: or data: URL exists only inside
 * the renderer, so a local process cannot fetch it - offering the item would
 * promise a download that cannot happen. For an MSE player (whose <video> src
 * is always a blob:) "Download this page / post" is the answer, and it stays.
 */
const TARGET_PATTERNS = ['http://*/*', 'https://*/*'];

/** The menu as data; titleKey is a message key, resolved when installed. */
export const MENU_ITEMS: ReadonlyArray<chrome.contextMenus.CreateProperties & { titleKey: string }> = [
  {
    id: MENU_PARENT,
    titleKey: 'appName',
    // A parent shows only where at least one child could, so its contexts must
    // be the union of theirs.
    contexts: ['link', 'video', 'audio', 'image', 'page', 'frame'],
    documentUrlPatterns: PAGE_PATTERNS,
  },
  { id: MENU_LINK, parentId: MENU_PARENT, titleKey: 'menuLink', contexts: ['link'], targetUrlPatterns: TARGET_PATTERNS },
  {
    id: MENU_MEDIA,
    parentId: MENU_PARENT,
    titleKey: 'menuMedia',
    contexts: ['video', 'audio'],
    targetUrlPatterns: TARGET_PATTERNS,
  },
  { id: MENU_IMAGE, parentId: MENU_PARENT, titleKey: 'menuImage', contexts: ['image'], targetUrlPatterns: TARGET_PATTERNS },
  // 'video' too: right-clicking a blob: player is exactly when this is wanted.
  { id: MENU_PAGE, parentId: MENU_PARENT, titleKey: 'menuPage', contexts: ['page', 'frame', 'video'] },
  { id: MENU_DOWNLOADS, titleKey: 'menuDownloads', contexts: ['action'] },
];

/**
 * Creates the menu in the current language, replacing whatever is there.
 * removeAll first makes it idempotent, so it is safe to run on startup, on
 * install and whenever the language changes.
 */
export function installContextMenus(t: (key: string) => string): void {
  chrome.contextMenus.removeAll(() => {
    void chrome.runtime.lastError; // nothing to remove is not an error
    for (const { titleKey, ...item } of MENU_ITEMS) {
      chrome.contextMenus.create({ ...item, title: t(titleKey) }, () => {
        const err = chrome.runtime.lastError;
        if (err) console.warn('[quick-download] menu %s: %s', item.id, err.message);
      });
    }
  });
}

// ---------------------------------------------------------------------------
// What a click means
// ---------------------------------------------------------------------------

/** The parts of a click we use. Structurally a chrome.contextMenus.OnClickData. */
export interface ContextClick {
  menuItemId: string | number;
  linkUrl?: string;
  srcUrl?: string;
  pageUrl?: string;
  frameUrl?: string;
  frameId?: number;
}

/** The parts of the tab we use. */
export interface ContextTab {
  id?: number;
  url?: string;
  title?: string;
}

export type ContextTarget =
  | {
      url: string;
      /** 'site' sends the URL to yt-dlp's extractors instead of the chunk engine. */
      kind?: StreamType;
      /** What to call it in the notification. */
      label: string;
    }
  | { error: typeof ERROR_NEED_PERMALINK };

/**
 * Turns a click into the URL to download. Pure, so the precedence rules are
 * testable without a browser.
 *
 * links are the links around the right-clicked element, nearest first, which
 * the content script recorded. They are what turns a click on a video in a
 * feed into that post's own URL.
 */
export function resolveContextTarget(
  info: ContextClick,
  tab?: ContextTab,
  links?: LinkLevels,
): ContextTarget | null {
  switch (info.menuItemId) {
    case MENU_LINK:
      return describe(info.linkUrl, tab);

    case MENU_MEDIA:
    case MENU_IMAGE:
      // srcUrl is the media itself; linkUrl covers a thumbnail linking to it.
      return describe(info.srcUrl || info.linkUrl, tab);

    case MENU_PAGE: {
      // In a frame, the frame is the page the user means: an embedded player
      // is the whole reason to right-click "download this page".
      const inFrame = info.frameUrl && info.frameUrl !== info.pageUrl ? info.frameUrl : '';
      const page = cleanPageUrl(inFrame || tab?.url || info.pageUrl || '');
      if (!page) return null;
      if (isWatchPageUrl(page)) return { url: page, kind: 'site', label: tab?.title || labelFor(page) };
      const post = resolvePermalink(links, page);
      if (post) return { url: post, kind: 'site', label: labelFor(post) };
      // A feed URL names no video: say so rather than send it to yt-dlp.
      if (isFeedPage(page)) return { error: ERROR_NEED_PERMALINK };
      // Any other page: yt-dlp's generic extractor may find the media in it.
      return { url: page, kind: 'site', label: tab?.title || labelFor(page) };
    }

    default:
      return null;
  }
}

function describe(url: string | undefined, tab?: ContextTab): ContextTarget | null {
  if (!url || !/^https?:/i.test(url)) return null;
  return { url, label: labelFor(url) || tab?.title || url };
}

/** A short human name for a URL: its filename, else its host. */
export function labelFor(url: string): string {
  try {
    const parsed = new URL(url);
    const last = parsed.pathname.split('/').filter(Boolean).pop();
    if (last) return decodeURIComponent(last).slice(0, 80);
    return parsed.hostname;
  } catch {
    return url.slice(0, 80);
  }
}

// ---------------------------------------------------------------------------
// Wiring
// ---------------------------------------------------------------------------

export interface ContextMenuDeps {
  /** The one path to the engine, so cookies, folder and quality all apply. */
  startDownload(
    url: string,
    opts: { pageUrl?: string; kind?: StreamType; title?: string; tabId?: number },
  ): Promise<HostReply>;
  openDownloadsPage(): Promise<void>;
  /** Links around the element last right-clicked in that frame. */
  linksAt(tabId: number, frameId: number): Promise<LinkLevels | undefined>;
  /** The user's notification preference, read at click time. */
  notificationsEnabled(): Promise<boolean>;
  t(key: string, ...subs: string[]): string;
}

/**
 * Registers the click handler. Called at the top level of the service worker:
 * a listener added later can miss the event that woke the worker.
 */
export function registerContextMenus(deps: ContextMenuDeps): void {
  chrome.contextMenus.onClicked.addListener((info, tab) => {
    void handleContextClick(info, tab, deps);
  });
}

/** Exported for tests: the whole click, minus the listener registration. */
export async function handleContextClick(
  info: ContextClick,
  tab: ContextTab | undefined,
  deps: ContextMenuDeps,
): Promise<void> {
  if (info.menuItemId === MENU_DOWNLOADS) {
    await deps.openDownloadsPage();
    return;
  }

  let links: LinkLevels | undefined;
  if (info.menuItemId === MENU_PAGE && tab?.id !== undefined) {
    links = await deps.linksAt(tab.id, info.frameId ?? 0).catch(() => undefined);
  }
  const target = resolveContextTarget(info, tab, links);
  if (!target) {
    console.warn('[quick-download] context click with no usable URL', info.menuItemId);
    return;
  }

  const notifyId = `qd-ctx-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 8)}`;
  const notify = await deps.notificationsEnabled();

  if ('error' in target) {
    // Shown even with notifications off: otherwise the click does nothing.
    showNotification(notifyId, deps.t('notifyCannotStart'), deps.t('errNeedPermalink'), false);
    return;
  }

  // Optimistic: the host may need a moment to start, and feedback that
  // arrives after the user has moved on is not feedback.
  if (notify) showNotification(notifyId, deps.t('notifyQueued'), target.label, true);

  const response = await deps.startDownload(target.url, {
    pageUrl: tab?.url ?? info.pageUrl,
    kind: target.kind,
    title: tab?.title,
    tabId: tab?.id,
  });

  if (response.ok) {
    setTimeout(() => chrome.notifications.clear(notifyId), QUEUED_NOTIFICATION_MS);
    return;
  }

  console.warn('[quick-download] context download failed:', response.error);
  if (!notify) return;
  // Same id: the "queued" card is corrected in place rather than stacked.
  showNotification(notifyId, deps.t('notifyCannotStart'), errorText(response, deps.t), false);
}

/** How long the "queued" card stays up before we take it down. */
export const QUEUED_NOTIFICATION_MS = 4000;

/** A reply's failure in words the user can act on. */
export function errorText(reply: Pick<HostReply, 'error' | 'errorCode'>, t: (key: string) => string): string {
  switch (reply.errorCode) {
    case ERROR_HOST_MISSING:
      return t('errHostMissing');
    case ERROR_HOST_BUSY:
      return t('errHostBusy');
    case ERROR_LINK_EXPIRED:
      return t('errLinkExpired');
    case ERROR_NEED_PERMALINK:
      return t('errNeedPermalink');
    case ERROR_DRM:
      return t('errDrm');
  }
  const detail = (reply.error ?? '').trim();
  return detail ? detail.slice(0, 200) : t('errHostMissing');
}

function showNotification(id: string, title: string, message: string, silent: boolean): void {
  try {
    chrome.notifications.create(id, {
      type: 'basic',
      iconUrl: chrome.runtime.getURL('icons/icon128.png'),
      title,
      message,
      silent,
    });
  } catch (err) {
    // A missing notifications permission must never stop the download itself.
    console.debug('[quick-download] notification failed', err);
  }
}
