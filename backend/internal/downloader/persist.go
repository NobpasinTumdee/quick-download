package downloader

import (
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Journal persists jobs across host restarts. The v2 host plugs in a
// file-backed implementation; v1 leaves it nil and nothing is written.
type Journal interface {
	Save(JobRecord)
	Forget(id string)
}

// JobRecord is the persisted form of a job: enough to resume it, to tell
// whether its partial data still belongs to the file on the server, to clean
// that data up, and to show it in the downloads list of a later session.
type JobRecord struct {
	ID           string  `json:"id"`
	Request      Request `json:"request"`
	Dir          string  `json:"dir"`
	Kind         Kind    `json:"kind"`
	Engine       string  `json:"engine,omitempty"`
	State        State   `json:"state"`
	Title        string  `json:"title,omitempty"`
	Filename     string  `json:"filename,omitempty"`
	FinalPath    string  `json:"finalPath,omitempty"`
	Size         int64   `json:"size"`
	Downloaded   int64   `json:"downloaded,omitempty"`
	Resumable    bool    `json:"resumable,omitempty"`
	ETag         string  `json:"etag,omitempty"`
	LastModified string  `json:"lastModified,omitempty"`
	Error        string  `json:"error,omitempty"`
	ErrorCode    string  `json:"errorCode,omitempty"`
	// Outputs are the files yt-dlp announced. Their .part/.ytdl companions are
	// the job's partial data; Delete removes them.
	Outputs    []string `json:"outputs,omitempty"`
	CreatedAt  int64    `json:"createdAt"`
	FinishedAt int64    `json:"finishedAt,omitempty"`
	UpdatedAt  int64    `json:"updatedAt,omitempty"`
}

// Resume modes, as shown to the user before they press Resume.
const (
	// ResumeContinue: the chunked engine reuses its .part files after checking
	// that the server still has the same file.
	ResumeContinue = "continue"
	// ResumeRestart: nothing reusable was kept; the download starts at zero.
	ResumeRestart = "restart"
	// ResumeTry: yt-dlp decides. It continues its own .part file when the site
	// hands it the same format again, and starts over when it does not.
	ResumeTry = "try"
)

// SetJournal enables persistence. Call it before Run.
func (m *Manager) SetJournal(j Journal) { m.journal = j }

func (m *Manager) persist(job *Job) {
	if m.journal != nil {
		m.journal.Save(job.record())
	}
}

func (j *Job) record() JobRecord {
	snap := j.Snapshot()
	j.mu.RLock()
	defer j.mu.RUnlock()
	return JobRecord{
		ID:           j.ID,
		Request:      j.req,
		Dir:          j.dir,
		Kind:         j.kind,
		Engine:       j.engine,
		State:        j.state,
		Title:        j.title,
		Filename:     j.filename,
		FinalPath:    j.finalPath,
		Size:         j.size,
		Downloaded:   snap.Downloaded,
		Resumable:    j.resumable,
		ETag:         j.etag,
		LastModified: j.lastModified,
		Error:        j.errMsg,
		ErrorCode:    j.errCode,
		Outputs:      append([]string(nil), j.outputs...),
		CreatedAt:    j.createdAt.UnixMilli(),
		FinishedAt:   snap.FinishedAt,
		UpdatedAt:    time.Now().UnixMilli(),
	}
}

// Request returns a copy of what the job was asked to do.
func (j *Job) Request() Request {
	j.mu.RLock()
	defer j.mu.RUnlock()
	return j.req
}

// resumeModeFor says what resuming this job will do.
func (m *Manager) resumeModeFor(engine string, size, downloaded int64, resumable bool) string {
	if engine == EngineYtDlp {
		return ResumeTry
	}
	if engine == EnginePair || engine == EngineRecording {
		return ResumeRestart
	}
	if downloaded > 0 && resumable && size >= m.cfg.MinChunkSize*2 {
		return ResumeContinue
	}
	return ResumeRestart
}

// markInterrupted moves a job that stopped because of a shutdown into the
// interrupted state, recording what a later resume can do with it.
func (m *Manager) markInterrupted(job *Job) {
	snap := job.Snapshot()
	mode := m.resumeModeFor(snap.Engine, snap.Size, snap.Downloaded, snap.Resumable)
	job.mu.Lock()
	job.state = StateInterrupted
	job.resumeMode = mode
	job.mu.Unlock()
}

// Adopt loads the jobs of an earlier session into the table without running
// any of them, so the downloads list survives the host exiting. Finished jobs
// keep their state; anything unfinished becomes "interrupted" and waits for
// the user to resume or delete it. Only the newest maxHistory finished jobs
// are kept; older ones are forgotten.
func (m *Manager) Adopt(recs []JobRecord, maxHistory int) {
	sort.SliceStable(recs, func(a, b int) bool { return recs[a].CreatedAt < recs[b].CreatedAt })

	finished := 0
	for _, r := range recs {
		if r.State.Terminal() {
			finished++
		}
	}
	for _, rec := range recs {
		if rec.ID == "" {
			continue
		}
		if rec.State.Terminal() && finished > maxHistory {
			finished--
			if m.journal != nil {
				m.journal.Forget(rec.ID)
			}
			continue
		}
		job := m.jobFromRecord(rec)
		if !rec.State.Terminal() {
			job.state = StateInterrupted
			job.resumeMode = m.resumeModeFor(job.engine, rec.Size, rec.Downloaded, rec.Resumable)
		}
		m.mu.Lock()
		if _, dup := m.jobs[job.ID]; !dup {
			m.jobs[job.ID] = job
			m.order = append(m.order, job.ID)
		}
		m.mu.Unlock()
		if job.state != rec.State {
			m.persist(job)
		}
	}
	m.Broadcast()
}

func (m *Manager) jobFromRecord(rec JobRecord) *Job {
	kind := rec.Kind
	if kind == "" {
		kind = Classify(rec.Request.URL, rec.Request.Mime, rec.Request.Kind)
	}
	engine := rec.Engine
	if engine == "" {
		engine = kind.Engine()
	}
	job := &Job{
		ID:           rec.ID,
		URL:          rec.Request.URL,
		state:        rec.State,
		createdAt:    time.UnixMilli(rec.CreatedAt),
		req:          rec.Request,
		filename:     rec.Filename,
		finalPath:    rec.FinalPath,
		engine:       engine,
		kind:         kind,
		dir:          rec.Dir,
		title:        rec.Title,
		size:         rec.Size,
		resumable:    rec.Resumable,
		etag:         rec.ETag,
		lastModified: rec.LastModified,
		errMsg:       rec.Error,
		errCode:      rec.ErrorCode,
		outputs:      append([]string(nil), rec.Outputs...),
		savedBytes:   rec.Downloaded,
	}
	if rec.FinishedAt > 0 {
		job.finishedAt = time.UnixMilli(rec.FinishedAt)
	}
	job.ext.percent = -1
	job.ext.eta = -1
	if rec.State == StateCompleted && engine == EngineYtDlp {
		job.extComplete = true
	}
	return job
}

// Restore re-queues an interrupted job under its original id, so the chunked
// engine finds the .part files it left behind and yt-dlp finds its own partial
// file under the same name. req carries fresh cookies from the browser (none
// are ever persisted) and a save folder the caller has validated again:
// approved folders can change between sessions.
func (m *Manager) Restore(rec JobRecord, dir string, req Request) (*Job, error) {
	if rec.ID == "" {
		return nil, fmt.Errorf("journal record has no id")
	}
	if existing, ok := m.Get(rec.ID); ok {
		if existing.State() != StateInterrupted {
			return nil, fmt.Errorf("job %s is already active", rec.ID)
		}
		m.drop(rec.ID)
	}
	u, err := url.Parse(req.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("unsupported or malformed URL: %q", req.URL)
	}

	rec.Request = req
	rec.Dir = dir
	rec.State = StateQueued
	job := m.jobFromRecord(rec)
	job.URL = u.String()
	job.errMsg, job.errCode, job.savedBytes = "", "", 0
	job.finishedAt = time.Time{}
	saved := rec
	job.resume = &saved
	if job.filename == "" {
		job.filename = sanitizeFilename(req.Filename)
	}
	if job.filename == "" && job.kind.Streaming() {
		job.filename = placeholderName(u, job.title)
	}
	m.schedule(job)
	return job, nil
}

// Remove drops a job that is not running from the table and the journal.
func (m *Manager) Remove(id string) error {
	job, ok := m.Get(id)
	if !ok {
		return fmt.Errorf("no such job")
	}
	switch job.State() {
	case StateQueued, StateProbing, StateDownloading, StateMerging:
		return fmt.Errorf("job is running; cancel it first")
	}
	m.drop(id)
	if m.journal != nil {
		m.journal.Forget(id)
	}
	m.Broadcast()
	return nil
}

func (m *Manager) drop(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.jobs, id)
	for i, v := range m.order {
		if v == id {
			m.order = append(m.order[:i:i], m.order[i+1:]...)
			break
		}
	}
}

// Shutdown stops every job without discarding partial data: running jobs
// become "interrupted", queued ones stay queued, and the journal keeps both
// for the next session. It does not wait; see Settled.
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
			m.markInterrupted(j)
			m.persist(j)
		}
	}
}

// discardStaleParts runs after a resumed job is probed. Part files are only
// valid for the exact file version they were cut from: if the size, ETag or
// Last-Modified changed, appending to them would splice two different files
// together, so they are deleted and the download starts over.
//
// A part that cannot be deleted (Windows refuses while anything holds it open:
// an antivirus scan, a preview, a writer that has not let go yet) is retried
// for a few seconds; if it is still there the job fails instead of splicing.
func (m *Manager) discardStaleParts(job *Job, info probeInfo) error {
	job.mu.RLock()
	prev := job.resume
	job.mu.RUnlock()
	if prev == nil {
		return nil
	}
	stale := prev.Size != info.size ||
		(prev.ETag != "" && info.etag != "" && prev.ETag != info.etag) ||
		(prev.LastModified != "" && info.lastModified != "" && prev.LastModified != info.lastModified)
	if !stale {
		return nil
	}
	log.Printf("job %s: remote file changed since the last session (%d -> %d bytes); restarting from zero",
		job.ID, prev.Size, info.size)
	parts, _ := filepath.Glob(filepath.Join(job.TempDir(), job.ID+".part*"))
	for _, p := range parts {
		if err := removeWithRetry(p, staleRemoveTries, staleRemoveWait); err != nil {
			return fmt.Errorf("the file changed on the server, and the partial data of the old version cannot be removed (%w); delete this download and start it again", err)
		}
	}
	return nil
}

// How long a stale part may stay locked before the job gives up.
var (
	staleRemoveTries = 20
	staleRemoveWait  = 150 * time.Millisecond
)

// removeWithRetry deletes a file, retrying while something holds it open.
// A file that is already gone counts as removed.
func removeWithRetry(path string, tries int, wait time.Duration) error {
	var err error
	for i := 0; i < tries; i++ {
		if err = os.Remove(path); err == nil || os.IsNotExist(err) {
			return nil
		}
		time.Sleep(wait)
	}
	return err
}

// formatFileRe matches yt-dlp's per-format intermediates ("x.f137.mp4") and
// the temporary file ffmpeg merges into ("x.temp.mp4").
var formatFileRe = regexp.MustCompile(`(?i)\.(f[0-9]+(-[0-9]+)?|temp)\.[a-z0-9]+$`)

// PartialFiles lists the files an unfinished job left behind: the chunked
// engine's parts and yt-dlp's .part/.ytdl/fragment files and per-format
// intermediates. A finished output is never listed, and nothing outside the
// job's own folder is.
func PartialFiles(rec JobRecord) []string {
	var out []string
	if rec.Dir == "" {
		return nil
	}
	parts, _ := filepath.Glob(filepath.Join(rec.Dir, ".qd-parts", rec.ID+".part*"))
	out = append(out, parts...)

	seen := map[string]bool{}
	add := func(p string) {
		key := strings.ToLower(p)
		if seen[key] {
			return
		}
		if _, err := os.Stat(p); err == nil {
			seen[key] = true
			out = append(out, p)
		}
	}
	// No filepath.Glob here: yt-dlp names end in "[<id>]", which Glob would
	// read as a character class.
	entries, _ := os.ReadDir(rec.Dir)
	for _, o := range rec.Outputs {
		if o == "" || !strings.EqualFold(filepath.Clean(filepath.Dir(o)), filepath.Clean(rec.Dir)) {
			continue
		}
		add(o + ".part")
		add(o + ".ytdl")
		fragPrefix := strings.ToLower(filepath.Base(o) + ".part-Frag")
		for _, e := range entries {
			if strings.HasPrefix(strings.ToLower(e.Name()), fragPrefix) {
				add(filepath.Join(rec.Dir, e.Name()))
			}
		}
		if formatFileRe.MatchString(o) {
			add(o)
		}
	}
	return out
}
