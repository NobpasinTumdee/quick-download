/**
 * A small DASH manifest reader for the manifests Instagram and Facebook embed
 * in their JSON (video_dash_manifest, dash_manifests[].manifest_xml).
 *
 * Those are on-demand manifests with one BaseURL per Representation (byte-range
 * "SegmentBase" files), so the best video and the best audio are each a single
 * downloadable URL. The service worker has no DOMParser, hence the regexes;
 * they only need to cope with the flat, machine-written XML these sites emit.
 */

export interface MpdTrack {
  url: string;
  bandwidth: number;
  width?: number;
  height?: number;
  codecs?: string;
  mime?: string;
}

export interface MpdInfo {
  video?: MpdTrack;
  audio?: MpdTrack;
  /** A ContentProtection scheme other than plain cenc keys we could use. */
  drm: boolean;
}

/** Widevine, PlayReady, FairPlay, and the generic "mp4protection" signal. */
export const DRM_SCHEMES = [
  'edef8ba9-79d6-4ace-a3c8-27dcd51d21ed', // Widevine
  '9a04f079-9840-4286-ab92-e65be0885f95', // PlayReady
  '94ce86fb-07ff-4f43-adb8-93d2fa968ca2', // FairPlay
  'urn:mpeg:dash:mp4protection:2011',
];

const attr = (tag: string, name: string): string | undefined => {
  const m = new RegExp(`\\s${name}\\s*=\\s*"([^"]*)"`, 'i').exec(tag);
  return m ? decodeXml(m[1]) : undefined;
};

export function decodeXml(s: string): string {
  return s
    .replace(/&quot;/g, '"')
    .replace(/&apos;/g, "'")
    .replace(/&lt;/g, '<')
    .replace(/&gt;/g, '>')
    .replace(/&#(\d+);/g, (_, n: string) => String.fromCharCode(Number(n)))
    .replace(/&#x([0-9a-f]+);/gi, (_, n: string) => String.fromCharCode(parseInt(n, 16)))
    .replace(/&amp;/g, '&');
}

/** True if a DASH manifest or HLS playlist declares real DRM (AES-128 HLS is not DRM). */
export function hasDrm(manifest: string): boolean {
  const lower = manifest.toLowerCase();
  if (DRM_SCHEMES.some((s) => lower.includes(s))) return true;
  // HLS: SAMPLE-AES with a key system other than plain identity keys.
  for (const m of manifest.matchAll(/#EXT-X-(?:SESSION-)?KEY:([^\n]*)/gi)) {
    const line = m[1];
    if (/METHOD=NONE/i.test(line) || /METHOD=AES-128/i.test(line)) continue;
    if (/KEYFORMAT="?identity"?/i.test(line)) continue;
    if (/METHOD=SAMPLE-AES/i.test(line)) return true;
  }
  return false;
}

export function parseMpd(xml: string, base = ''): MpdInfo {
  const info: MpdInfo = { drm: hasDrm(xml) };
  const sets = xml.match(/<AdaptationSet\b[\s\S]*?<\/AdaptationSet>/gi) ?? [];
  for (const set of sets) {
    const setTag = /<AdaptationSet\b[^>]*>/i.exec(set)?.[0] ?? '';
    const setMime = attr(setTag, 'mimeType') ?? '';
    const setType = attr(setTag, 'contentType') ?? '';
    const reps = set.match(/<Representation\b[\s\S]*?(?:<\/Representation>|\/>)/gi) ?? [];
    for (const rep of reps) {
      const tag = /<Representation\b[^>]*>/i.exec(rep)?.[0] ?? rep;
      const mime = attr(tag, 'mimeType') ?? setMime;
      const kind = /video/i.test(mime) || /video/i.test(setType) ? 'video' : /audio/i.test(mime) || /audio/i.test(setType) ? 'audio' : '';
      const baseUrl = /<BaseURL[^>]*>([\s\S]*?)<\/BaseURL>/i.exec(rep)?.[1]?.trim();
      if (!kind || !baseUrl) continue;
      let url: string;
      try {
        url = new URL(decodeXml(baseUrl), base || undefined).href;
      } catch {
        continue;
      }
      const track: MpdTrack = {
        url,
        bandwidth: Number(attr(tag, 'bandwidth') ?? 0) || 0,
        width: Number(attr(tag, 'width') ?? 0) || undefined,
        height: Number(attr(tag, 'height') ?? 0) || undefined,
        codecs: attr(tag, 'codecs') ?? attr(setTag, 'codecs'),
        mime,
      };
      if (kind === 'video') {
        const cur = info.video;
        const score = (t: MpdTrack): number => (t.height ?? 0) * 1e9 + t.bandwidth;
        if (!cur || score(track) > score(cur)) info.video = track;
      } else if (!info.audio || track.bandwidth > info.audio.bandwidth) {
        info.audio = track;
      }
    }
  }
  return info;
}
