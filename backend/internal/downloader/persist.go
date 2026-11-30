package downloader

import (
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"time"
)

// Journal persists jobs across host restarts. The v2 host plugs in a
// file-backed implementation; v1 leaves it nil and nothing is written.
type Journal interface {
	Save(JobRecord)
	Forget(id string)
}

// JobRecord is the persisted form of a job: enough to resume it, and to tell
// whether its partial data still belongs to the file on the server.
type JobRecord struct {
	ID           string  `json:"id"`
	Request      Request `json:"request"`
	Dir          string  `json:"dir"`
	Kind         Kind    `json:"kind"`
	State        State   `json:"state"`
	Filename     string  `json:"filename,omitempty"`
	FinalPath    string  `json:"finalPath,omitempty"`
	Size         int64   `json:"size"`
	ETag         string  `json:"etag,omitempty"`
	LastModified string  `json:"lastModified,omitempty"`
	Error        string  `json:"error,omitempty"`
	CreatedAt    int64   `json:"createdAt"`
}

// SetJournal enables persistence. Call it before Run.
func (m *Manager) SetJournal(j Journal) { m.journal = j }

func (m *Manager) persist(job *Job) {
	if m.journal != nil {
		m.journal.Save(job.record())
	}
}

func (j *Job) record() JobRecord {
	j.mu.RLock()
	defer j.mu.RUnlock()
	return JobRecord{
		ID:           j.ID,
		Request:      j.req,
		Dir:          j.dir,
		Kind:         j.kind,
		State:        j.state,
		Filename:     j.filename,
		FinalPath:    j.finalPath,
		Size:         j.size,
		ETag:         j.etag,
		LastModified: j.lastModified,
		Error:        j.errMsg,
		CreatedAt:    j.createdAt.UnixMilli(),
	}
}

// Restore re-queues a job from the journal under its original id, so the
// chunked engine finds the .part files it left behind and yt-dlp finds its own
// partial file under the same name. cookies replaces the (never persisted)
// credentials with fresh ones from the browser; it may be empty.
//
// dir must already have been validated by the caller: approved folders can
// change between sessions.
func (m *Manager) Restore(rec JobRecord, dir string, req Request) (*Job, error) {
	if rec.ID == "" {
		return nil, fmt.Errorf("journal record has no id")
	}
	if _, ok := m.Get(rec.ID); ok {
		return nil, fmt.Errorf("job %s is already active", rec.ID)
	}
	u, err := url.Parse(req.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("unsupported or malformed URL: %q", req.URL)
	}

	kind := rec.Kind
	if kind == "" {
		kind = Classify(u.String(), req.Mime, req.Kind)
	}
	created := time.UnixMilli(rec.CreatedAt)
	if rec.CreatedAt == 0 {
		created = time.Now()
	}
	saved := rec
	job := &Job{
		ID:        rec.ID,
		URL:       u.String(),
		state:     StateQueued,
		createdAt: created,
		req:       req,
		filename:  rec.Filename,
		engine:    kind.Engine(),
		kind:      kind,
		dir:       dir,
		title:     req.Title,
		resume:    &saved,
	}
	if job.filename == "" {
		job.filename = sanitizeFilename(req.Filename)
	}
	job.ext.percent = -1
	job.ext.eta = -1
	if job.filename == "" && kind.Streaming() {
		job.filename = placeholderName(u, job.title)
	}
	m.schedule(job)
	return job, nil
}

// Shutdown stops every job without discarding partial data: running jobs
// become "interrupted", queued ones stay queued, and the journal keeps both
// for the next session. It does not wait; cancel Run's context afterwards.
func (m *Manager) Shutdown() {
	m.stopping.Store(true)
	m.mu.RLock()
	jobs := make([]*Job, 0, len(m.jobs))
	for _, j := range m.jobs {
		jobs = append(jobs, j)
	}
	m.mu.RUnlock()
	for _, j := range jobs {
		switch j.State() {
		case StateProbing, StateDownloading, StateMerging:
			j.interrupt()
			m.persist(j)
		}
	}
}

// discardStaleParts runs after a resumed job is probed. Part files are only
// valid for the exact file version they were cut from: if the size, ETag or
// Last-Modified changed, appending to them would splice two different files
// together, so they are deleted and the download starts over.
func (m *Manager) discardStaleParts(job *Job, info probeInfo) {
	job.mu.RLock()
	prev := job.resume
	job.mu.RUnlock()
	if prev == nil {
		return
	}
	stale := prev.Size != info.size ||
		(prev.ETag != "" && info.etag != "" && prev.ETag != info.etag) ||
		(prev.LastModified != "" && info.lastModified != "" && prev.LastModified != info.lastModified)
	if !stale {
		return
	}
	parts, _ := filepath.Glob(filepath.Join(job.TempDir(), job.ID+".part*"))
	for _, p := range parts {
		_ = os.Remove(p)
	}
	log.Printf("job %s: remote file changed since the last session (%d -> %d bytes); restarting from zero",
		job.ID, prev.Size, info.size)
}
