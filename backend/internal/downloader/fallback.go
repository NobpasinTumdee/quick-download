package downloader

import (
	"log"
	"net/url"
	"time"
)

// fallBack switches a failed site-adapter job to yt-dlp on its post page,
// once. It reports whether the job should run again.
//
// Adapters hand us direct CDN links. Those can expire or be refused; yt-dlp
// on the post page is slower but resolves fresh ones. DRM and cancellations
// are final and never fall back.
func (m *Manager) fallBack(job *Job) bool {
	if m.stopping.Load() {
		return false
	}
	job.mu.Lock()
	defer job.mu.Unlock()
	if job.state != StateFailed || job.fellBack || job.req.FallbackURL == "" || job.errCode == CodeDRM {
		return false
	}
	reason := job.errMsg
	job.fellBack = true
	job.URL = job.req.FallbackURL
	job.req.Kind = string(KindSite)
	job.req.AudioURL = ""
	job.kind = KindSite
	job.engine = EngineYtDlp
	job.state = StateQueued
	job.errMsg = ""
	job.errCode = ""
	job.finishedAt = time.Time{}
	job.size = 0
	job.chunks = nil
	job.finalPath = ""
	job.finalPathLocked = false
	job.outputs = nil
	if u, err := url.Parse(job.URL); err == nil {
		job.filename = placeholderName(u, job.title)
	}
	log.Printf("job %s: adapter download failed (%s); falling back to yt-dlp on %s", job.ID, reason, job.URL)
	return true
}
