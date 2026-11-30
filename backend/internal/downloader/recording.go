package downloader

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// MSE recordings (experimental, off by default in the extension).
//
// When nothing else can find a file, the extension can record what a page's
// player appends to its MediaSource buffers while the user plays the video:
// one track per SourceBuffer (usually a video and an audio track). The bytes
// arrive here in order, are written to <temp>\rec-<id>\, and a "recording" job
// then joins the tracks with ffmpeg -c copy, exactly like a pair job.
//
// The extension refuses DRM pages (setMediaKeys / requestMediaKeySystemAccess)
// before anything is sent; a recording of encrypted media would only be
// ciphertext anyway, and Quick Download never works around DRM.

const (
	// KindRecording is a set of MSE tracks recorded in the page.
	KindRecording Kind = "recording"
	// EngineRecording joins the recorded tracks.
	EngineRecording = "recording"

	maxRecordingBytes  = 4 << 30
	maxRecordingTracks = 4
	maxRecordings      = 2
	recordingIdle      = 10 * time.Minute
)

type recTrack struct {
	mime  string
	path  string
	next  int
	bytes int64
}

type recording struct {
	id       string
	dir      string
	pageURL  string
	title    string
	savePath string
	tracks   []*recTrack
	total    int64
	touched  time.Time
}

type recordings struct {
	mu   sync.Mutex
	recs map[string]*recording
}

// BeginRecording opens a recording of the given track MIME types.
func (m *Manager) BeginRecording(pageURL, title, savePath string, mimes []string) (string, error) {
	u, err := url.Parse(pageURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", errors.New("a recording needs the page's http(s) address")
	}
	if len(mimes) == 0 || len(mimes) > maxRecordingTracks {
		return "", fmt.Errorf("a recording has 1 to %d tracks", maxRecordingTracks)
	}
	for _, mt := range mimes {
		if recordingExt(mt) == "" {
			return "", fmt.Errorf("unsupported track type %q", mt)
		}
	}
	dir, err := resolveDownloadDir(m.cfg.DownloadDir, savePath)
	if err != nil {
		return "", err
	}

	m.rec.mu.Lock()
	defer m.rec.mu.Unlock()
	m.sweepRecordingsLocked()
	if m.rec.recs == nil {
		m.rec.recs = map[string]*recording{}
	}
	if len(m.rec.recs) >= maxRecordings {
		return "", errors.New("too many recordings are being saved at once")
	}
	r := &recording{id: newID(), pageURL: u.String(), title: strings.TrimSpace(title), savePath: dir, touched: time.Now()}
	r.dir = filepath.Join(m.cfg.TempDir, "rec-"+r.id)
	if err := os.MkdirAll(r.dir, 0o700); err != nil {
		return "", fmt.Errorf("cannot create temp dir: %w", err)
	}
	for i, mt := range mimes {
		p := filepath.Join(r.dir, fmt.Sprintf("track%d%s", i, recordingExt(mt)))
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			_ = os.RemoveAll(r.dir)
			return "", err
		}
		r.tracks = append(r.tracks, &recTrack{mime: mt, path: p})
	}
	m.rec.recs[r.id] = r
	log.Printf("recording %s: %d track(s) %v from %s", r.id, len(mimes), mimes, u.Host)
	return r.id, nil
}

// AppendRecording adds the next piece of one track. Pieces must arrive in order.
func (m *Manager) AppendRecording(id string, track, seq int, data []byte) error {
	m.rec.mu.Lock()
	defer m.rec.mu.Unlock()
	r, ok := m.rec.recs[id]
	if !ok {
		return errors.New("no such recording")
	}
	if track < 0 || track >= len(r.tracks) {
		return errors.New("no such track")
	}
	t := r.tracks[track]
	if seq != t.next {
		return fmt.Errorf("track %d: piece %d arrived, expected %d", track, seq, t.next)
	}
	if r.total+int64(len(data)) > maxRecordingBytes {
		m.abortLocked(r)
		return errors.New("the recording is larger than 4 GB; stopped")
	}
	f, err := os.OpenFile(t.path, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	t.next++
	t.bytes += int64(len(data))
	r.total += int64(len(data))
	r.touched = time.Now()
	return nil
}

// FinishRecording turns a complete recording into a job that joins the tracks.
func (m *Manager) FinishRecording(id string) (*Job, error) {
	m.rec.mu.Lock()
	r, ok := m.rec.recs[id]
	if ok {
		delete(m.rec.recs, id)
	}
	m.rec.mu.Unlock()
	if !ok {
		return nil, errors.New("no such recording")
	}
	for i, t := range r.tracks {
		if t.bytes == 0 {
			_ = os.RemoveAll(r.dir)
			return nil, fmt.Errorf("track %d is empty: play the video first", i)
		}
	}
	name := sanitizeFilename(r.title)
	if name == "" {
		name = "recording"
	}
	job := &Job{
		ID:        newID(),
		URL:       r.pageURL,
		state:     StateQueued,
		createdAt: time.Now(),
		req:       Request{URL: r.pageURL, Title: r.title, Kind: string(KindRecording)},
		filename:  name + ".mp4",
		engine:    EngineRecording,
		kind:      KindRecording,
		dir:       r.savePath,
		title:     r.title,
		recording: r,
		size:      r.total,
	}
	job.ext.percent = -1
	job.ext.eta = -1
	m.schedule(job)
	return job, nil
}

// AbortRecording drops a recording and its temp files.
func (m *Manager) AbortRecording(id string) {
	m.rec.mu.Lock()
	defer m.rec.mu.Unlock()
	if r, ok := m.rec.recs[id]; ok {
		m.abortLocked(r)
	}
}

func (m *Manager) abortLocked(r *recording) {
	delete(m.rec.recs, r.id)
	_ = os.RemoveAll(r.dir)
	log.Printf("recording %s dropped", r.id)
}

// sweepRecordingsLocked drops recordings that stopped receiving data (the tab
// was closed mid-transfer).
func (m *Manager) sweepRecordingsLocked() {
	for _, r := range m.rec.recs {
		if time.Since(r.touched) > recordingIdle {
			m.abortLocked(r)
		}
	}
}

// recordingsOpen reports whether a recording is still being received.
func (m *Manager) recordingsOpen() bool {
	m.rec.mu.Lock()
	defer m.rec.mu.Unlock()
	m.sweepRecordingsLocked()
	return len(m.rec.recs) > 0
}

// runRecording joins the recorded tracks into job.finalPath.
func (m *Manager) runRecording(ctx context.Context, job *Job) error {
	job.mu.RLock()
	r := job.recording
	name := job.filename
	job.mu.RUnlock()
	// The data is used once: a retry after a failure must not find stale paths.
	job.mu.Lock()
	job.recording = nil
	job.mu.Unlock()
	if r == nil {
		return errors.New("the recorded data was lost when the engine stopped; record again")
	}
	defer os.RemoveAll(r.dir)
	tools := m.cfg.Tools()
	if !tools.Ffmpeg.Found {
		return fmt.Errorf("ffmpeg is required to save a recording but was not found (%s)", firstDir(tools.SearchedIn))
	}
	inputs := make([]string, len(r.tracks))
	for i, t := range r.tracks {
		inputs[i] = t.path
	}
	stem := strings.TrimSuffix(name, filepath.Ext(name))
	out, err := uniquePath(job.Dir(), stem+".mp4")
	if err != nil {
		return err
	}
	muxErr := m.muxFiles(ctx, tools.Ffmpeg.Path, inputs, out, false)
	if muxErr != nil && ctx.Err() == nil {
		_ = os.Remove(out)
		log.Printf("job %s: MP4 mux failed (%v); trying MKV", job.ID, muxErr)
		if out, err = uniquePath(job.Dir(), stem+".mkv"); err != nil {
			return err
		}
		muxErr = m.muxFiles(ctx, tools.Ffmpeg.Path, inputs, out, true)
	}
	if muxErr != nil {
		_ = os.Remove(out)
		return fmt.Errorf("cannot save the recording: %w", muxErr)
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

// muxFiles copies every stream of every input into one file, re-encoding nothing.
func (m *Manager) muxFiles(ctx context.Context, ffmpeg string, inputs []string, out string, mkv bool) error {
	args := []string{"-hide_banner", "-loglevel", "error", "-nostdin", "-y"}
	for _, in := range inputs {
		args = append(args, "-i", in)
	}
	for i := range inputs {
		args = append(args, "-map", fmt.Sprintf("%d", i))
	}
	args = append(args, "-c", "copy")
	return m.runFfmpeg(ctx, ffmpeg, args, out, mkv)
}

// recordingExt is the container a recorded track's MIME type implies, or "".
func recordingExt(mime string) string {
	mt := strings.ToLower(strings.TrimSpace(strings.SplitN(mime, ";", 2)[0]))
	switch mt {
	case "video/mp4", "audio/mp4":
		return ".mp4"
	case "video/webm", "audio/webm":
		return ".webm"
	case "audio/mpeg":
		return ".mp3"
	case "audio/aac":
		return ".aac"
	case "video/mp2t":
		return ".ts"
	}
	return ""
}
