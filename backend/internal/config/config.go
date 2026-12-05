// Package config holds every tunable of the host in one place.
package config

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
)

const (
	// Version goes into the fallback User-Agent. qd-host reports its own
	// build version (main.version) in hello.
	Version = "2.2.0"
)

// Config is the resolved runtime configuration of the host.
type Config struct {
	DownloadDir       string // the default approved folder
	TempDir           string // where .part files live while downloading
	LogDir            string // host.log
	PrivateDir        string // short-lived secrets (cookies.txt); "" = LogDirprivate
	ToolsDir          string // updated tools (yt-dlp, JS runtime); searched first
	MaxChunks         int    // upper bound of parallel connections per file
	MinChunkSize      int64  // do not split below this size
	MaxConcurrentJobs int    // how many files download at the same time
	MaxRetries        int    // per-chunk retry attempts
	UserAgent         string // fallback UA when the extension does not send one
}

// ForHost builds the configuration of the Native Messaging host. It creates
// nothing in the download folder: the host writes only into folders the user
// approved, and keeps its own state under base.
func ForHost(base, downloadDir string) *Config {
	c := &Config{
		MaxChunks:         8,
		MinChunkSize:      1 << 20,
		MaxConcurrentJobs: 3,
		MaxRetries:        4,
		UserAgent:         "QuickDownload/" + Version,
		DownloadDir:       downloadDir,
		LogDir:            filepath.Join(base, "logs"),
		PrivateDir:        filepath.Join(base, "private"),
		ToolsDir:          filepath.Join(base, "tools"),
	}
	c.TempDir = filepath.Join(downloadDir, ".qd-parts")
	if v := os.Getenv("QD_CHUNKS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			c.MaxChunks = clamp(n, 1, 16)
		}
	}
	if v := os.Getenv("QD_JOBS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			c.MaxConcurrentJobs = clamp(n, 1, 10)
		}
	}
	_ = os.MkdirAll(c.LogDir, 0o755)
	_ = os.MkdirAll(c.PrivateDir, 0o700)
	return c
}

// CacheDir is where yt-dlp and the JavaScript runtime keep their caches:
// inside our own folder (tools\cache), never in %USERPROFILE%\.cache or
// %LOCALAPPDATA%\deno, so uninstalling removes them. Under tools\ because
// every uninstaller since 2.0 deletes {app}\tools. "" = no cache.
func (c *Config) CacheDir(tool string) string {
	if c.ToolsDir == "" {
		return ""
	}
	return filepath.Join(c.ToolsDir, "cache", tool)
}

// PrivateDirOrDefault is where cookie files are written.
func (c *Config) PrivateDirOrDefault() string {
	if c.PrivateDir != "" {
		return c.PrivateDir
	}
	return filepath.Join(c.LogDir, "private")
}

func clamp(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// ---------------------------------------------------------------------------
// External tools (yt-dlp / ffmpeg)
// ---------------------------------------------------------------------------

// Tool is one discovered external binary.
type Tool struct {
	Name  string `json:"name"`
	Path  string `json:"path"` // absolute path, empty when not found
	Found bool   `json:"found"`
}

// Tools reports where yt-dlp and ffmpeg live.
type Tools struct {
	YtDlp  Tool `json:"ytdlp"`
	Ffmpeg Tool `json:"ffmpeg"`
	// SearchedIn lists the directories probed, so the UI can tell the user
	// exactly where to drop the binaries.
	SearchedIn []string `json:"searchedIn"`
}

// Ready is true when streaming downloads are possible. ffmpeg is not optional
// in practice: HLS/DASH always needs muxing.
func (t Tools) Ready() bool { return t.YtDlp.Found && t.Ffmpeg.Found }

// exeName appends .exe on Windows.
func exeName(base string) string {
	if runtime.GOOS == "windows" {
		return base + ".exe"
	}
	return base
}

// toolSearchDirs is the lookup order:
//   - the installed tools (ToolsDir, and the installer's layout next to our
//     binary: <app>\bin\qd-host.exe with <app>\tools\yt-dlp\ and
//     <app>\tools\ffmpeg\), each tool in its own folder or flat;
//   - next to our own binary;
//   - the working directory (development: bin\, tools\).
//
// PATH is consulted last.
func (c *Config) toolSearchDirs() []string {
	var dirs []string
	toolsRoot := func(root string) {
		dirs = append(dirs, filepath.Join(root, "yt-dlp"), filepath.Join(root, "ffmpeg"), root)
	}
	if c.ToolsDir != "" {
		toolsRoot(c.ToolsDir)
	}
	if exe, err := os.Executable(); err == nil {
		if resolved, err := filepath.EvalSymlinks(exe); err == nil {
			exe = resolved
		}
		base := filepath.Dir(exe)
		toolsRoot(filepath.Join(filepath.Dir(base), "tools"))
		dirs = append(dirs, base)
		toolsRoot(filepath.Join(base, "tools"))
	}
	if wd, err := os.Getwd(); err == nil {
		dirs = append(dirs, wd, filepath.Join(wd, "bin"), filepath.Join(wd, "tools"))
	}
	return dirs
}

// findTool resolves one binary: explicit env override, then our own folders,
// then PATH. Resolution is deliberately done on every call so dropping
// yt-dlp.exe into bin/ takes effect without restarting the daemon.
func (c *Config) findTool(base, envVar string, dirs []string) Tool {
	t := Tool{Name: base}

	if custom := os.Getenv(envVar); custom != "" {
		if st, err := os.Stat(custom); err == nil && !st.IsDir() {
			t.Path, t.Found = custom, true
			return t
		}
	}

	name := exeName(base)
	for _, dir := range dirs {
		candidate := filepath.Join(dir, name)
		if st, err := os.Stat(candidate); err == nil && !st.IsDir() {
			if abs, err := filepath.Abs(candidate); err == nil {
				candidate = abs
			}
			t.Path, t.Found = candidate, true
			return t
		}
	}

	if p, err := exec.LookPath(name); err == nil {
		t.Path, t.Found = p, true
	}
	return t
}

// Tools discovers the external binaries used for streaming downloads.
func (c *Config) Tools() Tools {
	dirs := c.toolSearchDirs()
	return Tools{
		YtDlp:      c.findTool("yt-dlp", "QD_YTDLP", dirs),
		Ffmpeg:     c.findTool("ffmpeg", "QD_FFMPEG", dirs),
		SearchedIn: dirs,
	}
}
