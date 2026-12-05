package downloader

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/quick-download/backend/internal/cookiefile"
)

// memJournal keeps the latest record per job, like the file journal does.
type memJournal struct {
	mu   sync.Mutex
	recs map[string]JobRecord
}

func (j *memJournal) Save(r JobRecord) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.recs == nil {
		j.recs = map[string]JobRecord{}
	}
	j.recs[r.ID] = r
}

func (j *memJournal) Forget(id string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	delete(j.recs, id)
}

func (j *memJournal) get(id string) JobRecord {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.recs[id]
}

// switchableServer serves whatever body is current, with Range support and
// an ETag derived from the body, optionally trickling bytes slowly so a test
// can interrupt a transfer midway. served counts body bytes sent by requests
// that began in the current generation, so handlers still draining from an
// interrupted run are not counted against the resumed one.
type switchableServer struct {
	mu     sync.Mutex
	body   []byte
	slow   atomic.Bool
	gen    atomic.Int64
	served atomic.Int64
}

func (s *switchableServer) set(body []byte) {
	s.mu.Lock()
	s.body = body
	s.mu.Unlock()
}

func (s *switchableServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	body := s.body
	s.mu.Unlock()

	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("ETag", fmt.Sprintf(`"%d-%x"`, len(body), body[:8]))
	if r.Method == http.MethodHead {
		w.Header().Set("Content-Length", fmt.Sprint(len(body)))
		return
	}
	var start, end int64
	if _, err := fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-%d", &start, &end); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if end >= int64(len(body)) {
		end = int64(len(body)) - 1
	}
	w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(body)))
	w.Header().Set("Content-Length", fmt.Sprint(end-start+1))
	w.WriteHeader(http.StatusPartialContent)

	gen := s.gen.Load()
	chunk := body[start : end+1]
	for len(chunk) > 0 {
		n := len(chunk)
		if s.slow.Load() && n > 512 {
			n = 512
		}
		if _, err := w.Write(chunk[:n]); err != nil {
			return
		}
		if gen == s.gen.Load() {
			s.served.Add(int64(n))
		}
		chunk = chunk[n:]
		if s.slow.Load() {
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
}

// interruptMidway starts a download against a slow server, shuts the manager
// down once some bytes have arrived, and returns the journal record.
func interruptMidway(t *testing.T, srv *switchableServer, url string) (JobRecord, string) {
	t.Helper()
	cfg := testConfig(t)
	journal := &memJournal{}
	mgr := NewManager(cfg, nil)
	mgr.SetJournal(journal)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go mgr.Run(ctx)

	srv.slow.Store(true)
	job, err := mgr.Enqueue(Request{URL: url})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for job.Downloaded() < 8<<10 {
		if time.Now().After(deadline) {
			t.Fatalf("download never started, state %s", job.State())
		}
		time.Sleep(10 * time.Millisecond)
	}

	mgr.Shutdown()
	cancel()
	deadline = time.Now().Add(10 * time.Second)
	for journal.get(job.ID).State != StateInterrupted {
		if time.Now().After(deadline) {
			t.Fatalf("job not recorded as interrupted: %+v", journal.get(job.ID))
		}
		time.Sleep(10 * time.Millisecond)
	}
	// The next session is a new process: the old one has let go of its files.
	if !mgr.Settled(10 * time.Second) {
		t.Fatal("the interrupted manager never settled")
	}
	return journal.get(job.ID), cfg.DownloadDir
}

// resume restores rec in a brand-new manager (a new host process) and waits.
func resume(t *testing.T, rec JobRecord, dir string) JobSnapshot {
	t.Helper()
	cfg := testConfig(t)
	cfg.DownloadDir = dir
	mgr := NewManager(cfg, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	go mgr.Run(ctx)
	job, err := mgr.Restore(rec, dir, rec.Request)
	if err != nil {
		t.Fatal(err)
	}
	if job.ID != rec.ID {
		t.Fatalf("restored under a new id %s, want %s", job.ID, rec.ID)
	}
	return waitTerminal(t, job, 25*time.Second)
}

func TestShutdownKeepsPartsAndRestoreResumes(t *testing.T) {
	body := randomBody(96 << 10)
	srv := &switchableServer{}
	srv.set(body)
	ts := httptest.NewServer(srv)
	defer ts.Close()

	rec, dir := interruptMidway(t, srv, ts.URL+"/movie.mp4")

	parts, _ := filepath.Glob(filepath.Join(dir, ".qd-parts", rec.ID+".part*"))
	if len(parts) == 0 {
		t.Fatal("interrupting deleted the partial data")
	}
	if rec.Size != int64(len(body)) || rec.ETag == "" {
		t.Fatalf("journal lacks the file identity: size %d etag %q", rec.Size, rec.ETag)
	}

	srv.slow.Store(false)
	srv.gen.Add(1)
	srv.served.Store(0)
	snap := resume(t, rec, dir)
	if snap.State != StateCompleted {
		t.Fatalf("resume ended %s: %s", snap.State, snap.Error)
	}
	got, err := os.ReadFile(snap.Path)
	if err != nil || !bytes.Equal(got, body) {
		t.Fatalf("resumed file differs from the source (err %v)", err)
	}
	if again := srv.served.Load(); again >= int64(len(body)) {
		t.Fatalf("resume re-downloaded everything (%d bytes)", again)
	}
	if filepath.Base(snap.Path) != "movie.mp4" {
		t.Fatalf("resume wrote %s instead of movie.mp4", filepath.Base(snap.Path))
	}
}

// Parts cut from an old version of a file must never be spliced onto a new one.
func TestRestoreDiscardsPartsWhenFileChanged(t *testing.T) {
	srv := &switchableServer{}
	srv.set(randomBody(96 << 10))
	ts := httptest.NewServer(srv)
	defer ts.Close()

	rec, dir := interruptMidway(t, srv, ts.URL+"/movie.mp4")

	changed := bytes.Repeat([]byte("new version "), 9000)
	srv.set(changed)
	srv.slow.Store(false)
	snap := resume(t, rec, dir)
	if snap.State != StateCompleted {
		t.Fatalf("resume ended %s: %s", snap.State, snap.Error)
	}
	got, _ := os.ReadFile(snap.Path)
	if !bytes.Equal(got, changed) {
		t.Fatal("stale parts were spliced into the new file")
	}
}

func TestUserCancelStillDeletesParts(t *testing.T) {
	srv := &switchableServer{}
	srv.set(randomBody(96 << 10))
	srv.slow.Store(true)
	ts := httptest.NewServer(srv)
	defer ts.Close()

	cfg := testConfig(t)
	mgr := NewManager(cfg, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go mgr.Run(ctx)
	job, _ := mgr.Enqueue(Request{URL: ts.URL + "/movie.mp4"})
	for job.Downloaded() < 8<<10 {
		time.Sleep(10 * time.Millisecond)
	}
	mgr.Cancel(job.ID)
	if snap := waitTerminal(t, job, 10*time.Second); snap.State != StateCanceled {
		t.Fatalf("state %s, want canceled", snap.State)
	}
	// Cancel marks the job at once; the parts go when every chunk goroutine
	// has closed its file, which takes longer on a busy machine.
	pattern := filepath.Join(cfg.DownloadDir, ".qd-parts", job.ID+".part*")
	deadline := time.Now().Add(10 * time.Second)
	for {
		parts, _ := filepath.Glob(pattern)
		if len(parts) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("a user cancel left %d part files", len(parts))
		}
		time.Sleep(25 * time.Millisecond)
	}
}

const fakeYtDlpCookies = `package main

import (
	"fmt"
	"os"
	"strings"
	"time"
)

// Records what it was given, then succeeds, fails or hangs on request.
func main() {
	args := os.Args[1:]
	cookiePath := ""
	for i, a := range args {
		if a == "--cookies" && i+1 < len(args) {
			cookiePath = args[i+1]
		}
	}
	data, _ := os.ReadFile(cookiePath)
	report := "ARGS:" + strings.Join(args, "\x1f") + "\nPATH:" + cookiePath + "\nCOOKIES:" + string(data)
	_ = os.WriteFile(os.Getenv("FAKE_REPORT"), []byte(report), 0o644)

	switch os.Getenv("FAKE_MODE") {
	case "fail":
		fmt.Fprintln(os.Stderr, "ERROR: login required")
		os.Exit(1)
	case "hang":
		time.Sleep(60 * time.Second)
	}
	dest := os.Getenv("FAKE_DEST")
	fmt.Println("[download] Destination: " + dest)
	_ = os.WriteFile(dest, []byte("video"), 0o644)
}
`

// The session cookie must reach yt-dlp only through a private file - never the
// command line - and that file must be gone however the job ends.
func TestYtDlpCookieFileLifecycle(t *testing.T) {
	dir := fakeYtDlp(t, fakeYtDlpCookies)
	t.Setenv("QD_YTDLP", filepath.Join(dir, exeName("yt-dlp")))
	t.Setenv("QD_FFMPEG", filepath.Join(dir, exeName("ffmpeg")))

	for _, mode := range []string{"ok", "fail", "hang"} {
		t.Run(mode, func(t *testing.T) {
			cfg := testConfig(t)
			cfg.PrivateDir = filepath.Join(t.TempDir(), "private")
			report := filepath.Join(t.TempDir(), "report.txt")
			t.Setenv("FAKE_MODE", mode)
			t.Setenv("FAKE_REPORT", report)
			t.Setenv("FAKE_DEST", filepath.Join(cfg.DownloadDir, "Reel [abc].mp4"))

			mgr := NewManager(cfg, nil)
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			go mgr.Run(ctx)

			job, err := mgr.Enqueue(Request{
				URL:  "https://www.instagram.com/reel/abc/",
				Kind: "site",
				Cookies: []cookiefile.Cookie{
					{Domain: ".instagram.com", Path: "/", Secure: true, Name: "sessionid", Value: "TOPSECRET"},
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			if mode == "hang" {
				deadline := time.Now().Add(20 * time.Second)
				for {
					if _, err := os.Stat(report); err == nil {
						break
					}
					if time.Now().After(deadline) {
						t.Fatal("fake yt-dlp never started")
					}
					time.Sleep(20 * time.Millisecond)
				}
				mgr.Cancel(job.ID)
			}
			snap := waitTerminal(t, job, 30*time.Second)
			want := map[string]State{"ok": StateCompleted, "fail": StateFailed, "hang": StateCanceled}[mode]
			if snap.State != want {
				t.Fatalf("state %s, want %s (%s)", snap.State, want, snap.Error)
			}

			raw, err := os.ReadFile(report)
			if err != nil {
				t.Fatal(err)
			}
			got := string(raw)
			if !strings.Contains(got, "\tsessionid\tTOPSECRET\n") {
				t.Fatalf("yt-dlp did not receive the cookie file:\n%s", got)
			}
			args := got[:strings.Index(got, "\nPATH:")]
			if strings.Contains(args, "TOPSECRET") || strings.Contains(args, "legacy=HEADER") || strings.Contains(args, "--add-header") {
				t.Fatalf("a cookie leaked onto the command line: %s", args)
			}

			path := strings.TrimSpace(got[strings.Index(got, "PATH:")+5 : strings.Index(got, "\nCOOKIES:")])
			deadline := time.Now().Add(5 * time.Second)
			for {
				if _, err := os.Stat(path); os.IsNotExist(err) {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("cookie file %s survived a %q run", path, mode)
				}
				time.Sleep(20 * time.Millisecond)
			}
		})
	}
}
