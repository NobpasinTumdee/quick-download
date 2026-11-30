package downloader

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Generic HLS/DASH edge cases.
//
//   - A manifest served without a telling URL or type ("/play?id=7",
//     text/plain, application/octet-stream) is recognised by its first bytes,
//     instead of being saved as a 2 KB text file.
//   - DRM is checked in the variant playlist too: a master playlist often has
//     no key tags of its own, while every variant carries SAMPLE-AES.
//   - Live streams (no #EXT-X-ENDLIST, or DASH type="dynamic") are refused with
//     a clear message rather than recording until the user gives up and losing
//     everything on cancel.
//   - Segment CDNs that check Origin get the page's origin with the Referer
//     (see ytDlpArgs).

// CodeLive: the stream is live; it can be saved once the broadcast has ended.
const CodeLive = "live"

var errLive = errors.New("this is a live stream; save it after the broadcast ends")

const manifestSniffBytes = 4096

// SniffManifest recognises an HLS playlist or DASH manifest by its content.
func SniffManifest(head []byte) Kind {
	b := bytes.TrimLeft(bytes.TrimPrefix(head, []byte("\xef\xbb\xbf")), " \t\r\n")
	switch {
	case bytes.HasPrefix(b, []byte("#EXTM3U")):
		return KindHLS
	case bytes.HasPrefix(b, []byte("<?xml")) || bytes.HasPrefix(b, []byte("<MPD")):
		if bytes.Contains(b, []byte("<MPD")) && (bytes.Contains(b, []byte("urn:mpeg:dash")) || bytes.HasPrefix(b, []byte("<MPD"))) {
			return KindDASH
		}
	}
	return ""
}

// mightBeManifest: a probe result worth sniffing. Real media files are large
// and typed; a manifest is small, and often typed as text or as nothing.
func mightBeManifest(info probeInfo) bool {
	if _, ok := manifestMIME[strings.ToLower(info.mime)]; ok {
		return true
	}
	if info.size > 4<<20 {
		return false
	}
	switch strings.ToLower(info.mime) {
	case "", "text/plain", "application/octet-stream", "binary/octet-stream", "application/xml", "text/xml":
		return true
	}
	return false
}

// sniffJobManifest fetches the first bytes of the job URL and reports a
// manifest kind, or "" for anything else (including any error).
func (m *Manager) sniffJobManifest(ctx context.Context, job *Job) Kind {
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := m.newRequestFor(cctx, http.MethodGet, job, job.URL)
	if err != nil {
		return ""
	}
	req.Header.Set("Range", "bytes=0-"+strconv.Itoa(manifestSniffBytes-1))
	resp, err := m.client.Do(req)
	if err != nil {
		return ""
	}
	defer drainAndClose(resp.Body)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ""
	}
	head, _ := io.ReadAll(io.LimitReader(resp.Body, manifestSniffBytes))
	return SniffManifest(head)
}

// ManifestIsLive reports whether a media playlist or MPD is still being
// broadcast. A master playlist says nothing either way (false).
func ManifestIsLive(manifest string) bool {
	if SniffManifest([]byte(manifest)) == KindDASH {
		return regexp.MustCompile(`(?i)<MPD[^>]*\stype\s*=\s*["']dynamic["']`).MatchString(manifest)
	}
	if !strings.Contains(manifest, "#EXTINF") {
		return false // master playlist
	}
	if strings.Contains(manifest, "#EXT-X-ENDLIST") || strings.Contains(manifest, "#EXT-X-PLAYLIST-TYPE:VOD") {
		return false
	}
	return true
}

var hlsURIAttrRe = regexp.MustCompile(`URI="([^"]+)"`)

// firstVariant returns the first variant (or, failing that, the first
// alternative rendition) of an HLS master playlist, resolved against base.
func firstVariant(manifest, base string) string {
	if !strings.Contains(manifest, "#EXT-X-STREAM-INF") && !strings.Contains(manifest, "#EXT-X-MEDIA:") {
		return ""
	}
	lines := strings.Split(strings.ReplaceAll(manifest, "\r\n", "\n"), "\n")
	ref := ""
	for i, line := range lines {
		if strings.HasPrefix(line, "#EXT-X-STREAM-INF") {
			for _, next := range lines[i+1:] {
				next = strings.TrimSpace(next)
				if next != "" && !strings.HasPrefix(next, "#") {
					ref = next
					break
				}
			}
			break
		}
	}
	if ref == "" {
		for _, line := range lines {
			if strings.HasPrefix(line, "#EXT-X-MEDIA:") {
				if m := hlsURIAttrRe.FindStringSubmatch(line); m != nil {
					ref = m[1]
					break
				}
			}
		}
	}
	if ref == "" {
		return ""
	}
	b, err := url.Parse(base)
	if err != nil {
		return ""
	}
	r, err := url.Parse(ref)
	if err != nil {
		return ""
	}
	u := b.ResolveReference(r)
	if u.Scheme != "http" && u.Scheme != "https" {
		return ""
	}
	return u.String()
}

// inspectManifest fetches a manifest (and the first variant of an HLS master)
// and returns errDRM or errLive when it should not be handed to yt-dlp. Any
// network trouble is left for yt-dlp to report.
func (m *Manager) inspectManifest(ctx context.Context, job *Job) error {
	body, ok := m.fetchSmall(ctx, job, job.URL)
	if !ok {
		return nil
	}
	if ManifestHasDRM(body) {
		return errDRM
	}
	if ManifestIsLive(body) {
		return errLive
	}
	if v := firstVariant(body, job.URL); v != "" {
		if vb, ok := m.fetchSmall(ctx, job, v); ok {
			if ManifestHasDRM(vb) {
				log.Printf("job %s: the variant playlist declares DRM", job.ID)
				return errDRM
			}
			if ManifestIsLive(vb) {
				return errLive
			}
		}
	}
	return nil
}

func (m *Manager) fetchSmall(ctx context.Context, job *Job, target string) (string, bool) {
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := m.newRequestFor(cctx, http.MethodGet, job, target)
	if err != nil {
		return "", false
	}
	resp, err := m.client.Do(req)
	if err != nil {
		return "", false
	}
	defer drainAndClose(resp.Body)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", false
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	return string(body), true
}

// originFor is scheme://host of the page, for CDNs that check Origin on
// segment requests, or "" when it would add nothing (same origin, no page).
func originFor(referrer, target string) string {
	r, err := url.Parse(referrer)
	if err != nil || (r.Scheme != "http" && r.Scheme != "https") || r.Host == "" {
		return ""
	}
	if t, err := url.Parse(target); err == nil && strings.EqualFold(t.Host, r.Host) && t.Scheme == r.Scheme {
		return ""
	}
	return r.Scheme + "://" + r.Host
}

// Kind is the job's current kind (it can change from direct to a manifest).
func (j *Job) Kind() Kind {
	j.mu.RLock()
	defer j.mu.RUnlock()
	return j.kind
}
