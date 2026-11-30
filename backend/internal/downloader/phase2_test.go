package downloader

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"
)

func TestIsSignedURL(t *testing.T) {
	for _, tc := range []struct {
		url  string
		want bool
	}{
		{"https://scontent.cdninstagram.com/v/t51/x.mp4?_nc_ht=a&oh=00_AbC&oe=66A1B2C3", true},
		{"https://video.fbcdn.net/v/t42/x.mp4?efg=1&oe=66A1B2C3&_nc_cat=1", true},
		{"https://bucket.s3.amazonaws.com/x.mp4?X-Amz-Expires=600&X-Amz-Signature=ab", true},
		{"https://cdn.example/x.mp4?Expires=1700000000&Signature=abc&Key-Pair-Id=K", true},
		{"https://cdn.example/x.mp4?token=abc", true},
		{"https://cdn.example/x.mp4", false},
		{"https://cdn.example/x.mp4?quality=hd&e=1", false}, // "e" alone is too weak
		{"https://cdn.example/x.mp4?st=1", false},
		{"::not a url", false},
	} {
		if got := IsSignedURL(tc.url); got != tc.want {
			t.Errorf("IsSignedURL(%s) = %v, want %v", tc.url, got, tc.want)
		}
	}
}

func TestFailureCode(t *testing.T) {
	signed := "https://video.fbcdn.net/x.mp4?oe=66A1B2C3&oh=1"
	plain := "https://cdn.example/x.mp4"
	for _, tc := range []struct {
		url  string
		err  error
		want string
	}{
		{signed, &StatusError{Code: 403, Status: "403 Forbidden"}, CodeLinkExpired},
		{signed, &StatusError{Code: 410, Status: "410 Gone"}, CodeLinkExpired},
		{signed, &StatusError{Code: 401, Status: "401 Unauthorized"}, CodeLinkExpired},
		{signed, errors.New("chunk 2 failed after 4 retries: server replied 403 Forbidden"), ""},
		{signed, errors.New("ERROR: [generic] Unable to download webpage: HTTP Error 403: Forbidden"), CodeLinkExpired},
		{signed, &StatusError{Code: 404, Status: "404 Not Found"}, ""},
		{signed, &StatusError{Code: 500, Status: "500"}, ""},
		{plain, &StatusError{Code: 403, Status: "403 Forbidden"}, ""},
	} {
		if got := failureCode(tc.url, tc.err); got != tc.want {
			t.Errorf("failureCode(%s, %v) = %q, want %q", tc.url, tc.err, got, tc.want)
		}
	}
	wrapped := errors.Join(errors.New("x"), &StatusError{Code: 403, Status: "403"})
	if failureCode(signed, wrapped) != CodeLinkExpired {
		t.Error("a wrapped status error must still be found")
	}
}

// An expired signed link fails once - no retries - with a code the UI can
// translate.
func TestExpiredSignedLinkIsReported(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()

	snap := runJob(t, testConfig(t), Request{URL: srv.URL + "/v/clip.mp4?oe=66A1B2C3&oh=00_abc"})
	if snap.State != StateFailed || snap.ErrorCode != CodeLinkExpired {
		t.Fatalf("state %s code %q (%s)", snap.State, snap.ErrorCode, snap.Error)
	}
	if hits > 2 { // HEAD + the 1-byte GET fallback
		t.Errorf("an expired link was requested %d times", hits)
	}
}

func TestFilenameForSiteRootAndCommonTypes(t *testing.T) {
	resp := func(ct string) *http.Response {
		return &http.Response{Header: http.Header{"Content-Type": {ct}}}
	}
	for _, tc := range []struct{ url, mime, want string }{
		{"https://example.com/", "text/html", "example.com.html"},
		{"https://example.com", "text/html; charset=utf-8", "example.com.html"},
		{"https://example.com/photo", "image/jpeg", "photo.jpg"},
		{"https://example.com/a/b/", "text/html", "b.html"},
		{"https://example.com/clip.mp4", "video/mp4", "clip.mp4"},
		{"https://example.com/x", "", "x.bin"},
	} {
		if got := filenameFrom(resp(tc.mime), tc.url, tc.mime); got != tc.want {
			t.Errorf("filenameFrom(%s, %s) = %q, want %q", tc.url, tc.mime, got, tc.want)
		}
	}
}

func TestPartialFilesFindsBothEnginesLeftovers(t *testing.T) {
	dir := t.TempDir()
	other := t.TempDir()
	touch := func(p string) string {
		t.Helper()
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	video := filepath.Join(dir, "Clip [abc].f137.mp4")
	audio := filepath.Join(dir, "Clip [abc].f140.m4a")
	final := filepath.Join(dir, "Clip [abc].mp4")
	outside := filepath.Join(other, "elsewhere.f137.mp4")

	want := []string{
		touch(filepath.Join(dir, ".qd-parts", "job1.part00")),
		touch(filepath.Join(dir, ".qd-parts", "job1.part01")),
		touch(video + ".part"),
		touch(video + ".ytdl"),
		touch(video + ".part-Frag12"),
		touch(audio), // a finished intermediate is still partial data
		touch(filepath.Join(dir, "Clip [abc].temp.mp4")),
	}
	touch(final)                                          // a real output: never listed
	touch(filepath.Join(dir, ".qd-parts", "job2.part00")) // another job's parts
	touch(outside + ".part")                              // outside the job's folder
	touch(filepath.Join(dir, "Unrelated.f137.mp4"))       // not this job's

	got := PartialFiles(JobRecord{
		ID: "job1", Dir: dir,
		Outputs: []string{video, audio, filepath.Join(dir, "Clip [abc].temp.mp4"), final, outside},
	})
	sort.Strings(got)
	sort.Strings(want)
	if len(got) != len(want) {
		t.Fatalf("got %d files:\n%v\nwant:\n%v", len(got), got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v\nwant %v", got, want)
		}
	}
}

func TestAdoptKeepsHistoryAndInterruptsUnfinished(t *testing.T) {
	cfg := testConfig(t)
	journal := &memJournal{}
	mgr := NewManager(cfg, nil)
	mgr.SetJournal(journal)

	now := time.Now().UnixMilli()
	recs := []JobRecord{
		{ID: "old", State: StateCompleted, Request: Request{URL: "https://a/1.mp4"}, CreatedAt: now - 3000},
		{ID: "done", State: StateCompleted, Request: Request{URL: "https://a/2.mp4"}, CreatedAt: now - 2000, FinalPath: `C:\x\2.mp4`},
		{ID: "fail", State: StateFailed, Request: Request{URL: "https://a/3.mp4"}, CreatedAt: now - 1500, ErrorCode: CodeLinkExpired},
		{ID: "chunked", State: StateDownloading, Request: Request{URL: "https://a/4.mp4"}, CreatedAt: now - 1000,
			Size: 64 << 20, Downloaded: 10 << 20, Resumable: true},
		{ID: "small", State: StateDownloading, Request: Request{URL: "https://a/5.mp4"}, CreatedAt: now - 900, Size: 1000, Downloaded: 10},
		{ID: "never", State: StateQueued, Request: Request{URL: "https://a/6.mp4"}, CreatedAt: now - 800},
		{ID: "stream", State: StateInterrupted, Request: Request{URL: "https://y/watch?v=1", Kind: "site"}, CreatedAt: now - 700},
	}
	for _, r := range recs {
		journal.Save(r)
	}
	mgr.Adopt(recs, 2)

	byID := map[string]JobSnapshot{}
	for _, s := range mgr.Snapshot() {
		byID[s.ID] = s
	}
	if _, kept := byID["old"]; kept {
		t.Error("history beyond the limit was kept")
	}
	if _, inJournal := journal.recs["old"]; inJournal {
		t.Error("trimmed history stays in the journal")
	}
	if byID["done"].State != StateCompleted || byID["done"].Path != `C:\x\2.mp4` {
		t.Errorf("finished job not restored: %+v", byID["done"])
	}
	if byID["fail"].ErrorCode != CodeLinkExpired {
		t.Error("error code lost across sessions")
	}
	for id, mode := range map[string]string{
		"chunked": ResumeContinue, "small": ResumeRestart, "never": ResumeRestart, "stream": ResumeTry,
	} {
		s := byID[id]
		if s.State != StateInterrupted || s.ResumeMode != mode {
			t.Errorf("%s: state %s mode %q, want interrupted/%s", id, s.State, s.ResumeMode, mode)
		}
		if journal.get(id).State != StateInterrupted {
			t.Errorf("%s: journal not updated to interrupted", id)
		}
	}
	if byID["chunked"].Downloaded != 10<<20 || byID["chunked"].Progress < 15 {
		t.Errorf("saved progress not shown: %+v", byID["chunked"])
	}

	// An adopted interrupted job can be resumed under its id; a finished one
	// cannot be "restored" over.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := mgr.Restore(journal.get("done"), cfg.DownloadDir, Request{URL: "https://a/2.mp4"}); err == nil {
		t.Error("restored over a finished job")
	}
	job, err := mgr.Restore(journal.get("never"), cfg.DownloadDir, Request{URL: "http://127.0.0.1:1/6.mp4"})
	if err != nil || job.ID != "never" || job.State() != StateQueued {
		t.Fatalf("restore of an adopted job: %v %+v", err, job)
	}
	count := 0
	for _, s := range mgr.Snapshot() {
		if s.ID == "never" {
			count++
		}
	}
	if count != 1 {
		t.Errorf("resumed job listed %d times", count)
	}
	_ = ctx
}

func TestRemoveRefusesRunningJobs(t *testing.T) {
	mgr := NewManager(testConfig(t), nil)
	mgr.Adopt([]JobRecord{{ID: "a", State: StateFailed, Request: Request{URL: "https://x/y.mp4"}}}, 10)
	if err := mgr.Remove("a"); err != nil {
		t.Fatal(err)
	}
	if _, ok := mgr.Get("a"); ok {
		t.Fatal("still listed")
	}
	job, _ := mgr.Enqueue(Request{URL: "https://x/z.mp4"}) // queued, not running
	if err := mgr.Remove(job.ID); err == nil {
		t.Fatal("removed a queued job")
	}
}
