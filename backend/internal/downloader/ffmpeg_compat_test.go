package downloader

// Compatibility checks for the ffmpeg build that ships (release/ffmpeg-minimal.sh):
// every way Quick Download and yt-dlp use ffmpeg, run as real jobs.
//
//	QD_FFMPEG=<ffmpeg under test>  QD_FFMPEG_FIXTURES=<full ffmpeg that renders the inputs>
//	QD_YTDLP=<yt-dlp.exe>          go test ./internal/downloader -run Compat -v
//
// Skipped unless QD_FFMPEG_FIXTURES is set. Each output is decoded end to end by
// the fixture ffmpeg, so a file that merely has the right headers fails.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type compatEnv struct {
	ffmpeg, fixtures, ytdlp string
}

func compat(t *testing.T, needYtDlp bool) compatEnv {
	t.Helper()
	e := compatEnv{ffmpeg: os.Getenv("QD_FFMPEG"), fixtures: os.Getenv("QD_FFMPEG_FIXTURES"), ytdlp: os.Getenv("QD_YTDLP")}
	if e.fixtures == "" || e.ffmpeg == "" {
		t.Skip("set QD_FFMPEG (build under test) and QD_FFMPEG_FIXTURES (full build) to run")
	}
	if needYtDlp && e.ytdlp == "" {
		t.Skip("set QD_YTDLP")
	}
	return e
}

// render runs the fixture ffmpeg in dir.
func (e compatEnv) render(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command(e.fixtures, append([]string{"-hide_banner", "-loglevel", "error", "-y"}, args...)...)
	cmd.Dir = dir
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("fixture: %v\n%s", err, b)
	}
}

// decodes checks the whole file decodes without an error and has the streams.
func (e compatEnv) decodes(t *testing.T, path string, want ...string) {
	t.Helper()
	info := probeStreams(t, e.fixtures, path)
	for _, w := range want {
		if !strings.Contains(info, w) {
			t.Fatalf("%s lacks %q:\n%s", filepath.Base(path), w, info)
		}
	}
	out, err := exec.Command(e.fixtures, "-hide_banner", "-v", "error", "-i", path, "-f", "null", "-").CombinedOutput()
	if err != nil || len(strings.TrimSpace(string(out))) > 0 {
		t.Fatalf("%s does not decode cleanly: %v\n%s", filepath.Base(path), err, out)
	}
}

func dirServer(t *testing.T, dir string) *httptest.Server {
	srv := httptest.NewServer(http.FileServer(http.Dir(dir)))
	t.Cleanup(srv.Close)
	return srv
}

func (e compatEnv) run(t *testing.T, req Request) JobSnapshot {
	t.Helper()
	t.Setenv("QD_FFMPEG", e.ffmpeg)
	if e.ytdlp != "" {
		t.Setenv("QD_YTDLP", e.ytdlp)
	}
	snap := runJob(t, testConfig(t), req)
	if snap.State != StateCompleted {
		t.Fatalf("state %s: %s", snap.State, snap.Error)
	}
	return snap
}

const (
	srcVideo = "testsrc2=duration=3:size=320x180:rate=25"
	srcAudio = "sine=frequency=440:duration=3:sample_rate=48000"
)

// Instagram/Facebook "V+A": H.264 MP4 video and AAC audio joined into MP4.
func TestCompatPairH264AAC(t *testing.T) {
	e := compat(t, false)
	d := t.TempDir()
	e.render(t, d, "-f", "lavfi", "-i", srcVideo, "-c:v", "libopenh264", "-an", "v.mp4")
	e.render(t, d, "-f", "lavfi", "-i", srcAudio, "-c:a", "aac", "-vn", "a.m4a")
	srv := dirServer(t, d)
	snap := e.run(t, Request{URL: srv.URL + "/v.mp4", AudioURL: srv.URL + "/a.m4a", Kind: "pair", Filename: "pair.mp4"})
	if filepath.Ext(snap.Path) != ".mp4" {
		t.Fatalf("output %s", snap.Path)
	}
	e.decodes(t, snap.Path, "Video: h264", "Audio: aac")
}

// VP9 + Opus (WebM tracks) fit in MP4.
func TestCompatPairVP9OpusIntoMP4(t *testing.T) {
	e := compat(t, false)
	d := t.TempDir()
	e.render(t, d, "-f", "lavfi", "-i", srcVideo, "-c:v", "libvpx-vp9", "-b:v", "200k", "-an", "v.webm")
	e.render(t, d, "-f", "lavfi", "-i", srcAudio, "-c:a", "libopus", "-vn", "a.webm")
	srv := dirServer(t, d)
	snap := e.run(t, Request{URL: srv.URL + "/v.webm", AudioURL: srv.URL + "/a.webm", Kind: "pair", Filename: "pair.mp4"})
	if filepath.Ext(snap.Path) != ".mp4" {
		t.Fatalf("output %s", snap.Path)
	}
	e.decodes(t, snap.Path, "Video: vp9", "Audio: opus")
}

// AV1 (YouTube's most common format) + Opus into MP4.
func TestCompatPairAV1OpusIntoMP4(t *testing.T) {
	e := compat(t, false)
	d := t.TempDir()
	e.render(t, d, "-f", "lavfi", "-i", srcVideo, "-c:v", "libaom-av1", "-cpu-used", "8", "-b:v", "200k", "-an", "v.webm")
	e.render(t, d, "-f", "lavfi", "-i", srcAudio, "-c:a", "libopus", "-vn", "a.webm")
	srv := dirServer(t, d)
	snap := e.run(t, Request{URL: srv.URL + "/v.webm", AudioURL: srv.URL + "/a.webm", Kind: "pair", Filename: "pair.mp4"})
	if filepath.Ext(snap.Path) != ".mp4" {
		t.Fatalf("output %s", snap.Path)
	}
	e.decodes(t, snap.Path, "Video: av1", "Audio: opus")
}

// VP8 + Vorbis cannot go in MP4: the MKV fallback must work with this build too.
func TestCompatPairFallsBackToMKV(t *testing.T) {
	e := compat(t, false)
	d := t.TempDir()
	e.render(t, d, "-f", "lavfi", "-i", srcVideo, "-c:v", "libvpx", "-b:v", "200k", "-an", "v.webm")
	e.render(t, d, "-f", "lavfi", "-i", srcAudio, "-c:a", "libvorbis", "-vn", "a.webm")
	srv := dirServer(t, d)
	snap := e.run(t, Request{URL: srv.URL + "/v.webm", AudioURL: srv.URL + "/a.webm", Kind: "pair", Filename: "pair.mp4"})
	if filepath.Ext(snap.Path) != ".mkv" {
		t.Fatalf("want .mkv, got %s", snap.Path)
	}
	e.decodes(t, snap.Path, "Video: vp8", "Audio: vorbis")
}

// The player recorder: MediaRecorder output, one file per track, joined.
func TestCompatRecorder(t *testing.T) {
	e := compat(t, false)
	t.Setenv("QD_FFMPEG", e.ffmpeg)
	cases := []struct {
		name      string
		v, a      []string
		mimes     []string
		want      []string
		videoFile string
		audioFile string
	}{
		{"webm vp8+opus",
			[]string{"-c:v", "libvpx", "-b:v", "200k", "-an", "-f", "webm"},
			[]string{"-c:a", "libopus", "-vn", "-f", "webm"},
			[]string{`video/webm; codecs="vp8"`, `audio/webm; codecs="opus"`},
			[]string{"Video: vp8", "Audio: opus"}, "v.webm", "a.webm"},
		{"webm vp9+opus",
			[]string{"-c:v", "libvpx-vp9", "-b:v", "200k", "-an", "-f", "webm"},
			[]string{"-c:a", "libopus", "-vn", "-f", "webm"},
			[]string{`video/webm; codecs="vp9"`, `audio/webm; codecs="opus"`},
			[]string{"Video: vp9", "Audio: opus"}, "v.webm", "a.webm"},
		{"fragmented mp4 h264+aac",
			[]string{"-c:v", "libopenh264", "-an", "-movflags", "frag_keyframe+empty_moov+default_base_moof", "-f", "mp4"},
			[]string{"-c:a", "aac", "-vn", "-movflags", "frag_keyframe+empty_moov+default_base_moof", "-f", "mp4"},
			[]string{`video/mp4; codecs="avc1.42E01E"`, `audio/mp4; codecs="mp4a.40.2"`},
			[]string{"Video: h264", "Audio: aac"}, "v.mp4", "a.mp4"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := t.TempDir()
			e.render(t, d, append(append([]string{"-f", "lavfi", "-i", srcVideo}, c.v...), c.videoFile)...)
			e.render(t, d, append(append([]string{"-f", "lavfi", "-i", srcAudio}, c.a...), c.audioFile)...)
			video, _ := os.ReadFile(filepath.Join(d, c.videoFile))
			audio, _ := os.ReadFile(filepath.Join(d, c.audioFile))

			cfg := testConfig(t)
			mgr := NewManager(cfg, nil)
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			go mgr.Run(ctx)
			id, err := mgr.BeginRecording("https://video.example/watch/1", "Rec", "", c.mimes)
			if err != nil {
				t.Fatal(err)
			}
			if err := mgr.AppendRecording(id, 0, 0, video); err != nil {
				t.Fatal(err)
			}
			if err := mgr.AppendRecording(id, 1, 0, audio); err != nil {
				t.Fatal(err)
			}
			job, err := mgr.FinishRecording(id)
			if err != nil {
				t.Fatal(err)
			}
			snap := waitTerminal(t, job, 50*time.Second)
			if snap.State != StateCompleted {
				t.Fatalf("state %s: %s", snap.State, snap.Error)
			}
			e.decodes(t, snap.Path, c.want...)
		})
	}
}

// HLS (MPEG-TS segments, H.264/AAC), plain and AES-128, through yt-dlp: the
// TS -> MP4 fixup needs this ffmpeg's mpegts demuxer, mp4 muxer and the
// aac_adtstoasc filter.
func TestCompatHLS(t *testing.T) {
	e := compat(t, true)
	for _, encrypted := range []bool{false, true} {
		name := map[bool]string{false: "plain", true: "aes-128"}[encrypted]
		t.Run(name, func(t *testing.T) {
			d := t.TempDir()
			args := []string{"-f", "lavfi", "-i", srcVideo, "-f", "lavfi", "-i", srcAudio,
				"-c:v", "libopenh264", "-g", "25", "-c:a", "aac", "-f", "hls", "-hls_time", "1", "-hls_playlist_type", "vod"}
			if encrypted {
				key := []byte("0123456789abcdef")
				if err := os.WriteFile(filepath.Join(d, "k.key"), key, 0o644); err != nil {
					t.Fatal(err)
				}
				// key URI, key file, IV
				info := "k.key\n" + filepath.Join(d, "k.key") + "\n00000000000000000000000000000001\n"
				if err := os.WriteFile(filepath.Join(d, "k.info"), []byte(info), 0o644); err != nil {
					t.Fatal(err)
				}
				args = append(args, "-hls_key_info_file", "k.info")
			}
			e.render(t, d, append(args, "index.m3u8")...)
			srv := dirServer(t, d)
			snap := e.run(t, Request{URL: srv.URL + "/index.m3u8", Kind: "hls", Title: "hls " + name})
			e.decodes(t, snap.Path, "Video: h264", "Audio: aac")
		})
	}
}

// DASH with separate video and audio: yt-dlp merges them with this ffmpeg
// ("bv*+ba/b", MP4), and "Audio only (MP3)" converts the best audio with
// libmp3lame (AAC and Opus sources).
func TestCompatDASHMergeAndMP3(t *testing.T) {
	e := compat(t, true)
	manifests := []struct {
		name, vcodec, acodec, vwant, awant string
		extra                              []string
	}{
		{"h264+aac", "libopenh264", "aac", "Video: h264", "aac", nil},
		{"vp9+opus", "libvpx-vp9", "libopus", "Video: vp9", "opus", []string{"-dash_segment_type", "webm", "-b:v", "200k"}},
		{"av1+opus", "libaom-av1", "libopus", "Video: av1", "opus", []string{"-dash_segment_type", "webm", "-cpu-used", "8", "-b:v", "200k"}},
	}
	for _, m := range manifests {
		t.Run(m.name, func(t *testing.T) {
			d := t.TempDir()
			args := []string{"-f", "lavfi", "-i", srcVideo, "-f", "lavfi", "-i", srcAudio,
				"-map", "0:v", "-map", "1:a", "-c:v", m.vcodec, "-g", "25", "-c:a", m.acodec}
			args = append(args, m.extra...)
			args = append(args, "-f", "dash", "-seg_duration", "1", "-use_template", "1", "-use_timeline", "0", "manifest.mpd")
			e.render(t, d, args...)
			srv := dirServer(t, d)

			merged := e.run(t, Request{URL: srv.URL + "/manifest.mpd", Kind: "dash", Title: "dash " + m.name})
			if filepath.Ext(merged.Path) != ".mp4" {
				t.Fatalf("merged into %s", merged.Path)
			}
			e.decodes(t, merged.Path, m.vwant, "Audio: "+m.awant)

			mp3 := e.run(t, Request{URL: srv.URL + "/manifest.mpd", Kind: "dash", Title: "mp3 " + m.name, Quality: QualityAudio})
			if filepath.Ext(mp3.Path) != ".mp3" {
				t.Fatalf("audio-only saved as %s", mp3.Path)
			}
			e.decodes(t, mp3.Path, "Audio: mp3")
			if strings.Contains(probeStreams(t, e.fixtures, mp3.Path), "Video:") {
				t.Fatal("the MP3 has a video stream")
			}
		})
	}
}

// ffmpeg reading HLS itself, as yt-dlp's ffmpeg downloader does for live
// streams: "ffmpeg -i <m3u8 over http> -c copy -bsf:a aac_adtstoasc -f mp4".
func TestCompatFfmpegReadsHLS(t *testing.T) {
	e := compat(t, false)
	d := t.TempDir()
	e.render(t, d, "-f", "lavfi", "-i", srcVideo, "-f", "lavfi", "-i", srcAudio,
		"-c:v", "libopenh264", "-g", "25", "-c:a", "aac", "-f", "hls", "-hls_time", "1", "-hls_playlist_type", "vod", "index.m3u8")
	srv := dirServer(t, d)
	out := filepath.Join(t.TempDir(), "live.mp4")
	cmd := exec.Command(e.ffmpeg, "-hide_banner", "-loglevel", "error", "-y", "-i", srv.URL+"/index.m3u8",
		"-c", "copy", "-bsf:a", "aac_adtstoasc", "-f", "mp4", out)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, b)
	}
	e.decodes(t, out, "Video: h264", "Audio: aac")
}
