package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/quick-download/backend/internal/downloader"
	"github.com/quick-download/backend/internal/saveroots"
)

func touch(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

// The uninstall cleanup deletes only unfinished jobs' partial files and our
// own .qd-parts folders, only in approved folders the journal names, and
// never through a junction. Downloads, other files and other folders stay.
func TestUninstallCleanupDeletesOnlyOurPartialFiles(t *testing.T) {
	base := t.TempDir()
	touch(t, filepath.Join(base, "VERSION"))
	root := filepath.Join(t.TempDir(), "Downloads")      // approved
	other := filepath.Join(t.TempDir(), "NotApproved")   // a job folder whose approval was withdrawn
	elsewhere := filepath.Join(t.TempDir(), "Elsewhere") // a junction inside root points here
	t.Setenv("QD_DEFAULT_ROOT", root)

	r, err := saveroots.Load(filepath.Join(base, "roots.json"), root)
	if err != nil {
		t.Fatal(err)
	}
	_ = r

	// Unfinished chunked job: parts in root\.qd-parts.
	partA := filepath.Join(root, ".qd-parts", "j1.part0")
	partB := filepath.Join(root, ".qd-parts", "j1.part1")
	// A recording that was in progress.
	recPiece := filepath.Join(root, ".qd-parts", "rec-r1", "track0.bin")
	// Unfinished yt-dlp job: .part/.ytdl/fragments/format intermediates.
	clip := filepath.Join(root, "Clip [abc].mp4")
	ytPart, ytYtdl := clip+".part", clip+".ytdl"
	frag := clip + ".part-Frag3"
	fmtFile := filepath.Join(root, "Clip [abc].f137.mp4")
	// Finished downloads and the user's own files.
	done := filepath.Join(root, "Finished.mp4")
	usersPart := filepath.Join(root, "someone else's.part")
	usersFile := filepath.Join(root, "notes.txt")
	// A job in a folder that is no longer approved.
	otherPart := filepath.Join(other, ".qd-parts", "j3.part0")
	// A job whose folder is a junction to somewhere else.
	link := filepath.Join(root, "Linked")
	victim := filepath.Join(elsewhere, ".qd-parts", "j4.part0")

	for _, f := range []string{partA, partB, recPiece, ytPart, ytYtdl, frag, fmtFile, done, usersPart, usersFile, otherPart, victim} {
		touch(t, f)
	}
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, elsewhere).CombinedOutput(); err != nil {
		t.Fatalf("mklink: %v %s", err, out)
	}

	seed(t, base,
		downloader.JobRecord{ID: "j1", State: downloader.StateInterrupted, Dir: root, CreatedAt: 1},
		downloader.JobRecord{ID: "j2", State: downloader.StateInterrupted, Dir: root, Engine: "yt-dlp",
			Outputs: []string{clip, fmtFile}, CreatedAt: 2},
		downloader.JobRecord{ID: "j3", State: downloader.StateInterrupted, Dir: other, CreatedAt: 3},
		downloader.JobRecord{ID: "j4", State: downloader.StateInterrupted, Dir: link, CreatedAt: 4},
		downloader.JobRecord{ID: "j5", State: downloader.StateCompleted, Dir: root, FinalPath: done, CreatedAt: 5},
	)

	rep := cleanupInstall(base, func() int { return 0 })
	if len(rep.Errors) > 0 {
		t.Fatalf("errors: %v", rep.Errors)
	}
	for _, gone := range []string{partA, partB, recPiece, filepath.Join(root, ".qd-parts"), ytPart, ytYtdl, frag, fmtFile} {
		if exists(gone) {
			t.Errorf("not removed: %s", gone)
		}
	}
	for _, kept := range []string{done, usersPart, usersFile, root, otherPart, victim, link} {
		if !exists(kept) {
			t.Errorf("removed but must stay: %s", kept)
		}
	}
	if rep.PartialFiles != 6 || rep.PartsFolders != 1 {
		t.Errorf("report %+v", rep)
	}
}

// Only processes started from this installation are stopped.
func TestStopProcessesUnderOnlyStopsThisInstallation(t *testing.T) {
	sys := filepath.Join(os.Getenv("SystemRoot"), "System32", "PING.EXE")
	src, err := os.ReadFile(sys)
	if err != nil {
		t.Skip(err)
	}
	base := t.TempDir()
	inside := filepath.Join(base, "tools", "x", "ping.exe")
	outside := filepath.Join(t.TempDir(), "ping.exe")
	// Where the uninstaller runs from (base\unins000.exe): it must survive.
	uninstaller := filepath.Join(base, "unins000.exe")
	for _, p := range []string{inside, outside, uninstaller} {
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, src, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	in := exec.Command(inside, "-n", "60", "127.0.0.1")
	out := exec.Command(outside, "-n", "60", "127.0.0.1")
	unins := exec.Command(uninstaller, "-n", "60", "127.0.0.1")
	for _, c := range []*exec.Cmd{in, out, unins} {
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
	}
	defer out.Process.Kill()
	defer unins.Process.Kill()
	done := make(chan struct{})
	go func() { _ = in.Wait(); close(done) }()

	if n := stopProcessesUnder(base, 10*time.Second); n != 1 {
		t.Errorf("stopped %d processes, want 1", n)
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the process inside the installation is still running")
	}
	if out.ProcessState != nil {
		t.Fatal("a process outside the installation was stopped")
	}
	exitedOutside := make(chan struct{})
	go func() { _ = out.Wait(); close(exitedOutside) }()
	exitedUninstaller := make(chan struct{})
	go func() { _ = unins.Wait(); close(exitedUninstaller) }()
	select {
	case <-exitedOutside:
		t.Fatal("a process outside the installation was stopped")
	case <-exitedUninstaller:
		t.Fatal("the uninstaller (outside bin and tools) was stopped")
	case <-time.After(500 * time.Millisecond):
	}
}

func TestInstallBaseNeedsTheInstalledLayout(t *testing.T) {
	base := t.TempDir()
	exe := filepath.Join(base, "bin", "qd-host.exe")
	if _, ok := installBase(exe); ok {
		t.Fatal("accepted a folder without VERSION")
	}
	touch(t, filepath.Join(base, "VERSION"))
	if got, ok := installBase(exe); !ok || got != base {
		t.Fatalf("got %q %v", got, ok)
	}
	if _, ok := installBase(filepath.Join(base, "qd-host.exe")); ok {
		t.Fatal("accepted an exe outside bin")
	}
}
