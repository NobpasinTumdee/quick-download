package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/quick-download/backend/internal/config"
	"github.com/quick-download/backend/internal/downloader"
	"github.com/quick-download/backend/internal/journal"
	"github.com/quick-download/backend/internal/nativemsg"
	"github.com/quick-download/backend/internal/saveroots"
)

// client drives a host instance the way the extension does, over the same
// framing, through in-memory pipes.
type client struct {
	t     *testing.T
	in    *io.PipeWriter
	w     *nativemsg.Writer
	exit  chan int
	seq   atomic.Int64
	mu    sync.Mutex
	reply map[string]chan map[string]any
	snaps chan []downloader.JobSnapshot
	evts  chan map[string]any
	raw   [][]byte // every frame the host sent, for leak checks
}

func startHost(t *testing.T) *client {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	c := &client{
		t: t, in: inW, w: nativemsg.NewWriter(inW), exit: make(chan int, 1),
		reply: map[string]chan map[string]any{},
		snaps: make(chan []downloader.JobSnapshot, 1024),
		evts:  make(chan map[string]any, 16),
	}
	go func() {
		code := run(inR, outW, []string{"chrome-extension://test/"})
		outW.Close()
		c.exit <- code
	}()
	go func() {
		r := nativemsg.NewReader(outR)
		for {
			raw, err := r.ReadRaw()
			if err != nil {
				return
			}
			c.mu.Lock()
			c.raw = append(c.raw, append([]byte(nil), raw...))
			c.mu.Unlock()
			var m map[string]any
			_ = json.Unmarshal(raw, &m)
			switch m["type"] {
			case "result":
				c.mu.Lock()
				ch := c.reply[fmt.Sprint(m["id"])]
				c.mu.Unlock()
				if ch != nil {
					ch <- m
				}
			case "event":
				if m["event"] == "snapshot" {
					var e struct {
						Data struct {
							Jobs []downloader.JobSnapshot `json:"jobs"`
						} `json:"data"`
					}
					_ = json.Unmarshal(raw, &e)
					c.snaps <- e.Data.Jobs
				} else {
					c.evts <- m
				}
			}
		}
	}()
	return c
}

func (c *client) call(typ string, fields map[string]any) map[string]any {
	c.t.Helper()
	id := fmt.Sprint(c.seq.Add(1))
	msg := map[string]any{"v": protocolVersion, "id": id, "type": typ}
	for k, v := range fields {
		msg[k] = v
	}
	ch := make(chan map[string]any, 1)
	c.mu.Lock()
	c.reply[id] = ch
	c.mu.Unlock()
	if err := c.w.Write(msg); err != nil {
		c.t.Fatalf("send %s: %v", typ, err)
	}
	select {
	case r := <-ch:
		return r
	case <-time.After(15 * time.Second):
		c.t.Fatalf("no reply to %s", typ)
		return nil
	}
}

func (c *client) mustOK(typ string, fields map[string]any) map[string]any {
	c.t.Helper()
	r := c.call(typ, fields)
	if r["ok"] != true {
		c.t.Fatalf("%s failed: %v", typ, r["error"])
	}
	data, _ := r["data"].(map[string]any)
	return data
}

// waitJob waits for a snapshot in which the job satisfies cond.
func (c *client) waitJob(id string, cond func(downloader.JobSnapshot) bool) downloader.JobSnapshot {
	c.t.Helper()
	deadline := time.After(20 * time.Second)
	for {
		select {
		case jobs := <-c.snaps:
			for _, j := range jobs {
				if j.ID == id && cond(j) {
					return j
				}
			}
		case <-deadline:
			c.t.Fatalf("job %s never reached the expected state", id)
		}
	}
}

// closePort is what the browser does when the extension disconnects or the
// browser exits: the host sees EOF.
func (c *client) closePort() int {
	c.t.Helper()
	c.in.Close()
	select {
	case code := <-c.exit:
		return code
	case <-time.After(20 * time.Second):
		c.t.Fatal("host did not exit after the port closed")
		return -1
	}
}

type slowServer struct {
	body []byte
	slow atomic.Bool
}

func (s *slowServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("ETag", `"v1"`)
	if r.Method == http.MethodHead {
		w.Header().Set("Content-Length", fmt.Sprint(len(s.body)))
		return
	}
	var start, end int
	fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-%d", &start, &end)
	if end >= len(s.body) || end == 0 {
		end = len(s.body) - 1
	}
	w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(s.body)))
	w.Header().Set("Content-Length", fmt.Sprint(end-start+1))
	w.WriteHeader(http.StatusPartialContent)
	chunk := s.body[start : end+1]
	for len(chunk) > 0 {
		n := min(len(chunk), 1024)
		if _, err := w.Write(chunk[:n]); err != nil {
			return
		}
		chunk = chunk[n:]
		if s.slow.Load() {
			w.(http.Flusher).Flush()
			time.Sleep(15 * time.Millisecond)
		}
	}
}

func setup(t *testing.T) (home, root string) {
	home, root = t.TempDir(), filepath.Join(t.TempDir(), "QuickDownload")
	t.Setenv("QD_HOME", home)
	t.Setenv("QD_DEFAULT_ROOT", root)
	t.Setenv("QD_CHUNKS", "4")
	return home, root
}

func TestHostDownloadInterruptAndResume(t *testing.T) {
	home, root := setup(t)
	body := make([]byte, 4<<20) // large enough to be chunked (resumable)
	rand.New(rand.NewSource(1)).Read(body)
	srv := &slowServer{body: body}
	ts := httptest.NewServer(srv)
	defer ts.Close()

	c := startHost(t)
	hello := c.mustOK("hello", nil)
	if hello["defaultRoot"] != root {
		t.Fatalf("default root %v, want %s", hello["defaultRoot"], root)
	}

	// A folder that was never approved is refused before anything is written.
	outside := filepath.Join(t.TempDir(), "elsewhere")
	r := c.call("enqueue", map[string]any{"request": map[string]any{"url": ts.URL + "/a.mp4", "savePath": outside}})
	if r["ok"] == true || !strings.Contains(fmt.Sprint(r["error"]), "approved") {
		t.Fatalf("unapproved folder accepted: %v", r)
	}
	if _, err := os.Stat(outside); !os.IsNotExist(err) {
		t.Fatal("the refused folder was created anyway")
	}

	// Start a slow download, then close the port midway like a browser exit.
	srv.slow.Store(true)
	id := fmt.Sprint(c.mustOK("enqueue", map[string]any{"request": map[string]any{"url": ts.URL + "/clip.mp4"}})["jobId"])
	c.waitJob(id, func(j downloader.JobSnapshot) bool { return j.Downloaded > 16<<10 })
	if code := c.closePort(); code != 0 {
		t.Fatalf("exit code %d", code)
	}

	// The journal says interrupted; the partial data is still there.
	jr, err := journal.Open(filepath.Join(home, "jobs.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	unfinished := jr.Unfinished()
	jr.Close()
	if len(unfinished) != 1 || unfinished[0].ID != id || unfinished[0].State != downloader.StateInterrupted {
		t.Fatalf("journal after exit: %+v", unfinished)
	}
	if parts, _ := filepath.Glob(filepath.Join(root, ".qd-parts", id+".part*")); len(parts) == 0 {
		t.Fatal("partial data was deleted on exit")
	}

	// Next session: the job is offered for resume and finishes byte-exact.
	srv.slow.Store(false)
	c = startHost(t)
	hello = c.mustOK("hello", nil)
	list, _ := hello["unfinished"].([]any)
	if len(list) != 1 {
		t.Fatalf("hello did not offer the unfinished job: %v", hello["unfinished"])
	}
	c.mustOK("resume", map[string]any{"jobId": id})
	done := c.waitJob(id, func(j downloader.JobSnapshot) bool { return j.State == downloader.StateCompleted })
	got, err := os.ReadFile(done.Path)
	if err != nil || !bytes.Equal(got, body) {
		t.Fatalf("resumed file is not the source (err %v)", err)
	}
	// The host reports the resolved folder; %TEMP% may be an 8.3 short name.
	if realRoot, _ := filepath.EvalSymlinks(root); !strings.EqualFold(filepath.Dir(done.Path), realRoot) {
		t.Fatalf("saved to %s, outside the approved root %s", done.Path, realRoot)
	}
	c.closePort()
}

func TestHostRejectsWrongProtocolAndUnknownTypes(t *testing.T) {
	setup(t)
	c := startHost(t)
	if r := c.call("nope", nil); r["ok"] == true {
		t.Fatal("unknown type accepted")
	}
	id := fmt.Sprint(c.seq.Add(1))
	ch := make(chan map[string]any, 1)
	c.mu.Lock()
	c.reply[id] = ch
	c.mu.Unlock()
	_ = c.w.Write(map[string]any{"v": 99, "id": id, "type": "hello"})
	if r := <-ch; r["ok"] == true || !strings.Contains(fmt.Sprint(r["error"]), "protocol") {
		t.Fatalf("protocol 99 accepted: %v", r)
	}
	c.closePort()
}

func TestSecondHostIsRefusedWhileFirstRuns(t *testing.T) {
	setup(t)
	first := startHost(t)
	first.mustOK("hello", nil)

	second := startHost(t)
	select {
	case e := <-second.evts:
		if e["event"] != "fatal" {
			t.Fatalf("unexpected event %v", e)
		}
	case <-time.After(lockWait + 10*time.Second):
		t.Fatal("second host neither refused nor reported")
	}
	if code := <-second.exit; code == 0 {
		t.Fatal("second host exited 0")
	}
	first.closePort()

	// After the first one exits, a new host starts normally.
	third := startHost(t)
	third.mustOK("hello", nil)
	third.closePort()
}

func TestIdleHostExitsByItself(t *testing.T) {
	_, root := setup(t)
	roots, _ := saveroots.Load(filepath.Join(t.TempDir(), "roots.json"), root)
	cfg := config.ForHost(t.TempDir(), root)
	var buf bytes.Buffer
	sess := &session{cfg: cfg, roots: roots, out: nativemsg.NewWriter(&buf), lastActivity: time.Now()}
	sess.mgr = downloader.NewManager(cfg, nil)

	stdin, keepOpen := io.Pipe()
	defer keepOpen.Close()
	start := time.Now()
	reason := serve(stdin, sess, 400*time.Millisecond)
	if !strings.HasPrefix(reason, "idle") || time.Since(start) > 3*time.Second {
		t.Fatalf("serve returned %q after %s", reason, time.Since(start))
	}
	if !strings.Contains(buf.String(), `"bye"`) {
		t.Fatal("no bye event before the idle exit")
	}
}

// seed writes journal records as an earlier session would have left them.
func seed(t *testing.T, home string, recs ...downloader.JobRecord) {
	t.Helper()
	jr, err := journal.Open(filepath.Join(home, "jobs.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range recs {
		jr.Save(r)
	}
	jr.Close()
}

func jobsOf(data map[string]any) map[string]map[string]any {
	out := map[string]map[string]any{}
	list, _ := data["jobs"].([]any)
	for _, j := range list {
		m := j.(map[string]any)
		out[fmt.Sprint(m["id"])] = m
	}
	return out
}

func TestHistoryDeleteAndAutoClean(t *testing.T) {
	home, root := setup(t)
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(name string) string {
		p := filepath.Join(root, name)
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	output := filepath.Join(root, "Reel [abc].f137.mp4")
	partial := write("Reel [abc].f137.mp4.part")
	ytdl := write("Reel [abc].f137.mp4.ytdl")
	stale := write("Old [xyz].mp4.part")
	finished := write("Done.mp4")

	now := time.Now()
	seed(t, home,
		downloader.JobRecord{ID: "done", State: downloader.StateCompleted, Dir: root, FinalPath: finished,
			Filename: "Done.mp4", Request: downloader.Request{URL: "https://cdn.example/Done.mp4", SavePath: root},
			CreatedAt: now.Add(-time.Hour).UnixMilli()},
		downloader.JobRecord{ID: "reel", State: downloader.StateDownloading, Dir: root, Engine: downloader.EngineYtDlp,
			Outputs: []string{output}, Request: downloader.Request{URL: "https://www.instagram.com/reel/abc/", Kind: "site"},
			CreatedAt: now.Add(-time.Hour).UnixMilli(), UpdatedAt: now.Add(-time.Hour).UnixMilli()},
		downloader.JobRecord{ID: "old", State: downloader.StateInterrupted, Dir: root, Engine: downloader.EngineYtDlp,
			Outputs: []string{filepath.Join(root, "Old [xyz].mp4")}, Request: downloader.Request{URL: "https://x/y.m3u8"},
			CreatedAt: now.Add(-10 * 24 * time.Hour).UnixMilli(), UpdatedAt: now.Add(-9 * 24 * time.Hour).UnixMilli()},
	)

	c := startHost(t)
	hello := c.mustOK("hello", map[string]any{"cleanupDays": 7})
	if hello["cleaned"] != float64(1) {
		t.Fatalf("cleaned = %v, want 1", hello["cleaned"])
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatal("auto-clean left the old job's partial file")
	}
	jobs := jobsOf(c.mustOK("list", nil))
	if jobs["done"]["state"] != "completed" {
		t.Fatalf("finished job missing from the next session: %v", jobs["done"])
	}
	if jobs["reel"]["state"] != "interrupted" || jobs["reel"]["resumeMode"] != "try" {
		t.Fatalf("unfinished job not offered honestly: %v", jobs["reel"])
	}
	if _, ok := jobs["old"]; ok {
		t.Fatal("auto-cleaned job still listed")
	}

	// Delete removes yt-dlp's partial files and never the finished download.
	c.mustOK("discard", map[string]any{"jobId": "reel"})
	for _, p := range []string{partial, ytdl} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s survived Delete", filepath.Base(p))
		}
	}
	if _, err := os.Stat(finished); err != nil {
		t.Fatal("Delete touched a finished file")
	}
	if _, ok := jobsOf(c.mustOK("list", nil))["reel"]; ok {
		t.Fatal("deleted job still listed")
	}

	// The finished job can still be revealed and cleared.
	c.mustOK("clear", nil)
	if len(jobsOf(c.mustOK("list", nil))) != 0 {
		t.Fatal("clear left finished jobs")
	}
	c.closePort()
}

func TestRetryUsesFreshCookiesAndChecksTheFolder(t *testing.T) {
	home, root := setup(t)
	var gotCookie atomic.Value
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotCookie.Store(r.Header.Get("Cookie"))
		w.Header().Set("Content-Length", "5")
		_, _ = w.Write([]byte("hello"))
	}))
	defer ts.Close()

	outside := t.TempDir()
	seed(t, home,
		downloader.JobRecord{ID: "f1", State: downloader.StateFailed, Dir: root,
			Request: downloader.Request{URL: ts.URL + "/a.txt", SavePath: root}, CreatedAt: 1},
		downloader.JobRecord{ID: "f2", State: downloader.StateFailed, Dir: outside,
			Request: downloader.Request{URL: ts.URL + "/b.txt", SavePath: outside}, CreatedAt: 2},
	)
	host, _ := url.Parse(ts.URL)
	c := startHost(t)
	data := c.mustOK("retry", map[string]any{"jobId": "f1", "cookies": []map[string]any{
		{"domain": host.Hostname(), "hostOnly": true, "path": "/", "name": "sid", "value": "fresh"},
	}})
	id := fmt.Sprint(data["jobId"])
	c.waitJob(id, func(j downloader.JobSnapshot) bool { return j.State == downloader.StateCompleted })
	if gotCookie.Load() != "sid=fresh" {
		t.Fatalf("retry sent cookie %q", gotCookie.Load())
	}
	if _, still := jobsOf(c.mustOK("list", nil))["f1"]; still {
		t.Fatal("the failed attempt is still listed next to the retry")
	}
	// A folder that is no longer approved stays refused on retry.
	if r := c.call("retry", map[string]any{"jobId": "f2"}); r["ok"] == true {
		t.Fatal("retry wrote outside the approved folders")
	}
	c.closePort()
}

// hello reports the update state, and a development build never updates itself.
func TestHostReportsUpdateStatus(t *testing.T) {
	setup(t)
	c := startHost(t)
	hello := c.mustOK("hello", map[string]any{"autoUpdate": false})
	st, ok := hello["update"].(map[string]any)
	if !ok {
		t.Fatalf("hello has no update status: %v", hello)
	}
	if st["installed"] != false || st["auto"] != false {
		t.Fatalf("a test build must not count as installed, and autoUpdate=false must stick: %v", st)
	}
	if hello["installedExtension"] != "" {
		t.Fatalf("installedExtension %v", hello["installedExtension"])
	}
	if got := c.mustOK("update.status", nil); got["available"] != true {
		t.Fatalf("update.status %v", got)
	}
	if r := c.call("update.rollback", nil); r["ok"] == true {
		t.Fatal("rollback on a development build must fail")
	}
	if code := c.closePort(); code != 0 {
		t.Fatalf("exit code %d", code)
	}
}

func TestSelfTestPrintsVersion(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "qd-host.exe")
	build := exec.Command("go", "build", "-ldflags", "-X main.version=9.8.7", "-o", exe, ".")
	build.Env = append(os.Environ(), "GOOS=windows", "GOARCH=amd64")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	out, err := exec.Command(exe, "--self-test").Output()
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(out)) != `{"host":"qd-host","version":"9.8.7"}` {
		t.Fatalf("self-test printed %q", out)
	}
}
