package downloader

import (
	"context"
	"log"
	"regexp"
	"time"
)

// YtDlpRefresher checks for a newer yt-dlp and installs it. idle reports
// whether no other yt-dlp is running (its files are in use otherwise). It
// returns true when a newer yt-dlp is now installed.
type YtDlpRefresher func(ctx context.Context, idle func() bool) bool

// SetYtDlpRefresher enables update-and-retry-once on extractor errors.
func (m *Manager) SetYtDlpRefresher(fn YtDlpRefresher) {
	m.mu.Lock()
	m.ytdlpRefresh = fn
	m.mu.Unlock()
}

// SetJSRuntime sets how a YouTube job gets its JavaScript runtime (deno.exe).
func (m *Manager) SetJSRuntime(fn func(ctx context.Context) (string, error)) {
	m.mu.Lock()
	m.jsRuntime = fn
	m.mu.Unlock()
}

// prepareJSRuntime makes Deno available to a YouTube job, downloading it the
// first time. Without it yt-dlp still runs, with fewer formats.
func (m *Manager) prepareJSRuntime(ctx context.Context, job *Job) {
	m.mu.RLock()
	fn := m.jsRuntime
	m.mu.RUnlock()
	if fn == nil || !isYouTubeURL(job.URL) {
		return
	}
	job.setPhase("preparing")
	m.Broadcast()
	exe, err := fn(ctx)
	if err != nil {
		log.Printf("job %s: no JavaScript runtime for YouTube (%v); some formats may be missing", job.ID, err)
		return
	}
	job.mu.Lock()
	job.jsRuntime = exe
	job.mu.Unlock()
}

// extractorErrorRe matches yt-dlp failures that a newer yt-dlp often fixes:
// a site changed its page or player. Network, login, DRM and "not found"
// errors are deliberately not here; a new yt-dlp would not help with them.
var extractorErrorRe = regexp.MustCompile(`(?i)(unable to extract|unable to parse|failed to (extract|parse|decrypt)|signature (extraction|function)|nsig extraction|n challenge|please report this issue|using yt-dlp -U|unsupported url)`)

// IsExtractorError reports whether a yt-dlp failure looks like an outdated extractor.
func IsExtractorError(msg string) bool { return extractorErrorRe.MatchString(msg) }

// retryAfterYtDlpUpdate updates yt-dlp after an extractor error and, if a
// newer one was installed, prepares the job to run once more.
func (m *Manager) retryAfterYtDlpUpdate(ctx context.Context, job *Job) bool {
	m.mu.RLock()
	refresh := m.ytdlpRefresh
	m.mu.RUnlock()
	if refresh == nil || m.stopping.Load() {
		return false
	}
	job.mu.Lock()
	eligible := job.state == StateFailed && job.engine == EngineYtDlp && !job.updateRetried &&
		job.errCode != CodeDRM && IsExtractorError(job.errMsg)
	if eligible {
		job.updateRetried = true
	}
	reason := job.errMsg
	job.mu.Unlock()
	if !eligible {
		return false
	}
	log.Printf("job %s: yt-dlp extractor error; checking for a newer yt-dlp", job.ID)
	if !refresh(ctx, func() bool { return m.otherYtDlpRunning(job.ID) == 0 }) {
		log.Printf("job %s: no newer yt-dlp; the failure stands (%s)", job.ID, trimBytes(reason, 200))
		return false
	}
	job.resetForRerun()
	log.Printf("job %s: yt-dlp was updated; retrying once", job.ID)
	return true
}

// otherYtDlpRunning counts yt-dlp jobs other than id that are in progress.
func (m *Manager) otherYtDlpRunning(id string) int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	n := 0
	for jid, j := range m.jobs {
		if jid == id {
			continue
		}
		j.mu.RLock()
		active := j.engine == EngineYtDlp && (j.state == StateDownloading || j.state == StateProbing || j.state == StateMerging)
		j.mu.RUnlock()
		if active {
			n++
		}
	}
	return n
}

// resetForRerun clears what a failed run left, so execute can start over.
func (j *Job) resetForRerun() {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.state = StateQueued
	j.errMsg = ""
	j.errCode = ""
	j.finishedAt = time.Time{}
	j.outputs = nil
	j.finalPath = ""
	j.finalPathLocked = false
	j.chunks = nil
	j.size = 0
}
