package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/quick-download/backend/internal/downloader"
	"github.com/quick-download/backend/internal/journal"
	"github.com/quick-download/backend/internal/saveroots"
)

// "qd-host --uninstall-cleanup" runs from the uninstaller before it deletes
// the program folder (which is also our data folder). It
//
//  1. stops every program running from this installation: other qd-host
//     processes, and yt-dlp, ffmpeg and Deno started from its tools folder;
//  2. deletes the partial files of the unfinished jobs in the journal: the
//     chunked engine's parts and yt-dlp's .part/.ytdl/fragment files and
//     per-format intermediates (downloader.PartialFiles, the same list
//     "Delete" uses), then the ".qd-parts" folder of each folder the journal
//     names, and of the default folder (recordings in progress).
//
// It only ever touches folders that are approved (roots.json) and named by the
// journal, never a whole download folder, never a completed file, and it
// follows no junction or symlink. Everything else the uninstaller removes
// itself. A JSON report goes to stdout.

type cleanupReport struct {
	Base           string   `json:"base"`
	Stopped        int      `json:"stopped"`
	PartialFiles   int      `json:"partialFiles"`
	PartsFolders   int      `json:"partsFolders"`
	SkippedFolders []string `json:"skippedFolders,omitempty"` // not approved, or missing
	Errors         []string `json:"errors,omitempty"`
}

func uninstallCleanup() int {
	exe, err := os.Executable()
	if err == nil {
		exe, err = filepath.EvalSymlinks(exe)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "uninstall-cleanup:", err)
		return 1
	}
	base, ok := installBase(exe)
	if !ok {
		fmt.Fprintln(os.Stderr, "uninstall-cleanup: not an installed copy (<app>\\bin\\qd-host.exe with <app>\\VERSION); nothing done")
		return 3
	}
	rep := cleanupInstall(base, func() int { return stopProcessesUnder(base, 10*time.Second) })
	b, _ := json.Marshal(rep)
	fmt.Println(string(b))
	return 0
}

// installBase returns <app> for <app>\bin\qd-host.exe when <app>\VERSION exists.
func installBase(exe string) (string, bool) {
	bin := filepath.Dir(exe)
	if !strings.EqualFold(filepath.Base(bin), "bin") {
		return "", false
	}
	base := filepath.Dir(bin)
	if st, err := os.Stat(filepath.Join(base, "VERSION")); err != nil || st.IsDir() {
		return "", false
	}
	return base, true
}

// cleanupInstall does steps 1 and 2 for the installation in base.
func cleanupInstall(base string, stop func() int) cleanupReport {
	rep := cleanupReport{Base: base, Stopped: stop()}
	fail := func(format string, a ...any) { rep.Errors = append(rep.Errors, fmt.Sprintf(format, a...)) }

	roots, err := saveroots.Load(filepath.Join(base, "roots.json"), defaultRoot())
	if err != nil {
		fail("approved folders: %v", err)
		return rep
	}
	jpath := filepath.Join(base, "jobs.jsonl")
	if _, err := os.Stat(jpath); err != nil {
		return rep // never used: nothing was downloaded
	}
	jr, err := journal.Open(jpath)
	if err != nil {
		fail("journal: %v", err)
		return rep
	}
	defer jr.Close()

	folders := map[string]string{} // lower-case -> as written
	addFolder := func(dir string) {
		if dir != "" {
			folders[strings.ToLower(filepath.Clean(dir))] = filepath.Clean(dir)
		}
	}
	for _, rec := range jr.All() {
		addFolder(rec.Dir)
	}
	addFolder(roots.Default())

	approved := func(dir string) bool {
		if !roots.Contains(dir) {
			rep.SkippedFolders = append(rep.SkippedFolders, dir)
			return false
		}
		return true
	}

	for _, rec := range jr.Unfinished() {
		if rec.Dir == "" || !isPlainDir(rec.Dir) || !approved(rec.Dir) {
			continue
		}
		for _, p := range downloader.PartialFiles(rec) {
			if !insideDir(p, rec.Dir) {
				continue
			}
			if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
				fail("%s: %v", p, err)
			} else if err == nil {
				rep.PartialFiles++
			}
		}
	}

	for _, dir := range folders {
		parts := filepath.Join(dir, ".qd-parts")
		if !isPlainDir(parts) || !approved(dir) {
			continue
		}
		if err := os.RemoveAll(parts); err != nil {
			fail("%s: %v", parts, err)
		} else {
			rep.PartsFolders++
		}
	}
	return rep
}

// isPlainDir: an existing directory that is not a junction or symlink, so
// nothing is ever deleted through a link to somewhere else.
func isPlainDir(p string) bool {
	st, err := os.Lstat(p)
	return err == nil && st.IsDir() && st.Mode()&os.ModeSymlink == 0 && st.Mode()&os.ModeIrregular == 0
}

// insideDir: p is a file directly in dir, or directly in dir\.qd-parts.
func insideDir(p, dir string) bool {
	rel, err := filepath.Rel(dir, p)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		return false
	}
	if i := strings.IndexAny(rel, `\/`); i >= 0 {
		return strings.EqualFold(rel[:i], ".qd-parts") && !strings.ContainsAny(rel[i+1:], `\/`)
	}
	return true
}
