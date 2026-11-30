/** Shapes of the site data files (adapters/*.json) and of what adapters find. */

export type SiteName = 'instagram' | 'facebook' | 'x' | 'tiktok';

export interface HookRules {
  requestPatterns: string[];
  denyRequestPatterns: string[];
  denyPagePaths: string[];
  friendlyNameDeny: string;
  markers: string[];
  embeddedSelectors: string[];
  embeddedMarkers: string[];
  maxBodyBytes?: number;
}

export interface SiteRules {
  site: SiteName;
  label: string;
  /** false = field names not yet checked against live traffic ([Unverified]). */
  verified: boolean;
  status: string;
  /** Page hosts (suffix match). */
  hosts: string[];
  /** Media URLs are accepted only on these hosts (suffix match). */
  cdnHosts: string[];
  hook: HookRules;
  /** Regexes with one capture group: the post/media key in a post URL. */
  permalinkKeys: string[];
  /** A page matching this shows stories: the visible item is matched by duration. */
  storyPage: string;
  permalinks: Record<string, string>;
  fields: Record<string, string>;
}

/** One downloadable thing an adapter found. */
export interface AdapterMedia {
  site: SiteName;
  /** Keys a post URL may carry for this media: shortcode, media id, post id. */
  keys: string[];
  /** Stable id of this media (carousel children have their own). */
  mediaId: string;
  /** Position within a carousel / multi-photo post (0 = first or only). */
  index: number;
  kind: 'video' | 'image';
  /** A single file: a progressive video with audio, or an image. */
  url?: string;
  /** Separate tracks, merged by the host with ffmpeg -c copy. */
  tracks?: { video: string; audio: string };
  width?: number;
  height?: number;
  /** Seconds. Used to tell which story item is on screen. */
  duration?: number;
  thumbnail?: string;
  /** The post's own page: the yt-dlp fallback and the "Open page" target. */
  postUrl: string;
  /** Account name, used only in the file name. */
  owner?: string;
  /** true when the source said the media is DRM-protected. */
  drm?: boolean;
}
