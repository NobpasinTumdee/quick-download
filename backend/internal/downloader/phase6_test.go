package downloader

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	vodPlaylist  = "#EXTM3U\n#EXT-X-TARGETDURATION:6\n#EXTINF:6,\nseg0.ts\n#EXTINF:6,\nseg1.ts\n#EXT-X-ENDLIST\n"
	livePlaylist = "#EXTM3U\n#EXT-X-TARGETDURATION:6\n#EXT-X-MEDIA-SEQUENCE:100\n#EXTINF:6,\nseg100.ts\n#EXTINF:6,\nseg101.ts\n"
	aesPlaylist  = "#EXTM3U\n#EXT-X-KEY:METHOD=AES-128,URI=\"https://k.example/key\"\n#EXTINF:6,\ns.ts\n#EXT-X-ENDLIST\n"
	drmPlaylist  = "#EXTM3U\n#EXT-X-KEY:METHOD=SAMPLE-AES,URI=\"skd://abc\",KEYFORMAT=\"com.apple.streamingkeydelivery\"\n#EXTINF:6,\ns.ts\n#EXT-X-ENDLIST\n"
	masterOnly   = "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=800000,RESOLUTION=640x360\nlow/index.m3u8\n#EXT-X-STREAM-INF:BANDWIDTH=3000000\nhigh/index.m3u8\n"
)

func TestSniffManifest(t *testing.T) {
	for in, want := range map[string]Kind{
		vodPlaylist: KindHLS,
		"\xef\xbb\xbf\r\n#EXTM3U\n#EXT-X-VERSION:3\n":                      KindHLS,
		`<?xml version="1.0"?><MPD xmlns="urn:mpeg:dash:schema:mpd:2011">`: KindDASH,
		`<MPD type="static">`:               KindDASH,
		`<?xml version="1.0"?><rss>`:        "",
		"\x00\x00\x00\x18ftypmp42":          "",
		"<html><body>#EXTM3U</body></html>": "",
	} {
		if got := SniffManifest([]byte(in)); got != want {
			t.Errorf("SniffManifest(%q) = %q, want %q", in[:min(len(in), 30)], got, want)
		}
	}
}

func TestManifestIsLive(t *testing.T) {
	cases := map[string]bool{
		vodPlaylist:  false,
		livePlaylist: true,
		masterOnly:   false,
		"#EXTM3U\n#EXT-X-PLAYLIST-TYPE:VOD\n#EXTINF:6,\na.ts\n":                                false,
		"#EXTM3U\n#EXT-X-PLAYLIST-TYPE:EVENT\n#EXTINF:6,\na.ts\n":                              true,
		`<MPD xmlns="urn:mpeg:dash:schema:mpd:2011" type="dynamic" availabilityStartTime="x">`: true,
		`<MPD xmlns="urn:mpeg:dash:schema:mpd:2011" type="static">`:                            false,
	}
	for in, want := range cases {
		if got := ManifestIsLive(in); got != want {
			t.Errorf("ManifestIsLive(%q) = %v", in[:min(len(in), 50)], got)
		}
	}
}

func TestFirstVariantResolvesRelative(t *testing.T) {
	if got := firstVariant(masterOnly, "https://cdn.example/v/master.m3u8?tok=1"); got != "https://cdn.example/v/low/index.m3u8" {
		t.Fatalf("got %q", got)
	}
	audioOnly := "#EXTM3U\n#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"a\",URI=\"/aud/en.m3u8\"\n"
	if got := firstVariant(audioOnly, "https://cdn.example/v/master.m3u8"); got != "https://cdn.example/aud/en.m3u8" {
		t.Fatalf("got %q", got)
	}
	if firstVariant(vodPlaylist, "https://cdn.example/") != "" {
		t.Fatal("a media playlist has no variants")
	}
	if firstVariant("#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1\nfile:///c:/x\n", "https://cdn.example/") != "" {
		t.Fatal("a non-http variant must be ignored")
	}
}

func TestOriginFor(t *testing.T) {
	if o := originFor("https://site.example/watch/1", "https://cdn.example/a.m3u8"); o != "https://site.example" {
		t.Fatalf("got %q", o)
	}
	if o := originFor("https://cdn.example/page", "https://cdn.example/a.m3u8"); o != "" {
		t.Fatalf("same origin should add nothing, got %q", o)
	}
	if o := originFor("", "https://cdn.example/a.m3u8"); o != "" {
		t.Fatal("no referrer, no origin")
	}
}

// playlistServer serves a master whose first variant is given.
func playlistServer(t *testing.T, master, variant string) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		switch r.URL.Path {
		case "/master.m3u8":
			w.Write([]byte(master))
		case "/low/index.m3u8":
			w.Write([]byte(variant))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestDRMInVariantPlaylistIsReported(t *testing.T) {
	srv := playlistServer(t, masterOnly, drmPlaylist)
	snap := runJob(t, testConfig(t), Request{URL: srv.URL + "/master.m3u8"})
	if snap.State != StateFailed || snap.ErrorCode != CodeDRM {
		t.Fatalf("state %s code %q err %q", snap.State, snap.ErrorCode, snap.Error)
	}
}

func TestLiveStreamIsRefused(t *testing.T) {
	srv := playlistServer(t, masterOnly, livePlaylist)
	snap := runJob(t, testConfig(t), Request{URL: srv.URL + "/master.m3u8"})
	if snap.State != StateFailed || snap.ErrorCode != CodeLive {
		t.Fatalf("state %s code %q err %q", snap.State, snap.ErrorCode, snap.Error)
	}
}

func TestPlainAES128IsNotDRM(t *testing.T) {
	srv := playlistServer(t, masterOnly, aesPlaylist)
	// No yt-dlp in the test config: getting as far as "yt-dlp is required"
	// proves the AES-128 stream passed the DRM and live checks.
	snap := runJob(t, testConfig(t), Request{URL: srv.URL + "/master.m3u8"})
	if snap.ErrorCode == CodeDRM || snap.ErrorCode == CodeLive || !strings.Contains(snap.Error, "yt-dlp") {
		t.Fatalf("state %s code %q err %q", snap.State, snap.ErrorCode, snap.Error)
	}
}

// A playlist behind an anonymous URL served as text/plain must not be saved
// as a text file: it goes to the stream path (here: the DRM check refuses it).
func TestAnonymousPlaylistURLIsSniffed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.Write([]byte(drmPlaylist))
	}))
	defer srv.Close()
	snap := runJob(t, testConfig(t), Request{URL: srv.URL + "/play?id=7"})
	if snap.Kind != string(KindHLS) || snap.Engine != EngineYtDlp {
		t.Fatalf("kind %q engine %q (state %s, err %q)", snap.Kind, snap.Engine, snap.State, snap.Error)
	}
	if snap.ErrorCode != CodeDRM {
		t.Fatalf("code %q err %q", snap.ErrorCode, snap.Error)
	}
}

// A small text file that is not a playlist is still downloaded normally.
func TestPlainTextFileIsNotMistakenForAManifest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.Write([]byte("hello, just a note\n"))
	}))
	defer srv.Close()
	snap := runJob(t, testConfig(t), Request{URL: srv.URL + "/notes.txt"})
	if snap.State != StateCompleted || snap.Engine != EngineHTTP {
		t.Fatalf("state %s engine %q err %q", snap.State, snap.Engine, snap.Error)
	}
}

// An MSE recording: fragmented MP4 tracks, as players append them, arrive in
// pieces and are joined into one file.
func TestRecordingJoinsTracks(t *testing.T) {
	ffmpeg := findFfmpeg(t)
	t.Setenv("QD_FFMPEG", ffmpeg)
	frag := []string{"-movflags", "frag_keyframe+empty_moov+default_base_moof", "-f", "mp4"}
	video := makeTrack(t, ffmpeg, "v.mp4", append([]string{"-f", "lavfi", "-i", "testsrc=duration=2:size=64x48:rate=10", "-c:v", "mpeg4", "-g", "5", "-an"}, frag...)...)
	audio := makeTrack(t, ffmpeg, "a.mp4", append([]string{"-f", "lavfi", "-i", "sine=frequency=440:duration=2", "-c:a", "aac", "-vn"}, frag...)...)

	cfg := testConfig(t)
	mgr := NewManager(cfg, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	go mgr.Run(ctx)

	id, err := mgr.BeginRecording("https://video.example/watch/1", "My clip: part 1", "", []string{`video/mp4; codecs="mp4v.20.9"`, `audio/mp4; codecs="mp4a.40.2"`})
	if err != nil {
		t.Fatal(err)
	}
	if !mgr.Busy() {
		t.Fatal("an open recording must keep the host busy")
	}
	half := len(video) / 2
	for i, piece := range [][]byte{video[:half], video[half:]} {
		if err := mgr.AppendRecording(id, 0, i, piece); err != nil {
			t.Fatal(err)
		}
	}
	if err := mgr.AppendRecording(id, 1, 1, audio); err == nil {
		t.Fatal("an out-of-order piece was accepted")
	}
	if err := mgr.AppendRecording(id, 1, 0, audio); err != nil {
		t.Fatal(err)
	}
	job, err := mgr.FinishRecording(id)
	if err != nil {
		t.Fatal(err)
	}
	var snap JobSnapshot
	for deadline := time.Now().Add(25 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if snap = job.Snapshot(); snap.State == StateCompleted || snap.State == StateFailed {
			break
		}
	}
	if snap.State != StateCompleted {
		t.Fatalf("state %s err %q", snap.State, snap.Error)
	}
	if filepath.Dir(snap.Path) != cfg.DownloadDir || !strings.HasPrefix(filepath.Base(snap.Path), "My clip") {
		t.Fatalf("saved as %s", snap.Path)
	}
	streams := probeStreams(t, ffmpeg, snap.Path)
	if !strings.Contains(streams, "Video:") || !strings.Contains(streams, "Audio:") {
		t.Fatalf("missing a stream:\n%s", streams)
	}
	if entries, _ := os.ReadDir(cfg.TempDir); len(entries) != 0 {
		t.Fatalf("temp files left: %v", entries)
	}
}

func TestRecordingRefusals(t *testing.T) {
	mgr := NewManager(testConfig(t), nil)
	if _, err := mgr.BeginRecording("file:///c:/x", "x", "", []string{"video/mp4"}); err == nil {
		t.Error("a non-http page was accepted")
	}
	if _, err := mgr.BeginRecording("https://a.example/", "x", "", []string{"application/x-evil"}); err == nil {
		t.Error("an unknown track type was accepted")
	}
	id, err := mgr.BeginRecording("https://a.example/", "x", "", []string{"video/webm"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.FinishRecording(id); err == nil || !strings.Contains(err.Error(), "empty") {
		t.Errorf("an empty recording finished: %v", err)
	}
	id2, _ := mgr.BeginRecording("https://a.example/", "x", "", []string{"video/webm"})
	mgr.AbortRecording(id2)
	if mgr.AppendRecording(id2, 0, 0, []byte("x")) == nil {
		t.Error("appended to an aborted recording")
	}
	if mgr.Busy() {
		t.Error("busy with no open recording")
	}
}
