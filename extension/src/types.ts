/** Shared contracts between the service worker, the UI and the Go host. */

/**
 * Name of the v2 native host (qd-host.exe). Its manifest lists only this
 * extension's fixed id in allowed_origins.
 */
export const NATIVE_HOST = 'com.quickdownload.host';

/** Protocol version spoken with qd-host; bumped on incompatible changes. */
export const PROTOCOL_VERSION = 1;

/**
 * How the Go engine should fetch a URL. This mirrors downloader.Kind on the Go
 * side: "direct" goes to the chunked HTTP engine, everything else to yt-dlp.
 */
/** 'pair' = a separate video and audio track (site adapters), joined by the host. */
export type StreamType = 'direct' | 'hls' | 'dash' | 'site' | 'pair';

/**
 * Resolution / format choice, applied by yt-dlp. It has no meaning for the
 * chunked HTTP engine: a direct file URL has exactly one representation.
 */
export type Quality = 'best' | '1080p' | '720p' | 'audio';

/** Message keys for the quality labels (see _locales). */
export const QUALITY_OPTIONS: ReadonlyArray<{ value: Quality; key: string }> = [
  { value: 'best', key: 'qualityBest' },
  { value: '1080p', key: 'quality1080' },
  { value: '720p', key: 'quality720' },
  { value: 'audio', key: 'qualityAudio' },
];

/** What the item is, for icons and grouping in the UI. */
export type MediaKind = 'video' | 'audio' | 'image' | 'stream' | 'other';

/**
 * A browser cookie as the host expects it (the field names chrome.cookies
 * uses). The host writes these into a private cookies.txt for yt-dlp and
 * matches them per request for the HTTP engine; they are never stored.
 */
export interface HostCookie {
  domain: string;
  hostOnly?: boolean;
  path: string;
  secure?: boolean;
  /** Only changes how cookies.txt marks the line (#HttpOnly_). */
  httpOnly?: boolean;
  name: string;
  value: string;
  expirationDate?: number;
}

/** A download request, as the host's "enqueue" message carries it. */
export interface DownloadRequest {
  url: string;
  filename?: string;
  referrer?: string;
  cookies?: HostCookie[];
  userAgent?: string;
  /** Engine hint - the extension saw the live Content-Type, the URL alone lies. */
  kind?: StreamType;
  mime?: string;
  title?: string;
  quality?: Quality;
  /** One of the approved folders; empty means the default one. */
  savePath?: string;
  /** The audio track of a 'pair' job (url is the video track). */
  audioUrl?: string;
  /** The post page: if an adapter's direct link fails, yt-dlp retries there once. */
  fallbackUrl?: string;
}

/** Every reply from qd-host. */
export interface HostReply<T = Record<string, unknown>> {
  ok: boolean;
  error?: string;
  /** Set by the extension when the failure has a known, translatable cause. */
  errorCode?: string;
  data?: T;
}

/** What qd-host says when the port opens. */
export interface HelloInfo {
  /** "qd-host" for the v2 engine; anything else is not the engine we expect. */
  host?: string;
  hostVersion: string;
  protocol: number;
  toolsReady: boolean;
  roots: string[];
  defaultRoot: string;
  cleaned?: number;
  /** Version of the extension files in the install folder (installed copies only). */
  installedExtension?: string;
  update?: UpdateStatus;
}

/** The host's update state (update.status). */
export interface UpdateStatus {
  available: boolean;
  auto?: boolean;
  /** An installed copy (the only kind that updates the host and extension). */
  installed?: boolean;
  hostVersion?: string;
  lastCheck?: string;
  lastError?: string;
  ytdlp?: string;
  ytdlpLatest?: string;
  ytdlpStaged?: string;
  hostLatest?: string;
  hostStaged?: string;
  hostApplied?: string;
  hostPrevious?: string;
  checking?: boolean;
}

/** One media file or stream spotted on a page. */
export interface MediaItem {
  id: string;
  url: string;
  filename: string;
  kind: MediaKind;
  streamType: StreamType;
  mime: string;
  size: number;
  tabId: number;
  pageUrl: string;
  pageTitle: string;
  seenAt: number;
  /** Remote URL or data: URL. Absent until a thumbnail scan runs. */
  thumbnail?: string;
  /** Seconds, when known (from the <video> element). */
  duration?: number;
  width?: number;
  height?: number;
  /** Message key for a short label: "HLS stream", "on page", ... */
  labelKey?: string;
  /** Where it was found: the network sniffer, the page itself, or a site adapter. */
  source?: 'network' | 'page' | 'adapter';
  /** Site adapter finds: the audio track of a 'pair' item. */
  audioUrl?: string;
  /** Site adapter finds: the post page, for the yt-dlp fallback. */
  fallbackUrl?: string;
  /** The source declared DRM: shown, never downloaded. */
  drm?: boolean;
}

/** What content.ts sends back for one media element on the page. */
export interface ScannedMedia {
  tag: 'video' | 'audio' | 'image';
  src: string;
  /** The raw srcset of an <img> or its <picture>, for picking the largest. */
  srcset?: string;
  poster?: string;
  /** JPEG data: URL captured from a canvas, when the frame was readable. */
  thumbnail?: string;
  title?: string;
  duration?: number;
  width?: number;
  height?: number;
}

export interface ScanResult {
  ok: boolean;
  pageTitle: string;
  pageUrl: string;
  media: ScannedMedia[];
  /**
   * Page-level artwork (og:image, or the YouTube thumbnail). This is what gives
   * a sniffed stream a preview: its <video> plays from a blob: URL whose frames
   * are usually cross-origin, so the canvas capture cannot be used.
   */
  pageThumbnail?: string;
  error?: string;
}

/** Links around an element, nearest ancestor first (see resolvePermalink). */
export type LinkLevels = string[][];

/** One connection of the chunked engine. */
export interface ChunkProgress {
  index: number;
  total: number;
  downloaded: number;
  progress: number;
  done: boolean;
}

export type JobState =
  | 'queued'
  | 'probing'
  | 'downloading'
  | 'merging'
  | 'completed'
  | 'failed'
  | 'canceled'
  | 'interrupted';

/** What a Resume will really do (decided by the host, see ResumeModeFor). */
export type ResumeMode = 'continue' | 'restart' | 'try';

/** One download as qd-host reports it (downloader.JobSnapshot). */
export interface JobProgress {
  id: string;
  url: string;
  referrer?: string;
  filename: string;
  path?: string;
  dir?: string;
  title?: string;
  state: JobState;
  progress: number;
  speed: number;
  eta: number;
  size: number;
  downloaded: number;
  connections?: number;
  engine: string;
  kind: string;
  quality?: string;
  phase?: string;
  error?: string;
  errorCode?: string;
  resumeMode?: ResumeMode;
  createdAt?: number;
  finishedAt?: number;
  chunks?: ChunkProgress[];
}

/** Error codes the UI explains in the user's language. */
export const ERROR_LINK_EXPIRED = 'link_expired';
/** DRM-protected media: reported, never downloaded. */
export const ERROR_DRM = 'drm';
/** The stream is live; it can be saved after the broadcast ends. */
export const ERROR_LIVE = 'live';
/** The floating button / menu was used on a feed with no post link nearby. */
export const ERROR_NEED_PERMALINK = 'need_permalink';
/** The native host is not installed or not registered. */
export const ERROR_HOST_MISSING = 'host_missing';
/** The host is already serving another browser or profile. */
export const ERROR_HOST_BUSY = 'host_busy';

/**
 * Name of the long-lived port a UI opens to receive progress. Its
 * onDisconnect tells the worker exactly when no UI is watching any more,
 * which is one of the two reasons to keep the host connected.
 */
export const PROGRESS_PORT = 'qd-progress';

/** What the worker pushes down that port. */
export interface ProgressPush {
  type: 'snapshot';
  jobs: JobProgress[];
  status: HostStatus;
}

/** The worker's view of the host connection. */
export interface HostStatus {
  connected: boolean;
  hello?: HelloInfo;
  /** Why the host is unreachable, when it is. */
  error?: string;
  errorCode?: string;
}

/** Messages exchanged between the UI and the service worker. */
export type UiMessage =
  | { kind: 'list'; tabId?: number; withThumbnails?: boolean }
  | { kind: 'download'; item: MediaItem; quality?: Quality }
  | { kind: 'forget'; ids: string[] }
  | { kind: 'clearAll'; tabId?: number; keepIds: string[] }
  | { kind: 'downloadUrl'; url: string; pageUrl?: string }
  | { kind: 'downloadPage'; tabId: number }
  | { kind: 'clear'; tabId?: number }
  | { kind: 'hostStatus' }
  | { kind: 'job'; action: 'cancel' | 'retry' | 'resume' | 'discard' | 'reveal'; jobId: string }
  | { kind: 'clearFinished' }
  | { kind: 'roots'; action: 'list' | 'add' | 'remove'; path?: string }
  | { kind: 'openDownloadsPage' }
  | { kind: 'getSettings' }
  /** The latest snapshot the worker has, for a UI that just opened. */
  | { kind: 'progress' }
  /** A download started from the page itself: the floating button. */
  | {
      kind: 'downloadFromPage';
      url: string;
      pageUrl?: string;
      title?: string;
      streamType?: StreamType;
      /** Links around the video, for feed -> permalink resolution. */
      links?: LinkLevels;
      /** The video's length, to tell which story item is on screen. */
      duration?: number;
    }
  /** A JSON body (or embedded page JSON) from a site adapter's page hook. */
  | { kind: 'adapterBody'; site: string; path: string; text: string }
  | { kind: 'adapterCapture'; action: 'export' | 'clear' | 'count' }
  | { kind: 'update'; action: 'status' | 'check' | 'rollback' }
  | { kind: 'setSettings'; settings: Partial<Settings> };

/** 'system' follows prefers-color-scheme; the toggle writes an explicit value. */
export type ThemePreference = 'system' | 'dark' | 'light';

/** 'auto' follows the browser's UI language. */
export type LanguagePreference = 'auto' | 'en' | 'th';

/** Which corner of the video the floating download button sits in. */
export type FloatingButtonPosition = 'top-left' | 'top-right' | 'bottom-left' | 'bottom-right';

/** Keeps the button on the video and off the player's own controls. */
export const FLOATING_BUTTON_MARGIN_MIN = 0;
export const FLOATING_BUTTON_MARGIN_MAX = 200;

export interface Settings {
  /** Bumped when a default changes meaning; see migrateSettings. */
  settingsVersion: number;
  /** Master switch. When false the service worker sniffs nothing at all. */
  enabled: boolean;
  /** UI language; 'auto' follows the browser. */
  language: LanguagePreference;
  /** UI theme for the popup and the side panel. */
  theme: ThemePreference;
  /** Take over downloads Chrome itself starts (IDM-style interception). */
  interceptChromeDownloads: boolean;
  /** Ignore network images below this size, in bytes: kills icon/spinner noise. */
  minImageBytes: number;
  /** Detect images at all. */
  captureImages: boolean;
  /** Sniff HLS/DASH manifests. */
  captureStreams: boolean;
  /** Grab thumbnails (and page images) by scanning the page when the UI opens. */
  captureThumbnails: boolean;
  /** One of the approved folders. Empty means the host's default folder. */
  savePath: string;
  /**
   * Domains whose cookies may be forwarded to the engine. Everything else
   * downloads without credentials.
   */
  cookieAllowlist: string[];
  /** Floor for audio and video, in KB. Media of a known smaller size is ignored. */
  minFileSizeKB: number;
  /** Reject known ad/tracking/telemetry hosts and extractor-only CDNs. */
  smartFilter: boolean;
  /** Default selection in the per-item quality dropdown. */
  defaultQuality: Quality;
  /** Show a notification when a download finishes. */
  notifyOnComplete: boolean;
  /** Drop finished items from the Detected list a few seconds after they complete. */
  autoCleanup: boolean;
  /**
   * Interrupted downloads untouched for this many days are deleted together
   * with their partial files. 0 keeps them until deleted by hand.
   */
  partialCleanupDays: number;
  /** Show the hover button over videos on the page. */
  floatingButtonEnabled: boolean;
  /** Which corner of the video it sits in. */
  floatingButtonPosition: FloatingButtonPosition;
  /** Distance from that corner, in pixels. */
  floatingButtonMargin: number;
  /** Site adapters (Instagram, Facebook, X, TikTok) read media from the page's own data. */
  siteAdapters: boolean;
  /**
   * Debug: record the STRUCTURE of adapter JSON (keys and types, no values,
   * no cookies) so changed field names can be fixed. Off by default.
   */
  adapterDebugCapture: boolean;
  /** Check daily for yt-dlp and Quick Download updates and install them when idle. */
  autoUpdate: boolean;
  /** Experimental: record what a page's player buffers (MSE), per tab, on request. */
  mseRecorder: boolean;
  /** Detected view: list of cards, or a grid of square tiles. */
  detectedLayout: 'cards' | 'grid';
}

export const SETTINGS_VERSION = 2;

/**
 * Images are judged by their own floor. v1 applied the 500 KB media floor to
 * them as well, which hid nearly every photo on Instagram and X.
 */
export const DEFAULT_MIN_IMAGE_BYTES = 30 * 1024;

export const DEFAULT_SETTINGS: Settings = {
  settingsVersion: SETTINGS_VERSION,
  enabled: true,
  language: 'auto',
  theme: 'system',
  interceptChromeDownloads: false,
  minImageBytes: DEFAULT_MIN_IMAGE_BYTES,
  captureImages: true,
  captureStreams: true,
  captureThumbnails: true,
  savePath: '',
  // Sites where a login is genuinely required to reach the media at all.
  cookieAllowlist: ['instagram.com', 'facebook.com'],
  minFileSizeKB: 500,
  smartFilter: true,
  defaultQuality: 'best',
  notifyOnComplete: true,
  autoCleanup: true,
  partialCleanupDays: 7,
  floatingButtonEnabled: true,
  floatingButtonPosition: 'top-right',
  floatingButtonMargin: 10,
  siteAdapters: true,
  adapterDebugCapture: false,
  autoUpdate: true,
  mseRecorder: false,
  detectedLayout: 'cards',
};

/**
 * Brings settings stored by an older version up to date. v1 stored its whole
 * settings object on the first change, so its 100 KB image floor is pinned in
 * many profiles; it is replaced only when it is still that old default.
 */
export function migrateSettings(stored: Partial<Settings> | undefined): Settings {
  const merged: Settings = { ...DEFAULT_SETTINGS, ...(stored ?? {}) };
  if ((stored?.settingsVersion ?? 1) < 2) {
    if (stored?.minImageBytes === 100 * 1024) merged.minImageBytes = DEFAULT_MIN_IMAGE_BYTES;
    // v1's free-text save path is not an approved folder; start from the default.
    merged.savePath = '';
  }
  merged.settingsVersion = SETTINGS_VERSION;
  if (merged.detectedLayout !== 'grid') merged.detectedLayout = 'cards';
  if (!Number.isFinite(merged.partialCleanupDays) || merged.partialCleanupDays < 0) {
    merged.partialCleanupDays = DEFAULT_SETTINGS.partialCleanupDays;
  }
  return merged;
}

/** How long a finished item stays visible before auto-cleanup removes it. */
export const AUTO_CLEANUP_DELAY_MS = 5000;
