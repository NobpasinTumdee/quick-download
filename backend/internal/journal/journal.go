// Package journal persists the job table so unfinished downloads can resume
// the next time the browser starts the host.
//
// It is an append-only JSON-lines file: every change is one line, written and
// fsynced before the call returns, so a host killed at any instant loses at
// most the line being written. Opening the journal replays it, ignores a torn
// final line, and rewrites it compacted.
//
// Cookies are never written here. They are session credentials, and a resumed
// job asks the extension for fresh ones instead.
package journal

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"

	"github.com/quick-download/backend/internal/downloader"
)

type entry struct {
	Op  string                `json:"op"` // "put" or "del"
	ID  string                `json:"id,omitempty"`
	Job *downloader.JobRecord `json:"job,omitempty"`
}

// Journal implements downloader.Journal on top of a file.
type Journal struct {
	mu   sync.Mutex
	path string
	f    *os.File
	jobs map[string]downloader.JobRecord
}

// Open replays and compacts the journal at path, creating it if needed.
func Open(path string) (*Journal, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	j := &Journal{path: path, jobs: map[string]downloader.JobRecord{}}
	if err := j.replay(); err != nil {
		return nil, err
	}
	if err := j.compact(); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	j.f = f
	return j, nil
}

// Close flushes nothing (every write is already synced) and releases the file.
func (j *Journal) Close() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.f == nil {
		return nil
	}
	err := j.f.Close()
	j.f = nil
	return err
}

// Save records the current state of a job.
func (j *Journal) Save(rec downloader.JobRecord) {
	rec = scrub(rec)
	j.mu.Lock()
	defer j.mu.Unlock()
	j.jobs[rec.ID] = rec
	j.appendLocked(entry{Op: "put", Job: &rec})
}

// Forget drops a job (cleared by the user, or finished and acknowledged).
func (j *Journal) Forget(id string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if _, ok := j.jobs[id]; !ok {
		return
	}
	delete(j.jobs, id)
	j.appendLocked(entry{Op: "del", ID: id})
}

// Unfinished returns every job that had not reached a terminal state, oldest
// first: the downloads to offer for resuming.
func (j *Journal) Unfinished() []downloader.JobRecord {
	j.mu.Lock()
	defer j.mu.Unlock()
	var out []downloader.JobRecord
	for _, r := range j.jobs {
		if !r.State.Terminal() {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(a, b int) bool { return out[a].CreatedAt < out[b].CreatedAt })
	return out
}

// All returns every recorded job, oldest first.
func (j *Journal) All() []downloader.JobRecord {
	j.mu.Lock()
	defer j.mu.Unlock()
	out := make([]downloader.JobRecord, 0, len(j.jobs))
	for _, r := range j.jobs {
		out = append(out, r)
	}
	sort.Slice(out, func(a, b int) bool { return out[a].CreatedAt < out[b].CreatedAt })
	return out
}

func (j *Journal) appendLocked(e entry) {
	if j.f == nil {
		return
	}
	line, err := json.Marshal(e)
	if err != nil {
		return
	}
	line = append(line, '\n')
	if _, err := j.f.Write(line); err == nil {
		_ = j.f.Sync()
	}
}

func (j *Journal) replay() error {
	raw, err := os.ReadFile(j.path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	for sc.Scan() {
		var e entry
		if json.Unmarshal(sc.Bytes(), &e) != nil {
			// A torn line from a crash mid-write; everything before it is intact.
			continue
		}
		switch {
		case e.Op == "put" && e.Job != nil && e.Job.ID != "":
			j.jobs[e.Job.ID] = scrub(*e.Job)
		case e.Op == "del":
			delete(j.jobs, e.ID)
		}
	}
	return nil
}

// compact rewrites the file with one line per live job, atomically.
func (j *Journal) compact() error {
	var b bytes.Buffer
	for _, r := range j.jobs {
		rec := r
		line, err := json.Marshal(entry{Op: "put", Job: &rec})
		if err != nil {
			return err
		}
		b.Write(line)
		b.WriteByte('\n')
	}
	tmp := j.path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(b.Bytes()); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	f.Close()
	if err := os.Rename(tmp, j.path); err != nil {
		return fmt.Errorf("compact journal: %w", err)
	}
	return nil
}

// scrub removes credentials before anything touches the disk.
func scrub(r downloader.JobRecord) downloader.JobRecord {
	r.Request.Cookie = ""
	r.Request.Cookies = nil
	return r
}
