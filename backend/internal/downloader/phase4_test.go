package downloader

import (
	"context"
	"testing"
)

func TestIsExtractorError(t *testing.T) {
	for msg, want := range map[string]bool{
		"ERROR: [instagram] C0dE: Unable to extract shared data; please report this issue on https://github.com/yt-dlp/yt-dlp/issues": true,
		"ERROR: [youtube] x: nsig extraction failed: Some formats may be missing":                                                     true,
		"ERROR: [generic] Unsupported URL: https://example.com/x":                                                                     true,
		"ERROR: [youtube] x: Sign in to confirm you're not a bot":                                                                     false,
		"ERROR: unable to download video data: HTTP Error 403: Forbidden":                                                             false,
		"ERROR: [generic] x: This video is DRM protected":                                                                             false,
		"server replied 404 Not Found":                                                                                                false,
	} {
		if got := IsExtractorError(msg); got != want {
			t.Errorf("IsExtractorError(%q) = %v", msg, got)
		}
	}
}

func TestUpdateAndRetryOnce(t *testing.T) {
	mgr := NewManager(testConfig(t), nil)
	calls := 0
	mgr.SetYtDlpRefresher(func(ctx context.Context, idle func() bool) bool {
		calls++
		if !idle() {
			t.Error("idle() should be true with no other yt-dlp job")
		}
		return true
	})
	job := &Job{ID: "a", engine: EngineYtDlp, kind: KindSite, state: StateFailed,
		errMsg: "ERROR: [tiktok] 1: Unable to extract universal data for rehydration"}
	mgr.jobs[job.ID] = job

	if !mgr.retryAfterYtDlpUpdate(context.Background(), job) {
		t.Fatal("no retry after a yt-dlp update")
	}
	if job.state != StateQueued || job.errMsg != "" {
		t.Fatalf("job not reset: %s %q", job.state, job.errMsg)
	}
	job.state, job.errMsg = StateFailed, "ERROR: [tiktok] 1: Unable to extract universal data"
	if mgr.retryAfterYtDlpUpdate(context.Background(), job) {
		t.Fatal("retried twice")
	}
	if calls != 1 {
		t.Fatalf("refresher called %d times", calls)
	}

	other := &Job{ID: "b", engine: EngineYtDlp, state: StateFailed, errMsg: "HTTP Error 403: Forbidden"}
	mgr.jobs[other.ID] = other
	if mgr.retryAfterYtDlpUpdate(context.Background(), other) || calls != 1 {
		t.Fatal("a non-extractor error triggered an update")
	}
	drm := &Job{ID: "c", engine: EngineYtDlp, state: StateFailed, errCode: CodeDRM, errMsg: "Unable to extract; DRM protected"}
	if mgr.retryAfterYtDlpUpdate(context.Background(), drm) || calls != 1 {
		t.Fatal("a DRM failure triggered an update")
	}
}

func TestNoRetryWhenYtDlpIsAlreadyLatest(t *testing.T) {
	mgr := NewManager(testConfig(t), nil)
	mgr.SetYtDlpRefresher(func(context.Context, func() bool) bool { return false })
	job := &Job{ID: "a", engine: EngineYtDlp, state: StateFailed, errMsg: "Unable to extract data"}
	mgr.jobs[job.ID] = job
	if mgr.retryAfterYtDlpUpdate(context.Background(), job) {
		t.Fatal("retried without a newer yt-dlp")
	}
	if job.state != StateFailed || job.errMsg == "" {
		t.Fatal("the failure must stand")
	}
}
