package config

import (
	"os"
	"path/filepath"
	"testing"
)

// The installer puts yt-dlp (onedir) and ffmpeg (shared DLLs) in folders of
// their own under <app>\tools; both must be found there.
func TestToolsFoundInInstallerLayout(t *testing.T) {
	t.Setenv("QD_YTDLP", "")
	t.Setenv("QD_FFMPEG", "")
	tools := filepath.Join(t.TempDir(), "tools")
	for _, p := range []string{filepath.Join(tools, "yt-dlp", exeName("yt-dlp")), filepath.Join(tools, "ffmpeg", exeName("ffmpeg"))} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cfg := &Config{ToolsDir: tools}
	got := cfg.Tools()
	if !got.YtDlp.Found || got.YtDlp.Path != filepath.Join(tools, "yt-dlp", exeName("yt-dlp")) {
		t.Errorf("yt-dlp: %+v", got.YtDlp)
	}
	if !got.Ffmpeg.Found || got.Ffmpeg.Path != filepath.Join(tools, "ffmpeg", exeName("ffmpeg")) {
		t.Errorf("ffmpeg: %+v", got.Ffmpeg)
	}
}

func TestEnvOverrideWins(t *testing.T) {
	p := filepath.Join(t.TempDir(), exeName("my-yt-dlp"))
	if err := os.WriteFile(p, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("QD_YTDLP", p)
	if got := (&Config{ToolsDir: t.TempDir()}).Tools().YtDlp; got.Path != p {
		t.Errorf("got %+v", got)
	}
}
