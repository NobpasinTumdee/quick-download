# Site adapters

Adapters read media straight from the data a site already sent to the page. That
is faster than yt-dlp, works for stories and carousels, and needs no second login.
They cover Instagram, Facebook, X and TikTok. Anything an adapter cannot find goes
to yt-dlp, as before.

## How it works

```
page (MAIN world)          isolated world            service worker               qd-host
js/hook.js  ──postMessage──▶ js/bridge.js ──message──▶ adapters/registry.ts ──enqueue──▶ direct / pair job
  watches the page's          + reads embedded          extract.ts: JSON → media      (falls back to
  fetch/XHR replies            <script> JSON            CDN allowlist, DRM flag        yt-dlp on the
                                                         keeps media records only      post page once)
```

- **The hook runs on adapter hosts only**: `instagram.com`, `facebook.com`, `x.com`,
  `twitter.com` and `tiktok.com` (see `manifest.json`). It copies a reply only when
  all of these hold:
  - its path matches the site's `requestPatterns`;
  - it is not denied by `denyRequestPatterns`;
  - for Facebook, its GraphQL operation name is not denied by `friendlyNameDeny`
    (Messenger, inbox, settings...);
  - the page itself is not a denied path (`/direct`, `/messages`, settings, login);
  - the body contains one of the media `markers`.

  It never changes a request, and never reads cookies or storage.
- **Response bodies are never stored.** The service worker extracts the media and
  drops the text. Only small media records stay, in `chrome.storage.session` per tab
  (at most 120, cleared when the tab closes or the browser exits).
- **Media URLs must be https on the site's `cdnHosts`** (suffix match). Anything
  else in the JSON is ignored.
- **Pair jobs.** Instagram and Facebook serve their best quality as separate video and
  audio files (DASH, one file per track). The host downloads both and runs
  `ffmpeg -c copy` into MP4, or into MKV if MP4 cannot hold the codecs. There is no
  re-encoding.
- **DRM.** A manifest with Widevine, PlayReady, FairPlay or `mp4protection` is shown
  as "DRM-protected – cannot be downloaded". Nothing is fetched. Plain AES-128 HLS is
  not DRM. The host also checks HLS/DASH manifests before running yt-dlp, and maps
  yt-dlp's own "DRM protected" error to the same message.
- **Fallback.** Every adapter job carries the post URL. If the direct download
  fails (an expired link, a 403), the host retries once with yt-dlp on that page.
  DRM never falls back.

## The data files: `extension/adapters/<site>.json`

Everything that changes when a site changes is here, not in code:

| Key | What |
|---|---|
| `verified` / `status` | `false` and `[Unverified] ...` until checked against live traffic. The Settings tab lists unverified adapters. |
| `hosts` | Page hosts the hook runs on. Also update `manifest.json` `content_scripts` (a test checks they agree). |
| `cdnHosts` | The only hosts media URLs may come from. |
| `hook.requestPatterns` | Regexes on the request **path** that may carry media. |
| `hook.denyRequestPatterns`, `hook.denyPagePaths`, `hook.friendlyNameDeny` | What is never read: DMs, inbox, settings, login. |
| `hook.markers` | A body must contain one of these strings to be forwarded. |
| `hook.embeddedSelectors` / `embeddedMarkers` | `<script>` blocks with first-screen JSON. |
| `permalinkKeys` | Regexes whose group 1 is the post key in a post URL (shortcode, video ID, tweet ID). |
| `storyPage` | On these pages the visible video is matched by its length. |
| `permalinks` | Templates for the post URL (the yt-dlp fallback and file names). |
| `fields` | JSON field names. Comma-separated values list alternatives (`"videoTypes": "video,animated_gif"`). |

`npm run build` turns these files into `src/adapters/rules.generated.ts` (not
committed) and inlines the page-side slice into `dist/js/hook.js` and
`dist/js/bridge.js`.

## When a site changes: the debug capture

1. Open Settings → Site adapters and turn on **Debug: record the structure of site
   data**.
2. Browse to the post, Reel or story that fails, and let it play.
3. Click **Export capture**, and send the `.json` file.
4. Turn the capture off again.

The capture holds **structure only**: object keys and value types. These are reduced
before storage:

- URLs become `url(<host>)`;
- manifests become `xml(N chars)`;
- numeric or ID-like keys become `<id>`;
- request paths have their numbers masked.

The only values kept are type names such as `__typename`, `media_type`,
`product_type`, `type` and `quality`. It holds no captions, user names, IDs, tokens
or cookies; `test/adapters.test.mjs` checks this. Each entry records how many media
the adapter found in that body, so a body with `found: 0` and familiar-looking keys
points at a renamed field. The capture keeps at most 60 entries / 3 MB in
`chrome.storage.local`, and **Clear** removes it.

To fix an adapter:
1. Change the field name in `adapters/<site>.json`.
2. Update the matching fixture in `test/fixtures/adapters/`.
3. Run `npm test`.
4. Set `"verified": true` and a dated `status` once it has been checked against live
   traffic.
