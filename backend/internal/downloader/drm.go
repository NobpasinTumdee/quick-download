package downloader

import (
	"context"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// DRM detection. Quick Download reports DRM and stops; it never tries to get
// around it. Plain AES-128 HLS (a key the player fetches over HTTPS) is NOT
// DRM: yt-dlp and ffmpeg decrypt it the same way the browser does.

// CodeDRM: the media is DRM-protected and cannot be downloaded.
const CodeDRM = "drm"

// drmSystems are the key-system IDs and scheme names that mean real DRM.
var drmSystems = []string{
	"edef8ba9-79d6-4ace-a3c8-27dcd51d21ed", // Widevine
	"9a04f079-9840-4286-ab92-e65be0885f95", // PlayReady
	"94ce86fb-07ff-4f43-adb8-93d2fa968ca2", // FairPlay
	"urn:mpeg:dash:mp4protection:2011",
	"com.apple.streamingkeydelivery", // FairPlay HLS
	"com.widevine",
	"com.microsoft.playready",
}

var hlsKeyRe = regexp.MustCompile(`(?im)^#EXT-X-(?:SESSION-)?KEY:(.*)$`)

// ManifestHasDRM reports whether an HLS playlist or DASH manifest declares DRM.
func ManifestHasDRM(manifest string) bool {
	lower := strings.ToLower(manifest)
	for _, s := range drmSystems {
		if strings.Contains(lower, s) {
			return true
		}
	}
	for _, m := range hlsKeyRe.FindAllStringSubmatch(manifest, -1) {
		line := strings.ToUpper(m[1])
		switch {
		case strings.Contains(line, "METHOD=NONE"), strings.Contains(line, "METHOD=AES-128"):
			continue
		case strings.Contains(line, `KEYFORMAT="IDENTITY"`):
			continue
		case strings.Contains(line, "METHOD=SAMPLE-AES"):
			return true
		}
	}
	return false
}

// ytDlpDRMRe matches yt-dlp's own DRM messages ("This video is DRM protected",
// "... formats are DRM protected", "The requested format is DRM protected").
var ytDlpDRMRe = regexp.MustCompile(`(?i)\bDRM[ -]protected\b`)

// isDRMError reports whether a failure is a DRM refusal.
func isDRMError(err error) bool {
	return err != nil && (errors.Is(err, errDRM) || ytDlpDRMRe.MatchString(err.Error()))
}

// checkManifestDRM fetches a manifest (a few hundred KB at most) and returns
// errDRM if it declares DRM. Any other problem is left for yt-dlp to report.
func (m *Manager) checkManifestDRM(ctx context.Context, job *Job) error {
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := m.newRequestFor(cctx, http.MethodGet, job, job.URL)
	if err != nil {
		return nil
	}
	resp, err := m.client.Do(req)
	if err != nil {
		return nil
	}
	defer drainAndClose(resp.Body)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if ManifestHasDRM(string(body)) {
		return errDRM
	}
	return nil
}
