package downloader

import (
	"bytes"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// holdPart opens one of the job's part files the way an antivirus scan or a
// preview would: Windows then refuses to delete it until it is closed.
func holdPart(t *testing.T, dir, id string) *os.File {
	t.Helper()
	parts, _ := filepath.Glob(filepath.Join(dir, ".qd-parts", id+".part*"))
	if len(parts) == 0 {
		t.Fatal("no part files to hold")
	}
	f, err := os.Open(parts[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(parts[0]); err == nil {
		f.Close()
		t.Skip("this file system deletes open files")
	}
	return f
}

func shortStaleRetries(t *testing.T, tries int, wait time.Duration) {
	t.Helper()
	oldTries, oldWait := staleRemoveTries, staleRemoveWait
	staleRemoveTries, staleRemoveWait = tries, wait
	t.Cleanup(func() { staleRemoveTries, staleRemoveWait = oldTries, oldWait })
}

// A stale part that stays locked: the job fails clearly, nothing is spliced.
func TestLockedStalePartFailsInsteadOfSplicing(t *testing.T) {
	srv := &switchableServer{}
	srv.set(randomBody(96 << 10))
	ts := httptest.NewServer(srv)
	defer ts.Close()
	rec, dir := interruptMidway(t, srv, ts.URL+"/movie.mp4")

	f := holdPart(t, dir, rec.ID)
	defer f.Close()
	shortStaleRetries(t, 3, 10*time.Millisecond)

	srv.set(bytes.Repeat([]byte("new version "), 9000))
	srv.slow.Store(false)
	snap := resume(t, rec, dir)
	if snap.State != StateFailed {
		t.Fatalf("state %s, want failed", snap.State)
	}
	if !strings.Contains(snap.Error, "partial data of the old version") {
		t.Fatalf("error %q does not explain the locked partial data", snap.Error)
	}
	if snap.Path != "" {
		if _, err := os.Stat(snap.Path); err == nil {
			t.Fatalf("a file was written despite stale parts: %s", snap.Path)
		}
	}
}

// A part locked only for a moment (a scan): the retry gets through and the
// new version downloads cleanly.
func TestBrieflyLockedStalePartIsRetried(t *testing.T) {
	srv := &switchableServer{}
	srv.set(randomBody(96 << 10))
	ts := httptest.NewServer(srv)
	defer ts.Close()
	rec, dir := interruptMidway(t, srv, ts.URL+"/movie.mp4")

	f := holdPart(t, dir, rec.ID)
	time.AfterFunc(300*time.Millisecond, func() { f.Close() })
	shortStaleRetries(t, 40, 50*time.Millisecond)

	changed := bytes.Repeat([]byte("new version "), 9000)
	srv.set(changed)
	srv.slow.Store(false)
	snap := resume(t, rec, dir)
	if snap.State != StateCompleted {
		t.Fatalf("resume ended %s: %s", snap.State, snap.Error)
	}
	if got, _ := os.ReadFile(snap.Path); !bytes.Equal(got, changed) {
		t.Fatal("stale parts were spliced into the new file")
	}
}
