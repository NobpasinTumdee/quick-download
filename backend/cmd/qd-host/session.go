package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/quick-download/backend/internal/config"
	"github.com/quick-download/backend/internal/cookiefile"
	"github.com/quick-download/backend/internal/downloader"
	"github.com/quick-download/backend/internal/journal"
	"github.com/quick-download/backend/internal/nativemsg"
	"github.com/quick-download/backend/internal/saveroots"
	"github.com/quick-download/backend/internal/updater"
)

// protocolVersion is bumped on any incompatible change to the messages below.
const protocolVersion = 1

// message is every request the extension can send. Fields unused by a given
// type are simply empty.
//
//	{"v":1,"id":"7","type":"enqueue","request":{...}}
type message struct {
	V          int                 `json:"v"`
	ID         string              `json:"id"`
	Type       string              `json:"type"`
	Request    *downloader.Request `json:"request,omitempty"`
	JobID      string              `json:"jobId,omitempty"`
	Path       string              `json:"path,omitempty"`
	Cookies    []cookiefile.Cookie `json:"cookies,omitempty"`
	ExtVersion string              `json:"extVersion,omitempty"`
	// AutoUpdate is the extension's "update automatically" setting (hello).
	AutoUpdate *bool `json:"autoUpdate,omitempty"`
	// CleanupDays (hello): delete interrupted jobs, and their partial files,
	// that have not been touched for this many days. 0 keeps them forever.
	CleanupDays int `json:"cleanupDays,omitempty"`

	// MSE recordings (record.*): track MIME types, then base64 pieces.
	Tracks []string `json:"tracks,omitempty"`
	RecID  string   `json:"recId,omitempty"`
	Track  int      `json:"track,omitempty"`
	Seq    int      `json:"seq,omitempty"`
	Data   string   `json:"data,omitempty"`
}

// maxHistory is how many finished jobs the downloads list keeps across
// sessions.
const maxHistory = 200

// reply answers exactly one message, echoing its id.
type reply struct {
	V     int    `json:"v"`
	ID    string `json:"id,omitempty"`
	Type  string `json:"type"` // "result"
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
	Data  any    `json:"data,omitempty"`
}

// event is pushed without being asked for: job snapshots.
type event struct {
	V     int    `json:"v"`
	Type  string `json:"type"` // "event"
	Event string `json:"event"`
	Data  any    `json:"data"`
}

// session is one connected extension: the port, the engine and the state.
type session struct {
	cfg     *config.Config
	mgr     *downloader.Manager
	journal *journal.Journal
	roots   *saveroots.Roots
	out     *nativemsg.Writer

	upd *updater.Updater
	// manualUpdates is set when the extension turned automatic updates off.
	manualUpdates atomic.Bool

	mu           sync.Mutex
	lastActivity time.Time
}

func (s *session) touch() {
	s.mu.Lock()
	s.lastActivity = time.Now()
	s.mu.Unlock()
}

func (s *session) idleFor() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return time.Since(s.lastActivity)
}

// Publish satisfies downloader.EventSink: every snapshot goes to the port.
func (s *session) Publish(v any) {
	payload, ok := v.(map[string]any)
	if !ok {
		return
	}
	jobs, _ := payload["jobs"].([]downloader.JobSnapshot)
	err := s.out.Write(event{V: protocolVersion, Type: "event", Event: "snapshot", Data: map[string]any{"jobs": jobs}})
	if errors.Is(err, nativemsg.ErrMessageTooLarge) {
		// Chrome caps host->browser messages at 1 MiB. Per-connection detail
		// is the bulky part and the least important; drop it and retry.
		for i := range jobs {
			jobs[i].Chunks = nil
		}
		err = s.out.Write(event{V: protocolVersion, Type: "event", Event: "snapshot", Data: map[string]any{"jobs": jobs, "trimmed": true}})
	}
	if err != nil {
		log.Printf("publish: %v", err)
	}
}

// handle runs one request and always produces exactly one reply.
func (s *session) handle(raw []byte) (r reply) {
	s.touch()
	var msg message
	if err := json.Unmarshal(raw, &msg); err != nil {
		return reply{V: protocolVersion, Type: "result", Error: "malformed message: " + err.Error()}
	}
	r = reply{V: protocolVersion, ID: msg.ID, Type: "result"}
	defer func() {
		if p := recover(); p != nil {
			log.Printf("panic handling %q: %v", msg.Type, p)
			r.OK, r.Data, r.Error = false, nil, fmt.Sprintf("internal error: %v", p)
		}
	}()
	if msg.V != protocolVersion {
		r.Error = fmt.Sprintf("protocol version %d not supported (host speaks %d)", msg.V, protocolVersion)
		return r
	}

	data, err := s.dispatch(msg)
	if err != nil {
		r.Error = err.Error()
		return r
	}
	r.OK, r.Data = true, data
	return r
}

func (s *session) dispatch(msg message) (any, error) {
	switch msg.Type {
	case "hello":
		cleaned := 0
		if msg.CleanupDays > 0 {
			cleaned = s.cleanupInterrupted(time.Duration(msg.CleanupDays) * 24 * time.Hour)
		}
		if msg.AutoUpdate != nil {
			s.manualUpdates.Store(!*msg.AutoUpdate)
		}
		s.maybeCheckUpdates()
		tools := s.cfg.Tools()
		return map[string]any{
			"update":             s.updateStatus(),
			"installedExtension": s.installedExtension(),
			"host":               "qd-host",
			"hostVersion":        version,
			"protocol":           protocolVersion,
			"toolsReady":         tools.Ready(),
			"tools":              tools,
			"roots":              s.roots.List(),
			"defaultRoot":        s.roots.Default(),
			"unfinished":         s.journal.Unfinished(),
			"cleaned":            cleaned,
			"jobs":               s.mgr.Snapshot(),
		}, nil

	case "list":
		return map[string]any{"jobs": s.mgr.Snapshot()}, nil

	case "enqueue":
		if msg.Request == nil {
			return nil, errors.New("missing request")
		}
		req := *msg.Request
		dir, err := s.roots.Resolve(req.SavePath)
		if err != nil {
			return nil, err
		}
		req.SavePath = dir
		job, err := s.mgr.Enqueue(req)
		if err != nil {
			return nil, err
		}
		return map[string]any{"jobId": job.ID}, nil

	case "record.begin":
		if msg.Request == nil {
			return nil, errors.New("missing request")
		}
		dir, err := s.roots.Resolve(msg.Request.SavePath)
		if err != nil {
			return nil, err
		}
		id, err := s.mgr.BeginRecording(msg.Request.URL, msg.Request.Title, dir, msg.Tracks)
		if err != nil {
			return nil, err
		}
		return map[string]any{"recId": id}, nil
	case "record.chunk":
		data, err := base64.StdEncoding.DecodeString(msg.Data)
		if err != nil {
			return nil, errors.New("bad recording data")
		}
		return nil, s.mgr.AppendRecording(msg.RecID, msg.Track, msg.Seq, data)
	case "record.finish":
		job, err := s.mgr.FinishRecording(msg.RecID)
		if err != nil {
			return nil, err
		}
		return map[string]any{"jobId": job.ID}, nil
	case "record.abort":
		s.mgr.AbortRecording(msg.RecID)
		return nil, nil

	case "cancel":
		if !s.mgr.Cancel(msg.JobID) {
			return nil, errors.New("no such job")
		}
		return nil, nil

	case "retry":
		return s.retry(msg)

	case "clear":
		return map[string]any{"removed": s.mgr.ClearFinished()}, nil

	case "reveal":
		job, ok := s.mgr.Get(msg.JobID)
		if !ok {
			return nil, errors.New("no such job")
		}
		path := job.Snapshot().Path
		if path == "" {
			return nil, errors.New("file not written yet")
		}
		// explorer.exe exits with code 1 even on success; only a start failure counts.
		return nil, exec.Command("explorer.exe", "/select,"+filepath.Clean(path)).Start()

	case "resume":
		return s.resume(msg)

	case "discard":
		return nil, s.discard(msg.JobID)

	case "roots.list":
		return map[string]any{"roots": s.roots.List(), "defaultRoot": s.roots.Default()}, nil

	case "roots.add":
		if err := s.roots.Add(msg.Path); err != nil {
			return nil, err
		}
		return map[string]any{"roots": s.roots.List()}, nil

	case "roots.remove":
		if err := s.roots.Remove(msg.Path); err != nil {
			return nil, err
		}
		return map[string]any{"roots": s.roots.List()}, nil

	case "update.status":
		return s.updateStatus(), nil
	case "update.check":
		return s.checkUpdatesNow(), nil
	case "update.rollback":
		if s.upd == nil {
			return nil, errors.New("updates are not available")
		}
		if err := s.upd.Rollback(); err != nil {
			return nil, err
		}
		return s.updateStatus(), nil

	case "tools.status":
		tools := s.cfg.Tools()
		return map[string]any{"ready": tools.Ready(), "tools": tools}, nil

	default:
		return nil, fmt.Errorf("unknown message type %q", msg.Type)
	}
}

// resume restarts an unfinished job from the journal. The extension supplies
// fresh cookies, because none were ever written to disk. The folder is checked
// again: an approval withdrawn since the last session must stick.
func (s *session) resume(msg message) (any, error) {
	rec, ok := s.unfinished(msg.JobID)
	if !ok {
		return nil, errors.New("no unfinished job with that id")
	}
	dir, err := s.roots.Resolve(rec.Dir)
	if err != nil {
		return nil, err
	}
	req := rec.Request
	req.Cookies = msg.Cookies
	req.SavePath = dir
	job, err := s.mgr.Restore(rec, dir, req)
	if err != nil {
		return nil, err
	}
	return map[string]any{"jobId": job.ID}, nil
}

// retry starts a finished job again as a new one. Like a new download, it
// gets fresh cookies from the extension and its folder is checked again. The
// old entry is dropped so the list shows the attempt once.
func (s *session) retry(msg message) (any, error) {
	old, ok := s.mgr.Get(msg.JobID)
	if !ok {
		return nil, errors.New("no such job")
	}
	if st := old.State(); !st.Terminal() {
		return nil, fmt.Errorf("job is %s; only finished jobs can be retried", st)
	}
	req := old.Request()
	dir, err := s.roots.Resolve(req.SavePath)
	if err != nil {
		return nil, err
	}
	req.SavePath = dir
	req.Cookies = msg.Cookies
	job, err := s.mgr.Enqueue(req)
	if err != nil {
		return nil, err
	}
	_ = s.mgr.Remove(msg.JobID)
	return map[string]any{"jobId": job.ID}, nil
}

// discard abandons an unfinished job and deletes its partial files: the
// chunked engine's parts and yt-dlp's .part/.ytdl files and intermediates.
func (s *session) discard(id string) error {
	rec, ok := s.unfinished(id)
	if !ok {
		return errors.New("no unfinished job with that id")
	}
	if job, active := s.mgr.Get(id); active && job.State() != downloader.StateInterrupted {
		return errors.New("job is running; cancel it instead")
	}
	for _, p := range downloader.PartialFiles(rec) {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			log.Printf("discard %s: %v", id, err)
		}
	}
	if _, active := s.mgr.Get(id); active {
		return s.mgr.Remove(id)
	}
	s.journal.Forget(id)
	return nil
}

// cleanupInterrupted discards interrupted jobs untouched for longer than age.
func (s *session) cleanupInterrupted(age time.Duration) int {
	cutoff := time.Now().Add(-age).UnixMilli()
	n := 0
	for _, rec := range s.journal.Unfinished() {
		stamp := rec.UpdatedAt
		if stamp == 0 {
			stamp = rec.CreatedAt
		}
		if stamp >= cutoff {
			continue
		}
		if job, ok := s.mgr.Get(rec.ID); ok && job.State() != downloader.StateInterrupted {
			continue
		}
		if err := s.discard(rec.ID); err == nil {
			n++
			log.Printf("removed interrupted job %s and its partial files (idle since %s)",
				rec.ID, time.UnixMilli(stamp).Format(time.RFC3339))
		}
	}
	return n
}

func (s *session) unfinished(id string) (downloader.JobRecord, bool) {
	for _, r := range s.journal.Unfinished() {
		if r.ID == id {
			return r, true
		}
	}
	return downloader.JobRecord{}, false
}
