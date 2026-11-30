package downloader

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// A "pair" job is a video track and an audio track that a site adapter found
// separately (Instagram and Facebook serve their best quality that way). Both
// are downloaded with the HTTP engine and then joined without re-encoding:
//
//	ffmpeg -i video -i audio -map 0:v:0 -map 1:a:0 -c copy out.mp4
//
// If the codecs cannot live in MP4 (VP9/Opus from some CDNs, for example),
// the same copy goes into MKV instead.

// runPair downloads both tracks and muxes them into job.finalPath.
func (m *Manager) runPair(ctx context.Context, job *Job) error {
	tools := m.cfg.Tools()
	if !tools.Ffmpeg.Found {
		return fmt.Errorf("ffmpeg is required to join the video and audio tracks but was not found. Put ffmpeg%s next to the engine (%s)",
			exeSuffix(), firstDir(tools.SearchedIn))
	}
	job.mu.RLock()
	videoURL, audioURL := job.URL, job.req.AudioURL
	job.mu.RUnlock()

	if err := os.MkdirAll(job.TempDir(), 0o755); err != nil {
		return fmt.Errorf("cannot create temp dir: %w", err)
	}
	videoPath := filepath.Join(job.TempDir(), job.ID+".video")
	audioPath := filepath.Join(job.TempDir(), job.ID+".audio")
	defer os.Remove(videoPath)
	defer os.Remove(audioPath)

	// Two counters, so progress covers both tracks.
	vc := &Chunk{Index: 0}
	ac := &Chunk{Index: 1}
	vSize := m.contentLength(ctx, job, videoURL)
	aSize := m.contentLength(ctx, job, audioURL)
	vc.End, ac.End = vSize-1, aSize-1
	job.mu.Lock()
	job.chunks = []*Chunk{vc, ac}
	if vSize > 0 && aSize > 0 {
		job.size = vSize + aSize
	}
	job.mu.Unlock()
	m.Broadcast()

	if err := m.fetchTrack(ctx, job, videoURL, videoPath, vc); err != nil {
		return fmt.Errorf("video track: %w", err)
	}
	if err := m.fetchTrack(ctx, job, audioURL, audioPath, ac); err != nil {
		return fmt.Errorf("audio track: %w", err)
	}

	job.setState(StateMerging)
	m.Broadcast()

	job.mu.RLock()
	name := job.filename
	job.mu.RUnlock()
	if name == "" {
		name = job.ID + ".mp4"
	}
	stem := strings.TrimSuffix(name, filepath.Ext(name))

	out, err := uniquePath(job.Dir(), stem+".mp4")
	if err != nil {
		return err
	}
	muxErr := m.mux(ctx, tools.Ffmpeg.Path, videoPath, audioPath, out, false)
	if muxErr != nil && ctx.Err() == nil {
		_ = os.Remove(out)
		log.Printf("job %s: MP4 mux failed (%v); trying MKV", job.ID, muxErr)
		out, err = uniquePath(job.Dir(), stem+".mkv")
		if err != nil {
			return err
		}
		muxErr = m.mux(ctx, tools.Ffmpeg.Path, videoPath, audioPath, out, true)
	}
	if muxErr != nil {
		_ = os.Remove(out)
		return fmt.Errorf("cannot join the tracks: %w", muxErr)
	}

	job.mu.Lock()
	job.finalPath = out
	job.filename = filepath.Base(out)
	if fi, err := os.Stat(out); err == nil {
		job.size = fi.Size()
	}
	job.mu.Unlock()
	return nil
}

// mux joins the two tracks without re-encoding.
func (m *Manager) mux(ctx context.Context, ffmpeg, video, audio, out string, mkv bool) error {
	args := []string{"-hide_banner", "-loglevel", "error", "-nostdin", "-y",
		"-i", video, "-i", audio, "-map", "0:v:0", "-map", "1:a:0", "-c", "copy"}
	return m.runFfmpeg(ctx, ffmpeg, args, out, mkv)
}

// runFfmpeg finishes args with the output format and file, and runs ffmpeg.
func (m *Manager) runFfmpeg(ctx context.Context, ffmpeg string, args []string, out string, mkv bool) error {
	if mkv {
		args = append(args, "-f", "matroska")
	} else {
		args = append(args, "-movflags", "+faststart", "-f", "mp4")
	}
	args = append(args, out)
	cmd := exec.CommandContext(ctx, ffmpeg, args...)
	configureProcAttr(cmd)
	tail := newRingBuffer(20)
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("cannot start ffmpeg: %w", err)
	}
	scanLines(stderr, tail.add)
	if err := cmd.Wait(); err != nil {
		if msg := strings.TrimSpace(tail.String()); msg != "" {
			return fmt.Errorf("%w: %s", err, msg)
		}
		return err
	}
	return nil
}

// contentLength asks for the size of one track; -1 when unknown.
func (m *Manager) contentLength(ctx context.Context, job *Job, rawURL string) int64 {
	hctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := m.newRequestFor(hctx, http.MethodHead, job, rawURL)
	if err != nil {
		return -1
	}
	resp, err := m.client.Do(req)
	if err != nil {
		return -1
	}
	drainAndClose(resp.Body)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return -1
	}
	return resp.ContentLength
}

// fetchTrack downloads one track, retrying transient failures from where it
// stopped when the server allows ranges.
func (m *Manager) fetchTrack(ctx context.Context, job *Job, rawURL, path string, c *Chunk) error {
	var lastErr error
	for attempt := 0; attempt <= m.cfg.MaxRetries; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(attempt) * time.Second):
			}
		}
		err := m.fetchTrackOnce(ctx, job, rawURL, path, c)
		if err == nil {
			c.done.Store(true)
			return nil
		}
		if ctx.Err() != nil || permanent(err) {
			return err
		}
		lastErr = err
		log.Printf("job %s: track %d attempt %d failed: %v", job.ID, c.Index, attempt+1, err)
	}
	return lastErr
}

func (m *Manager) fetchTrackOnce(ctx context.Context, job *Job, rawURL, path string, c *Chunk) error {
	have := c.downloaded.Load()
	req, err := m.newRequestFor(ctx, http.MethodGet, job, rawURL)
	if err != nil {
		return err
	}
	if have > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", have))
	}
	resp, err := m.client.Do(req)
	if err != nil {
		return err
	}
	defer drainAndClose(resp.Body)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return statusError(resp)
	}
	flags := os.O_CREATE | os.O_WRONLY
	if have > 0 && resp.StatusCode == http.StatusPartialContent {
		flags |= os.O_APPEND
	} else {
		flags |= os.O_TRUNC
		c.downloaded.Store(0)
	}
	f, err := os.OpenFile(path, flags, 0o644)
	if err != nil {
		return fmt.Errorf("cannot create track file: %w", err)
	}
	defer f.Close()
	if _, err := io.Copy(f, &progressReader{r: resp.Body, counter: c}); err != nil {
		return err
	}
	if c.End < 0 {
		c.End = c.downloaded.Load() - 1
	}
	return f.Sync()
}

// errDRM marks media that is DRM-protected; it is never retried or worked around.
var errDRM = errors.New("DRM-protected – cannot be downloaded")
