package downloader

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// findFfmpeg returns an ffmpeg for tests: QD_FFMPEG, else the repo's bin\.
func findFfmpeg(t *testing.T) string {
	t.Helper()
	if p := os.Getenv("QD_FFMPEG"); p != "" {
		return p
	}
	p, _ := filepath.Abs(filepath.Join("..", "..", "..", "bin", "ffmpeg"+exeSuffix()))
	if _, err := os.Stat(p); err == nil {
		return p
	}
	if p, err := exec.LookPath("ffmpeg"); err == nil {
		return p
	}
	t.Skip("ffmpeg not found (set QD_FFMPEG)")
	return ""
}

// fixtureFfmpeg is the ffmpeg that makes test media: QD_FFMPEG_FIXTURES when
// set, so a build without encoders (the shipped minimal one) can be tested as
// QD_FFMPEG while a full build renders the inputs.
func fixtureFfmpeg(ffmpeg string) string {
	if p := os.Getenv("QD_FFMPEG_FIXTURES"); p != "" {
		return p
	}
	return ffmpeg
}

// makeTrack renders a one-second test track with ffmpeg.
func makeTrack(t *testing.T, ffmpeg, name string, args ...string) []byte {
	t.Helper()
	out := filepath.Join(t.TempDir(), name)
	cmd := exec.Command(fixtureFfmpeg(ffmpeg), append(append([]string{"-hide_banner", "-loglevel", "error", "-y"}, args...), out)...)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("this ffmpeg cannot make test media (%v): %s", err, b)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func trackServer(t *testing.T, files map[string][]byte) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		http.ServeContent(w, r, r.URL.Path, time.Time{}, strings.NewReader(string(data)))
	}))
}

func probeStreams(t *testing.T, ffmpeg, path string) string {
	t.Helper()
	out, _ := exec.Command(ffmpeg, "-hide_banner", "-i", path).CombinedOutput()
	return string(out)
}

func TestPairJobJoinsTracksIntoMP4(t *testing.T) {
	ffmpeg := findFfmpeg(t)
	t.Setenv("QD_FFMPEG", ffmpeg)
	video := makeTrack(t, ffmpeg, "v.mp4", "-f", "lavfi", "-i", "testsrc=duration=1:size=64x48:rate=10", "-c:v", "mpeg4", "-an")
	audio := makeTrack(t, ffmpeg, "a.m4a", "-f", "lavfi", "-i", "sine=frequency=440:duration=1", "-c:a", "aac", "-vn")
	srv := trackServer(t, map[string][]byte{"/v.mp4": video, "/a.m4a": audio})
	defer srv.Close()

	snap := runJob(t, testConfig(t), Request{
		URL: srv.URL + "/v.mp4", AudioURL: srv.URL + "/a.m4a", Kind: "pair", Filename: "instagram_user_ABC.mp4",
	})
	if snap.State != StateCompleted {
		t.Fatalf("state %s: %s", snap.State, snap.Error)
	}
	if filepath.Ext(snap.Path) != ".mp4" || filepath.Base(snap.Path) != "instagram_user_ABC.mp4" {
		t.Fatalf("output %s", snap.Path)
	}
	info := probeStreams(t, ffmpeg, snap.Path)
	if !strings.Contains(info, "Video: mpeg4") || !strings.Contains(info, "Audio: aac") {
		t.Fatalf("joined file lacks a track:\n%s", info)
	}
	if snap.Engine != EnginePair {
		t.Errorf("engine %s", snap.Engine)
	}
	// The temporary track files are gone.
	parts, _ := os.ReadDir(filepath.Join(filepath.Dir(snap.Path), ".parts"))
	if len(parts) != 0 {
		t.Errorf("leftover temp files: %v", parts)
	}
}

// Tracks MP4 cannot hold (here unsigned 8-bit PCM audio) are copied into MKV instead.
func TestPairJobFallsBackToMKV(t *testing.T) {
	ffmpeg := findFfmpeg(t)
	t.Setenv("QD_FFMPEG", ffmpeg)
	video := makeTrack(t, ffmpeg, "v.mkv", "-f", "lavfi", "-i", "testsrc=duration=1:size=64x48:rate=10", "-c:v", "ffv1", "-an")
	audio := makeTrack(t, ffmpeg, "a.wav", "-f", "lavfi", "-i", "sine=frequency=440:duration=1", "-c:a", "pcm_u8", "-vn")
	srv := trackServer(t, map[string][]byte{"/v.mkv": video, "/a.wav": audio})
	defer srv.Close()

	snap := runJob(t, testConfig(t), Request{URL: srv.URL + "/v.mkv", AudioURL: srv.URL + "/a.wav", Kind: "pair", Filename: "clip.mp4"})
	if snap.State != StateCompleted {
		t.Fatalf("state %s: %s", snap.State, snap.Error)
	}
	if filepath.Ext(snap.Path) != ".mkv" {
		t.Fatalf("want .mkv, got %s", snap.Path)
	}
	if _, err := os.Stat(strings.TrimSuffix(snap.Path, ".mkv") + ".mp4"); err == nil {
		t.Error("the failed MP4 was left behind")
	}
}

func TestPairJobNeedsAudioURL(t *testing.T) {
	mgr := NewManager(testConfig(t), nil)
	if _, err := mgr.Enqueue(Request{URL: "https://cdn.example/v.mp4", Kind: "pair"}); err == nil {
		t.Fatal("a pair job without an audio URL was accepted")
	}
	if _, err := mgr.Enqueue(Request{URL: "https://cdn.example/v.mp4", AudioURL: "file:///c:/x", Kind: "pair"}); err == nil {
		t.Fatal("a file: audio URL was accepted")
	}
}

func TestManifestHasDRM(t *testing.T) {
	for _, tc := range []struct {
		name, manifest string
		want           bool
	}{
		{"plain hls", "#EXTM3U\n#EXT-X-TARGETDURATION:6\n#EXTINF:6,\nseg1.ts\n", false},
		{"aes-128 hls is not drm", "#EXTM3U\n#EXT-X-KEY:METHOD=AES-128,URI=\"https://k.example/key\",IV=0x1\nseg1.ts\n", false},
		{"sample-aes identity", "#EXTM3U\n#EXT-X-KEY:METHOD=SAMPLE-AES,URI=\"k\",KEYFORMAT=\"identity\"\n", false},
		{"fairplay hls", "#EXTM3U\n#EXT-X-KEY:METHOD=SAMPLE-AES,URI=\"skd://x\",KEYFORMAT=\"com.apple.streamingkeydelivery\"\n", true},
		{"widevine hls", "#EXTM3U\n#EXT-X-KEY:METHOD=SAMPLE-AES-CTR,KEYFORMAT=\"urn:uuid:edef8ba9-79d6-4ace-a3c8-27dcd51d21ed\"\n", true},
		{"widevine dash", `<MPD><Period><AdaptationSet><ContentProtection schemeIdUri="urn:uuid:EDEF8BA9-79D6-4ACE-A3C8-27DCD51D21ED"/></AdaptationSet></Period></MPD>`, true},
		{"cenc dash", `<MPD><ContentProtection schemeIdUri="urn:mpeg:dash:mp4protection:2011" value="cenc"/></MPD>`, true},
		{"clear dash", `<MPD><Period><AdaptationSet mimeType="video/mp4"><Representation id="1"/></AdaptationSet></Period></MPD>`, false},
	} {
		if got := ManifestHasDRM(tc.manifest); got != tc.want {
			t.Errorf("%s: got %v", tc.name, got)
		}
	}
}

func TestDRMFailureCode(t *testing.T) {
	for _, msg := range []string{
		"ERROR: [generic] abc: This video is DRM protected",
		"ERROR: [youtube] x: Requested format is not available. The requested format is DRM protected",
	} {
		if got := failureCode("https://x.example/", errors.New(msg)); got != CodeDRM {
			t.Errorf("%q -> %q", msg, got)
		}
	}
	if failureCode("https://x.example/", errDRM) != CodeDRM {
		t.Error("errDRM not classified")
	}
}

// A DRM manifest fails with the DRM code before yt-dlp is ever started.
func TestDRMManifestIsReportedNotDownloaded(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/dash+xml")
		_, _ = w.Write([]byte(`<MPD><ContentProtection schemeIdUri="urn:uuid:edef8ba9-79d6-4ace-a3c8-27dcd51d21ed"/></MPD>`))
	}))
	defer srv.Close()
	snap := runJob(t, testConfig(t), Request{URL: srv.URL + "/movie.mpd"})
	if snap.State != StateFailed || snap.ErrorCode != CodeDRM {
		t.Fatalf("state %s code %q (%s)", snap.State, snap.ErrorCode, snap.Error)
	}
	if !strings.Contains(snap.Error, "DRM-protected") {
		t.Errorf("message %q", snap.Error)
	}
}

func TestFallBackOnceToYtDlp(t *testing.T) {
	mgr := NewManager(testConfig(t), nil)
	job := &Job{ID: "j1", URL: "https://cdn.example/v.mp4", kind: KindDirect, engine: EngineHTTP, state: StateFailed,
		errMsg: "server replied 403", req: Request{FallbackURL: "https://www.instagram.com/reel/ABC/"}}
	if !mgr.fallBack(job) {
		t.Fatal("did not fall back")
	}
	if job.URL != "https://www.instagram.com/reel/ABC/" || job.engine != EngineYtDlp || job.kind != KindSite || job.state != StateQueued {
		t.Fatalf("job not switched: %s %s %s %s", job.URL, job.engine, job.kind, job.state)
	}
	job.state = StateFailed
	if mgr.fallBack(job) {
		t.Fatal("fell back twice")
	}

	drm := &Job{ID: "j2", URL: "https://cdn.example/v.mpd", state: StateFailed, errCode: CodeDRM,
		req: Request{FallbackURL: "https://www.facebook.com/reel/1"}}
	if mgr.fallBack(drm) {
		t.Fatal("a DRM failure fell back")
	}
	plain := &Job{ID: "j3", URL: "https://cdn.example/v.mp4", state: StateFailed}
	if mgr.fallBack(plain) {
		t.Fatal("a job without a fallback URL fell back")
	}
}
