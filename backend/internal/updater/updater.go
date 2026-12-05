// Package updater keeps yt-dlp, qd-host and the extension files current.
//
// Everything is downloaded into <state>\updates, verified, and only then
// swapped in, and only while nothing is downloading:
//
//   - yt-dlp: GitHub's latest yt-dlp release, the onedir zip checked against
//     the release's SHA2-256SUMS. Checked daily, and right away (at most
//     hourly) when a job fails with an extractor error, so that job can be
//     retried once with the new version.
//   - qd-host and the extension: this project's latest GitHub release.
//     SHA256SUMS must carry a valid minisign signature from the embedded
//     public key, with the version in its trusted comment (an old signed
//     file cannot be replayed as "latest"); each asset must match its line.
//     Only an installed copy (state folder = install folder) is updated, never
//     a development checkout.
//
// Swaps keep the previous version (updates\*-prev, bin\qd-host.old.exe) and
// are undone if the new binary fails its self-test. Rollback() restores the
// previous host and extension by hand.
package updater

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/quick-download/backend/internal/minisign"
)

//go:embed minisign.pub
var embeddedPublicKey string

// PublicKey is the release signing key built into the host.
func PublicKey() minisign.PublicKey {
	k, err := minisign.ParsePublicKey(embeddedPublicKey)
	if err != nil {
		panic("updater: bad embedded public key: " + err.Error())
	}
	return k
}

const (
	// CheckInterval is how often the daily check runs.
	CheckInterval = 24 * time.Hour
	// ForcedYtDlpInterval limits the on-error yt-dlp check.
	ForcedYtDlpInterval = time.Hour
	userAgent           = "quick-download-updater"
	maxAssetBytes       = 300 << 20
)

// Updater is safe for concurrent use.
type Updater struct {
	StateDir    string // %LOCALAPPDATA%\QuickDownload
	HostVersion string
	HostExe     string // the running qd-host.exe
	Repo        string // owner/name of this project on GitHub
	APIBase     string // https://api.github.com (tests: a fake)
	Client      *http.Client
	Key         minisign.PublicKey
	Logf        func(format string, args ...any)
	// SelfTest runs a qd-host binary and returns the version it reports.
	SelfTest func(exe string) (string, error)
	// YtDlpVersion runs a yt-dlp binary and returns its version.
	YtDlpVersion func(exe string) (string, error)
	Now          func() time.Time

	mu       sync.Mutex
	checking bool
}

// State is what the updater remembers between sessions (updates\state.json).
type State struct {
	LastCheck      time.Time `json:"lastCheck,omitempty"`
	LastYtDlpCheck time.Time `json:"lastYtDlpCheck,omitempty"`
	LastError      string    `json:"lastError,omitempty"`
	YtDlpInstalled string    `json:"ytdlpInstalled,omitempty"`
	YtDlpLatest    string    `json:"ytdlpLatest,omitempty"`
	YtDlpStaged    string    `json:"ytdlpStaged,omitempty"`
	HostLatest     string    `json:"hostLatest,omitempty"`
	HostStaged     string    `json:"hostStaged,omitempty"`
	HostApplied    string    `json:"hostApplied,omitempty"`
	HostPrevious   string    `json:"hostPrevious,omitempty"`
}

// New returns an updater with production defaults.
func New(stateDir, hostVersion, hostExe string) *Updater {
	return &Updater{
		StateDir:     stateDir,
		HostVersion:  hostVersion,
		HostExe:      hostExe,
		Repo:         "NobpasinTumdee/quick-download",
		APIBase:      defaultAPIBase,
		Client:       &http.Client{Timeout: 10 * time.Minute},
		Key:          PublicKey(),
		Logf:         func(string, ...any) {},
		SelfTest:     runSelfTest,
		YtDlpVersion: runYtDlpVersion,
		Now:          time.Now,
	}
}

func (u *Updater) dir(parts ...string) string {
	return filepath.Join(append([]string{u.StateDir, "updates"}, parts...)...)
}

func (u *Updater) ytDlpDir() string { return filepath.Join(u.StateDir, "tools", "yt-dlp") }
func (u *Updater) ytDlpExe() string { return filepath.Join(u.ytDlpDir(), "yt-dlp.exe") }

// Installed reports whether this host runs from an installed copy that may
// update itself: <state>\bin\qd-host.exe with VERSION and extension\ beside it.
func (u *Updater) Installed() bool {
	exeDir := filepath.Dir(u.HostExe)
	app := filepath.Dir(exeDir)
	if !strings.EqualFold(filepath.Base(exeDir), "bin") || !samePath(app, u.StateDir) {
		return false
	}
	for _, p := range []string{filepath.Join(app, "VERSION"), filepath.Join(app, "extension", "manifest.json")} {
		if _, err := os.Stat(p); err != nil {
			return false
		}
	}
	return true
}

func samePath(a, b string) bool {
	ca, err1 := filepath.Abs(a)
	cb, err2 := filepath.Abs(b)
	return err1 == nil && err2 == nil && strings.EqualFold(filepath.Clean(ca), filepath.Clean(cb))
}

// ---------------------------------------------------------------- state

func (u *Updater) Load() State {
	var s State
	if b, err := os.ReadFile(u.dir("state.json")); err == nil {
		_ = json.Unmarshal(b, &s)
	}
	return s
}

func (u *Updater) save(s State) {
	_ = os.MkdirAll(u.dir(), 0o700)
	b, _ := json.MarshalIndent(s, "", "  ")
	tmp := u.dir("state.json.tmp")
	if os.WriteFile(tmp, b, 0o600) == nil {
		_ = os.Rename(tmp, u.dir("state.json"))
	}
}

func (u *Updater) update(fn func(*State)) State {
	s := u.Load()
	fn(&s)
	u.save(s)
	return s
}

// Due reports whether the daily check should run.
func (u *Updater) Due() bool { return u.Now().Sub(u.Load().LastCheck) >= CheckInterval }

// ---------------------------------------------------------------- checks

// Check looks for new versions and stages them. It never swaps anything.
func (u *Updater) Check(ctx context.Context) (State, error) {
	if !u.begin() {
		return u.Load(), errors.New("a check is already running")
	}
	defer u.end()
	var errs []string
	if err := u.checkYtDlp(ctx); err != nil {
		errs = append(errs, "yt-dlp: "+err.Error())
	}
	if u.Installed() {
		if err := u.checkHost(ctx); err != nil {
			errs = append(errs, "quick-download: "+err.Error())
		}
	}
	msg := strings.Join(errs, "; ")
	s := u.update(func(s *State) {
		s.LastCheck = u.Now()
		s.LastError = msg
	})
	if msg != "" {
		u.Logf("update check: %s", msg)
		return s, errors.New(msg)
	}
	return s, nil
}

func (u *Updater) begin() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.checking {
		return false
	}
	u.checking = true
	return true
}

func (u *Updater) end() {
	u.mu.Lock()
	u.checking = false
	u.mu.Unlock()
}

type release struct {
	Tag    string `json:"tag_name"`
	Draft  bool   `json:"draft"`
	Pre    bool   `json:"prerelease"`
	Assets []struct {
		Name string `json:"name"`
		URL  string `json:"browser_download_url"`
		Size int64  `json:"size"`
	} `json:"assets"`
}

func (r release) asset(name string) (string, bool) {
	for _, a := range r.Assets {
		if a.Name == name {
			return a.URL, true
		}
	}
	return "", false
}

const defaultAPIBase = "https://api.github.com"

// fromGitHubOnly keeps only assets served from the repository's own release
// download address. The signature check already rejects tampered files; this
// also guarantees the updater never contacts any other host.
func (r release) fromGitHubOnly(repo string) release {
	prefix := "https://github.com/" + repo + "/releases/download/"
	kept := r.Assets[:0:0]
	for _, a := range r.Assets {
		if strings.HasPrefix(a.URL, prefix) {
			kept = append(kept, a)
		}
	}
	r.Assets = kept
	return r
}

func (u *Updater) latest(ctx context.Context, repo string) (release, error) {
	var r release
	body, err := u.get(ctx, fmt.Sprintf("%s/repos/%s/releases/latest", strings.TrimRight(u.APIBase, "/"), repo), 1<<20)
	if err != nil {
		return r, err
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return r, fmt.Errorf("bad release data: %w", err)
	}
	if u.APIBase == defaultAPIBase {
		r = r.fromGitHubOnly(repo)
	}
	if r.Tag == "" || r.Draft || r.Pre {
		return r, errors.New("no published release")
	}
	return r, nil
}

func (u *Updater) get(ctx context.Context, url string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "application/vnd.github+json, application/octet-stream;q=0.9, */*;q=0.8")
	resp, err := u.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", url, resp.Status)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("%s: larger than %d bytes", url, limit)
	}
	return b, nil
}

// parseSums reads "hash  name" lines (sha256sum format, optional '*').
func parseSums(text string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		f := strings.Fields(line)
		if len(f) == 2 && len(f[0]) == 64 {
			out[strings.TrimPrefix(f[1], "*")] = strings.ToLower(f[0])
		}
	}
	return out
}

func sha256Hex(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// ---------------------------------------------------------------- yt-dlp

// InstalledYtDlp is the version of the installed onedir yt-dlp, or "".
func (u *Updater) InstalledYtDlp() string {
	if _, err := os.Stat(u.ytDlpExe()); err != nil {
		return ""
	}
	v, err := u.YtDlpVersion(u.ytDlpExe())
	if err != nil {
		return ""
	}
	return v
}

func (u *Updater) checkYtDlp(ctx context.Context) error {
	installed := u.InstalledYtDlp()
	if installed == "" {
		return nil // not an installed layout (development): nothing to update
	}
	u.update(func(s *State) { s.YtDlpInstalled = installed; s.LastYtDlpCheck = u.Now() })
	r, err := u.latest(ctx, "yt-dlp/yt-dlp")
	if err != nil {
		return err
	}
	u.update(func(s *State) { s.YtDlpLatest = r.Tag })
	if !Newer(r.Tag, installed) {
		return nil
	}
	if s := u.Load(); s.YtDlpStaged == r.Tag {
		if _, err := os.Stat(filepath.Join(u.dir("yt-dlp-"+r.Tag), "yt-dlp.exe")); err == nil {
			return nil
		}
	}
	sumsURL, ok1 := r.asset("SHA2-256SUMS")
	zipURL, ok2 := r.asset("yt-dlp_win.zip")
	if !ok1 || !ok2 {
		return fmt.Errorf("release %s has no yt-dlp_win.zip / SHA2-256SUMS", r.Tag)
	}
	sums, err := u.get(ctx, sumsURL, 1<<20)
	if err != nil {
		return err
	}
	want := parseSums(string(sums))["yt-dlp_win.zip"]
	if want == "" {
		return errors.New("yt-dlp_win.zip is not in SHA2-256SUMS")
	}
	data, err := u.get(ctx, zipURL, maxAssetBytes)
	if err != nil {
		return err
	}
	if got := sha256Hex(data); got != want {
		return fmt.Errorf("yt-dlp_win.zip SHA-256 mismatch (got %s, SHA2-256SUMS says %s)", got, want)
	}
	stage := u.dir("yt-dlp-" + r.Tag)
	_ = os.RemoveAll(stage)
	if err := unzipTo(data, stage); err != nil {
		_ = os.RemoveAll(stage)
		return err
	}
	if v, err := u.YtDlpVersion(filepath.Join(stage, "yt-dlp.exe")); err != nil || v != r.Tag {
		_ = os.RemoveAll(stage)
		return fmt.Errorf("staged yt-dlp %s does not run (%v, reports %q)", r.Tag, err, v)
	}
	u.update(func(s *State) { s.YtDlpStaged = r.Tag })
	u.Logf("yt-dlp %s staged (installed %s); it is swapped in when no download is running", r.Tag, installed)
	return nil
}

// RefreshYtDlp is the on-error path: check now (at most hourly) and, when a
// newer yt-dlp was staged, swap it in if idle() allows. It reports whether a
// newer yt-dlp is now installed.
func (u *Updater) RefreshYtDlp(ctx context.Context, idle func() bool) bool {
	if u.Now().Sub(u.Load().LastYtDlpCheck) < ForcedYtDlpInterval && u.Load().YtDlpStaged == "" {
		u.Logf("yt-dlp was checked less than %s ago; not checking again", ForcedYtDlpInterval)
		return false
	}
	if !u.begin() {
		return false
	}
	err := u.checkYtDlp(ctx)
	u.end()
	if err != nil {
		u.Logf("yt-dlp update check failed: %v", err)
		return false
	}
	before := u.Load().YtDlpInstalled
	// Wait briefly for other yt-dlp jobs to finish: their files are in use.
	for i := 0; i < 60 && !idle(); i++ {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(time.Second):
		}
	}
	if !idle() {
		u.Logf("yt-dlp update staged but other downloads are running; it is applied later")
		return false
	}
	applied, err := u.ApplyYtDlp()
	if err != nil {
		u.Logf("yt-dlp swap failed: %v", err)
	}
	return applied != "" && applied != before
}

// ApplyYtDlp swaps a staged yt-dlp in. Call only while no yt-dlp is running.
func (u *Updater) ApplyYtDlp() (string, error) {
	s := u.Load()
	if s.YtDlpStaged == "" {
		return "", nil
	}
	tag := s.YtDlpStaged
	stage := u.dir("yt-dlp-" + tag)
	if _, err := os.Stat(filepath.Join(stage, "yt-dlp.exe")); err != nil {
		u.update(func(s *State) { s.YtDlpStaged = "" })
		return "", fmt.Errorf("staged yt-dlp %s is gone", tag)
	}
	prev := u.dir("yt-dlp-prev")
	_ = os.RemoveAll(prev)
	if err := os.Rename(u.ytDlpDir(), prev); err != nil {
		return "", fmt.Errorf("cannot move the current yt-dlp aside (in use?): %w", err)
	}
	if err := os.Rename(stage, u.ytDlpDir()); err != nil {
		_ = os.Rename(prev, u.ytDlpDir())
		return "", fmt.Errorf("cannot move the new yt-dlp in: %w", err)
	}
	if v, err := u.YtDlpVersion(u.ytDlpExe()); err != nil || v != tag {
		// Roll back.
		_ = os.Rename(u.ytDlpDir(), stage)
		_ = os.Rename(prev, u.ytDlpDir())
		return "", fmt.Errorf("new yt-dlp failed its self-test (%v, reports %q); rolled back", err, v)
	}
	u.update(func(s *State) { s.YtDlpStaged = ""; s.YtDlpInstalled = tag })
	u.Logf("yt-dlp updated to %s (previous kept in %s)", tag, prev)
	return tag, nil
}

// ---------------------------------------------------------------- host + extension

func (u *Updater) checkHost(ctx context.Context) error {
	r, err := u.latest(ctx, u.Repo)
	if err != nil {
		return err
	}
	ver := strings.TrimPrefix(r.Tag, "v")
	u.update(func(s *State) { s.HostLatest = ver })
	if !Newer(ver, u.HostVersion) {
		return nil
	}
	if s := u.Load(); s.HostStaged == ver {
		return nil
	}
	sumsURL, ok1 := r.asset("SHA256SUMS")
	sigURL, ok2 := r.asset("SHA256SUMS.minisig")
	hostName, extName := "qd-host-"+ver+".exe", "extension-"+ver+".zip"
	hostURL, ok3 := r.asset(hostName)
	extURL, ok4 := r.asset(extName)
	if !ok1 || !ok2 || !ok3 || !ok4 {
		return fmt.Errorf("release %s is missing SHA256SUMS, its .minisig, %s or %s", r.Tag, hostName, extName)
	}
	sums, err := u.get(ctx, sumsURL, 1<<20)
	if err != nil {
		return err
	}
	sig, err := u.get(ctx, sigURL, 1<<16)
	if err != nil {
		return err
	}
	comment, err := minisign.Verify(u.Key, sums, string(sig))
	if err != nil {
		return fmt.Errorf("SHA256SUMS signature: %w", err)
	}
	if !strings.Contains(comment, "quick-download "+ver) {
		return fmt.Errorf("SHA256SUMS is signed for %q, not quick-download %s", comment, ver)
	}
	want := parseSums(string(sums))
	stage := u.dir("host-" + ver)
	_ = os.RemoveAll(stage)
	if err := os.MkdirAll(stage, 0o700); err != nil {
		return err
	}
	fail := func(err error) error { _ = os.RemoveAll(stage); return err }

	hostBin, err := u.get(ctx, hostURL, maxAssetBytes)
	if err != nil {
		return fail(err)
	}
	if got := sha256Hex(hostBin); want[hostName] == "" || got != want[hostName] {
		return fail(fmt.Errorf("%s SHA-256 mismatch", hostName))
	}
	extZip, err := u.get(ctx, extURL, maxAssetBytes)
	if err != nil {
		return fail(err)
	}
	if got := sha256Hex(extZip); want[extName] == "" || got != want[extName] {
		return fail(fmt.Errorf("%s SHA-256 mismatch", extName))
	}
	if err := os.WriteFile(filepath.Join(stage, "qd-host.exe"), hostBin, 0o755); err != nil {
		return fail(err)
	}
	if err := unzipTo(extZip, filepath.Join(stage, "extension")); err != nil {
		return fail(err)
	}
	if err := u.checkExtension(filepath.Join(stage, "extension"), ver); err != nil {
		return fail(err)
	}
	if v, err := u.SelfTest(filepath.Join(stage, "qd-host.exe")); err != nil || !sameVersion(v, ver) {
		return fail(fmt.Errorf("staged qd-host %s does not run (%v, reports %q)", ver, err, v))
	}
	u.update(func(s *State) { s.HostStaged = ver })
	u.Logf("quick-download %s staged (running %s); it is installed when no download is running", ver, u.HostVersion)
	return nil
}

// checkExtension makes sure a staged extension is the right version and keeps
// the same "key" (so the same extension ID and the same host permission).
func (u *Updater) checkExtension(dir, ver string) error {
	var staged, current struct {
		Version string `json:"version"`
		Key     string `json:"key"`
	}
	b, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil || json.Unmarshal(b, &staged) != nil {
		return errors.New("staged extension has no readable manifest.json")
	}
	if staged.Version != ver {
		return fmt.Errorf("staged extension is version %s, expected %s", staged.Version, ver)
	}
	if b, err := os.ReadFile(filepath.Join(u.StateDir, "extension", "manifest.json")); err == nil && json.Unmarshal(b, &current) == nil {
		if current.Key != "" && staged.Key != current.Key {
			return errors.New("staged extension has a different key (it would get another ID); refusing")
		}
	}
	return nil
}

// Applied describes a swap that happened.
type Applied struct {
	YtDlp     string `json:"ytdlp,omitempty"`
	Host      string `json:"host,omitempty"`
	Extension bool   `json:"extension,omitempty"`
}

// ApplyIdle installs whatever is staged. Call only when no job is running,
// right before the host exits: the running qd-host.exe can be renamed but not
// overwritten, so the new one runs from the next start.
func (u *Updater) ApplyIdle() (Applied, error) {
	var a Applied
	var errs []string
	if v, err := u.ApplyYtDlp(); err != nil {
		errs = append(errs, err.Error())
	} else {
		a.YtDlp = v
	}
	if u.Installed() {
		if v, err := u.applyHost(); err != nil {
			errs = append(errs, err.Error())
		} else if v != "" {
			a.Host, a.Extension = v, true
		}
	}
	if len(errs) > 0 {
		msg := strings.Join(errs, "; ")
		u.update(func(s *State) { s.LastError = msg })
		return a, errors.New(msg)
	}
	return a, nil
}

func (u *Updater) applyHost() (string, error) {
	s := u.Load()
	ver := s.HostStaged
	if ver == "" {
		return "", nil
	}
	stage := u.dir("host-" + ver)
	newExe := filepath.Join(stage, "qd-host.exe")
	if v, err := u.SelfTest(newExe); err != nil || !sameVersion(v, ver) {
		u.update(func(s *State) { s.HostStaged = "" })
		_ = os.RemoveAll(stage)
		return "", fmt.Errorf("staged qd-host %s failed its self-test; discarded", ver)
	}
	app := u.StateDir
	ext := filepath.Join(app, "extension")
	extPrev := u.dir("extension-prev")
	exe := filepath.Join(app, "bin", "qd-host.exe")
	exeOld := filepath.Join(app, "bin", "qd-host.old.exe")

	_ = os.RemoveAll(extPrev)
	if err := os.Rename(ext, extPrev); err != nil {
		return "", fmt.Errorf("cannot move the extension aside: %w", err)
	}
	if err := os.Rename(filepath.Join(stage, "extension"), ext); err != nil {
		_ = os.Rename(extPrev, ext)
		return "", fmt.Errorf("cannot move the new extension in: %w", err)
	}
	undoExt := func() {
		_ = os.RemoveAll(ext)
		_ = os.Rename(extPrev, ext)
	}
	_ = os.Remove(exeOld)
	if err := os.Rename(exe, exeOld); err != nil {
		undoExt()
		return "", fmt.Errorf("cannot move qd-host.exe aside: %w", err)
	}
	if err := copyFile(newExe, exe); err != nil {
		_ = os.Remove(exe)
		_ = os.Rename(exeOld, exe)
		undoExt()
		return "", fmt.Errorf("cannot install the new qd-host.exe: %w", err)
	}
	if v, err := u.SelfTest(exe); err != nil || !sameVersion(v, ver) {
		_ = os.Remove(exe)
		_ = os.Rename(exeOld, exe)
		undoExt()
		return "", fmt.Errorf("new qd-host failed its self-test after install (%v); rolled back", err)
	}
	_ = os.WriteFile(filepath.Join(app, "VERSION"), []byte(ver+"\n"), 0o644)
	SetInstalledVersion(app, ver)
	_ = os.RemoveAll(stage)
	u.update(func(s *State) {
		s.HostStaged = ""
		s.HostApplied = ver
		s.HostPrevious = u.HostVersion
	})
	u.Logf("quick-download updated %s -> %s (previous host kept as %s, extension in %s)", u.HostVersion, ver, exeOld, extPrev)
	return ver, nil
}

// Rollback restores the previous host and extension after an update. The
// running host keeps running; the restored one starts next time.
func (u *Updater) Rollback() error {
	if !u.Installed() {
		return errors.New("not an installed copy")
	}
	app := u.StateDir
	exe := filepath.Join(app, "bin", "qd-host.exe")
	exeOld := filepath.Join(app, "bin", "qd-host.old.exe")
	ext := filepath.Join(app, "extension")
	extPrev := u.dir("extension-prev")
	if _, err := os.Stat(exeOld); err != nil {
		return errors.New("there is no previous version to go back to")
	}
	if _, err := os.Stat(extPrev); err != nil {
		return errors.New("the previous extension files are gone")
	}
	failed := exe + ".failed"
	_ = os.Remove(failed)
	if err := os.Rename(exe, failed); err != nil {
		return err
	}
	if err := os.Rename(exeOld, exe); err != nil {
		_ = os.Rename(failed, exe)
		return err
	}
	extFailed := u.dir("extension-failed")
	_ = os.RemoveAll(extFailed)
	if err := os.Rename(ext, extFailed); err != nil {
		return err
	}
	if err := os.Rename(extPrev, ext); err != nil {
		_ = os.Rename(extFailed, ext)
		return err
	}
	prev := u.Load().HostPrevious
	if prev != "" {
		_ = os.WriteFile(filepath.Join(app, "VERSION"), []byte(prev+"\n"), 0o644)
		SetInstalledVersion(app, prev)
	}
	u.update(func(s *State) { s.HostApplied = ""; s.HostStaged = "" })
	u.Logf("rolled back to the previous quick-download (%s)", prev)
	return nil
}

// InstalledExtensionVersion is the version of the extension files in the
// install folder, so a running extension can tell its files were updated.
func (u *Updater) InstalledExtensionVersion() string {
	if !u.Installed() {
		return ""
	}
	var m struct {
		Version string `json:"version"`
	}
	b, err := os.ReadFile(filepath.Join(u.StateDir, "extension", "manifest.json"))
	if err != nil || json.Unmarshal(b, &m) != nil {
		return ""
	}
	return m.Version
}

// ---------------------------------------------------------------- helpers

var numRe = regexp.MustCompile(`\d+`)

// Newer reports whether version a is newer than b. Both are dotted numbers
// ("2.0.1", "v2.0.1", "2026.11.23"); a "+build" or "-dev" suffix on b counts
// as that release.
func Newer(a, b string) bool {
	pa, pb := parts(a), parts(b)
	if len(pa) == 0 {
		return false
	}
	for i := 0; i < len(pa) || i < len(pb); i++ {
		var x, y int
		if i < len(pa) {
			x = pa[i]
		}
		if i < len(pb) {
			y = pb[i]
		}
		if x != y {
			return x > y
		}
	}
	return false
}

func parts(v string) []int {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	if i := strings.IndexAny(v, "+-"); i >= 0 {
		v = v[:i]
	}
	var out []int
	for _, p := range numRe.FindAllString(v, -1) {
		n, _ := strconv.Atoi(p)
		out = append(out, n)
	}
	return out
}

func sameVersion(reported, want string) bool {
	return !Newer(reported, want) && !Newer(want, reported) && len(parts(reported)) > 0
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// unzipTo extracts a zip, refusing any entry that would land outside dest.
func unzipTo(data []byte, dest string) error {
	zr, err := zip.NewReader(strings.NewReader(string(data)), int64(len(data)))
	if err != nil {
		return fmt.Errorf("bad zip: %w", err)
	}
	root, err := filepath.Abs(dest)
	if err != nil {
		return err
	}
	for _, f := range zr.File {
		name := filepath.FromSlash(strings.TrimPrefix(f.Name, "./"))
		if name == "" || name == "." {
			continue
		}
		target := filepath.Join(root, name)
		if !strings.HasPrefix(target, root+string(filepath.Separator)) {
			return fmt.Errorf("zip entry escapes the folder: %q", f.Name)
		}
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
		if err != nil {
			rc.Close()
			return err
		}
		_, err = io.Copy(out, io.LimitReader(rc, maxAssetBytes))
		rc.Close()
		if cerr := out.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func runSelfTest(exe string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "--self-test")
	hideWindow(cmd)
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	var r struct {
		Host    string `json:"host"`
		Version string `json:"version"`
	}
	if err := json.Unmarshal(out, &r); err != nil || r.Host != "qd-host" {
		return "", fmt.Errorf("unexpected self-test output %q", strings.TrimSpace(string(out)))
	}
	return r.Version, nil
}

func runYtDlpVersion(exe string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "--version")
	hideWindow(cmd)
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}
