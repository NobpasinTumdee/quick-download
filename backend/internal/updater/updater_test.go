package updater

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/quick-download/backend/internal/minisign"
)

// Fake binaries: their content is the version they "report".
func fakeVersion(exe string) (string, error) {
	b, err := os.ReadFile(exe)
	if err != nil {
		return "", err
	}
	v := strings.TrimSpace(string(b))
	if v == "broken" {
		return "", fmt.Errorf("crashed")
	}
	return v, nil
}

func zipOf(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for name, body := range files {
		f, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		f.Write([]byte(body))
	}
	w.Close()
	return buf.Bytes()
}

type fakeGitHub struct {
	srv      *httptest.Server
	releases map[string]string // repo -> tag
	assets   map[string][]byte // name -> body (served for every repo)
}

func newFakeGitHub(t *testing.T) *fakeGitHub {
	g := &fakeGitHub{releases: map[string]string{}, assets: map[string][]byte{}}
	g.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("User-Agent") != userAgent {
			http.Error(w, "no UA", 403)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/releases/latest") {
			repo := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/repos/"), "/releases/latest")
			tag, ok := g.releases[repo]
			if !ok {
				http.NotFound(w, r)
				return
			}
			var assets []map[string]any
			for name := range g.assets {
				assets = append(assets, map[string]any{"name": name, "browser_download_url": g.srv.URL + "/dl/" + name})
			}
			json.NewEncoder(w).Encode(map[string]any{"tag_name": tag, "assets": assets})
			return
		}
		if body, ok := g.assets[strings.TrimPrefix(r.URL.Path, "/dl/")]; ok {
			w.Write(body)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(g.srv.Close)
	return g
}

func sums(files map[string][]byte) []byte {
	var b strings.Builder
	for name, body := range files {
		fmt.Fprintf(&b, "%s  %s\n", sha256Hex(body), name)
	}
	return []byte(b.String())
}

// installedLayout makes <state>\bin\qd-host.exe, VERSION, extension\ and tools\yt-dlp\.
func installedLayout(t *testing.T, host, ytdlp string) (*Updater, *fakeGitHub, minisign.SecretKey) {
	t.Helper()
	state := t.TempDir()
	write := func(rel, body string) {
		p := filepath.Join(state, rel)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(`bin\qd-host.exe`, host)
	write("VERSION", host)
	write(`extension\manifest.json`, `{"version":"`+host+`","key":"KEY1"}`)
	write(`tools\yt-dlp\yt-dlp.exe`, ytdlp)
	write(`tools\yt-dlp\_internal\x.pyd`, "old")

	pub, sec, _ := minisign.GenerateKey()
	g := newFakeGitHub(t)
	// Both repos exist; by default neither has anything newer.
	g.releases["yt-dlp/yt-dlp"] = ytdlp
	g.releases["NobpasinTumdee/quick-download"] = "v" + host
	u := New(state, host, filepath.Join(state, "bin", "qd-host.exe"))
	u.APIBase = g.srv.URL
	u.Client = g.srv.Client()
	u.Key = pub
	u.SelfTest = fakeVersion
	u.YtDlpVersion = fakeVersion
	u.Logf = t.Logf
	return u, g, sec
}

func publishHost(t *testing.T, g *fakeGitHub, sec minisign.SecretKey, ver, comment, extKey string) {
	t.Helper()
	files := map[string][]byte{
		"qd-host-" + ver + ".exe":   []byte(ver),
		"extension-" + ver + ".zip": zipOf(t, map[string]string{"manifest.json": `{"version":"` + ver + `","key":"` + extKey + `"}`, "js/background.js": "//"}),
	}
	s := sums(files)
	for k, v := range files {
		g.assets[k] = v
	}
	g.assets["SHA256SUMS"] = s
	g.assets["SHA256SUMS.minisig"] = []byte(minisign.Sign(sec, s, comment, ""))
	g.releases["NobpasinTumdee/quick-download"] = "v" + ver
}

func publishYtDlp(g *fakeGitHub, t *testing.T, tag, exe string, corruptSum bool) {
	z := zipOf(t, map[string]string{"yt-dlp.exe": exe, "_internal/x.pyd": "new"})
	g.assets["yt-dlp_win.zip"] = z
	s := sums(map[string][]byte{"yt-dlp_win.zip": z})
	if corruptSum {
		s = sums(map[string][]byte{"yt-dlp_win.zip": []byte("something else")})
	}
	g.assets["SHA2-256SUMS"] = s
	g.releases["yt-dlp/yt-dlp"] = tag
}

func TestYtDlpUpdateStagedVerifiedAndSwapped(t *testing.T) {
	u, g, _ := installedLayout(t, "2.0.0", "2026.11.23")
	publishYtDlp(g, t, "2026.12.01", "2026.12.01", false)

	s, err := u.Check(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if s.YtDlpStaged != "2026.12.01" || s.YtDlpInstalled != "2026.11.23" {
		t.Fatalf("state %+v", s)
	}
	if v, _ := fakeVersion(u.ytDlpExe()); v != "2026.11.23" {
		t.Fatal("Check must not swap anything")
	}
	a, err := u.ApplyIdle()
	if err != nil || a.YtDlp != "2026.12.01" {
		t.Fatalf("apply %+v %v", a, err)
	}
	if v, _ := fakeVersion(u.ytDlpExe()); v != "2026.12.01" {
		t.Fatalf("installed %s", v)
	}
	if b, _ := os.ReadFile(filepath.Join(u.ytDlpDir(), "_internal", "x.pyd")); string(b) != "new" {
		t.Error("the whole onedir folder must be replaced")
	}
	if _, err := os.Stat(filepath.Join(u.dir("yt-dlp-prev"), "yt-dlp.exe")); err != nil {
		t.Error("previous yt-dlp not kept")
	}
}

func TestYtDlpHashMismatchIsRefused(t *testing.T) {
	u, g, _ := installedLayout(t, "2.0.0", "2026.11.23")
	publishYtDlp(g, t, "2026.12.01", "2026.12.01", true)
	if _, err := u.Check(context.Background()); err == nil || !strings.Contains(err.Error(), "SHA-256 mismatch") {
		t.Fatalf("err %v", err)
	}
	if u.Load().YtDlpStaged != "" {
		t.Fatal("a mismatched yt-dlp was staged")
	}
}

func TestYtDlpSwapRollsBackWhenNewOneFails(t *testing.T) {
	u, g, _ := installedLayout(t, "2.0.0", "2026.11.23")
	publishYtDlp(g, t, "2026.12.01", "2026.12.01", false)
	if _, err := u.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	// The staged copy goes bad before the swap.
	os.WriteFile(filepath.Join(u.dir("yt-dlp-2026.12.01"), "yt-dlp.exe"), []byte("broken"), 0o644)
	if _, err := u.ApplyYtDlp(); err == nil || !strings.Contains(err.Error(), "rolled back") {
		t.Fatalf("err %v", err)
	}
	if v, _ := fakeVersion(u.ytDlpExe()); v != "2026.11.23" {
		t.Fatalf("after rollback yt-dlp is %q", v)
	}
}

func TestRefreshYtDlpOnErrorIsRateLimited(t *testing.T) {
	u, g, _ := installedLayout(t, "2.0.0", "2026.11.23")
	publishYtDlp(g, t, "2026.12.01", "2026.12.01", false)
	idle := func() bool { return true }
	if !u.RefreshYtDlp(context.Background(), idle) {
		t.Fatal("a newer yt-dlp should have been installed")
	}
	publishYtDlp(g, t, "2026.12.02", "2026.12.02", false)
	if u.RefreshYtDlp(context.Background(), idle) {
		t.Fatal("checked again within the hour")
	}
	u.Now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	if !u.RefreshYtDlp(context.Background(), idle) {
		t.Fatal("an hour later it should check again")
	}
}

func TestHostAndExtensionUpdateThenRollback(t *testing.T) {
	u, g, sec := installedLayout(t, "2.0.0", "2026.11.23")
	publishHost(t, g, sec, "2.0.1", "quick-download 2.0.1", "KEY1")
	if !u.Installed() {
		t.Fatal("layout not recognised as installed")
	}
	s, err := u.Check(context.Background())
	if err != nil || s.HostStaged != "2.0.1" {
		t.Fatalf("check %+v %v", s, err)
	}
	a, err := u.ApplyIdle()
	if err != nil || a.Host != "2.0.1" || !a.Extension {
		t.Fatalf("apply %+v %v", a, err)
	}
	exe := filepath.Join(u.StateDir, "bin", "qd-host.exe")
	if v, _ := fakeVersion(exe); v != "2.0.1" {
		t.Fatalf("host is %s", v)
	}
	if v, _ := fakeVersion(filepath.Join(u.StateDir, "bin", "qd-host.old.exe")); v != "2.0.0" {
		t.Fatal("previous host not kept")
	}
	if u.InstalledExtensionVersion() != "2.0.1" {
		t.Fatalf("extension %s", u.InstalledExtensionVersion())
	}

	if err := u.Rollback(); err != nil {
		t.Fatal(err)
	}
	if v, _ := fakeVersion(exe); v != "2.0.0" {
		t.Fatalf("after rollback host is %s", v)
	}
	if u.InstalledExtensionVersion() != "2.0.0" {
		t.Fatalf("after rollback extension is %s", u.InstalledExtensionVersion())
	}
}

func TestHostUpdateRefusals(t *testing.T) {
	for _, tc := range []struct {
		name, comment, key, want string
		otherKey                 bool
	}{
		{"signed by another key", "quick-download 2.0.1", "KEY1", "signature", true},
		{"old signature replayed", "quick-download 2.0.0", "KEY1", "not quick-download 2.0.1", false},
		{"extension with another key", "quick-download 2.0.1", "KEY2", "different key", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u, g, sec := installedLayout(t, "2.0.0", "2026.11.23")
			if tc.otherKey {
				_, sec, _ = minisign.GenerateKey()
			}
			publishHost(t, g, sec, "2.0.1", tc.comment, tc.key)
			_, err := u.Check(context.Background())
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err %v, want %q", err, tc.want)
			}
			if u.Load().HostStaged != "" {
				t.Fatal("staged anyway")
			}
		})
	}
}

func TestTamperedAssetIsRefused(t *testing.T) {
	u, g, sec := installedLayout(t, "2.0.0", "2026.11.23")
	publishHost(t, g, sec, "2.0.1", "quick-download 2.0.1", "KEY1")
	g.assets["qd-host-2.0.1.exe"] = []byte("2.0.1 with a trojan")
	if _, err := u.Check(context.Background()); err == nil || !strings.Contains(err.Error(), "SHA-256 mismatch") {
		t.Fatalf("err %v", err)
	}
}

func TestBrokenNewHostIsRolledBack(t *testing.T) {
	u, g, sec := installedLayout(t, "2.0.0", "2026.11.23")
	publishHost(t, g, sec, "2.0.1", "quick-download 2.0.1", "KEY1")
	if _, err := u.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Passes the staged self-test, fails once installed.
	calls := 0
	u.SelfTest = func(exe string) (string, error) {
		calls++
		if calls >= 2 {
			return "", fmt.Errorf("crashed")
		}
		return fakeVersion(exe)
	}
	if _, err := u.ApplyIdle(); err == nil || !strings.Contains(err.Error(), "rolled back") {
		t.Fatalf("err %v", err)
	}
	if v, _ := fakeVersion(filepath.Join(u.StateDir, "bin", "qd-host.exe")); v != "2.0.0" {
		t.Fatalf("host is %s after a failed update", v)
	}
	if u.InstalledExtensionVersion() != "2.0.0" {
		t.Fatal("extension not restored")
	}
}

func TestDevelopmentCheckoutIsNeverUpdated(t *testing.T) {
	u, g, sec := installedLayout(t, "2.0.0", "2026.11.23")
	publishHost(t, g, sec, "2.0.1", "quick-download 2.0.1", "KEY1")
	u.HostExe = filepath.Join(t.TempDir(), "repo", "bin", "qd-host.exe") // not under the state folder
	if u.Installed() {
		t.Fatal("a dev build counted as installed")
	}
	if _, err := u.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	if u.Load().HostStaged != "" {
		t.Fatal("a dev build staged a host update")
	}
}

func TestUnzipRefusesTraversal(t *testing.T) {
	z := zipOf(t, map[string]string{"../evil.txt": "x"})
	if err := unzipTo(z, t.TempDir()); err == nil {
		t.Fatal("a ../ entry was extracted")
	}
}

func TestNewer(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"2.0.1", "2.0.0", true},
		{"v2.0.1", "2.0.0+abc123", true},
		{"2.0.0", "2.0.0-dev+abc", false},
		{"2.0.0", "2.0.1", false},
		{"2026.12.01", "2026.11.23", true},
		{"2026.11.23", "2026.11.23", false},
		{"2.10.0", "2.9.9", true},
		{"", "1.0.0", false},
	} {
		if got := Newer(tc.a, tc.b); got != tc.want {
			t.Errorf("Newer(%q, %q) = %v", tc.a, tc.b, got)
		}
	}
}

func TestEmbeddedKeyIsTheReleaseKey(t *testing.T) {
	repoKey, err := os.ReadFile(filepath.Join("..", "..", "..", "release", "minisign.pub"))
	if err != nil {
		t.Fatal(err)
	}
	a, _ := minisign.ParsePublicKey(string(repoKey))
	if a.ID != PublicKey().ID || !a.Key.Equal(PublicKey().Key) {
		t.Fatal("backend/internal/updater/minisign.pub differs from release/minisign.pub")
	}
}

// Assets are only ever fetched from the repository's own GitHub release address.
func TestReleaseAssetsFromGitHubOnly(t *testing.T) {
	var r release
	_ = json.Unmarshal([]byte(`{"tag_name":"v9","assets":[
		{"name":"SHA256SUMS","browser_download_url":"https://github.com/o/r/releases/download/v9/SHA256SUMS"},
		{"name":"qd-host-9.exe","browser_download_url":"https://evil.example/qd-host-9.exe"},
		{"name":"other","browser_download_url":"https://github.com/someone/else/releases/download/v9/x"}]}`), &r)
	r = r.fromGitHubOnly("o/r")
	if _, ok := r.asset("SHA256SUMS"); !ok {
		t.Fatal("the repository's own asset was dropped")
	}
	for _, name := range []string{"qd-host-9.exe", "other"} {
		if _, ok := r.asset(name); ok {
			t.Errorf("%s from another host or repository was kept", name)
		}
	}
}
