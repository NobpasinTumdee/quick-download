// Package jsruntime provides the JavaScript runtime yt-dlp needs for YouTube.
//
// Current yt-dlp solves YouTube's player challenges with an external
// JavaScript runtime (its "EJS" scripts ship inside yt-dlp.exe; Deno runs
// them). Without one, yt-dlp warns that formats may be missing. Deno is about
// 100 MB unpacked, so it is not bundled: the first YouTube download fetches
// the pinned zip, checks its SHA-256 against deno.lock.json (which must equal
// the "deno" entry of tools/tools.lock.json), and unpacks deno.exe into
// <tools>\deno. A failure only means YouTube works the way it does today,
// without the runtime.
package jsruntime

import (
	"archive/zip"
	"bytes"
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
	"path/filepath"
	"strings"
	"sync"
	"time"
)

//go:embed deno.lock.json
var pinJSON []byte

// Pin is the Deno build this host accepts.
type Pin struct {
	Version string `json:"version"`
	URL     string `json:"url"`
	SHA256  string `json:"sha256"`
}

// DefaultPin is the embedded pin.
func DefaultPin() Pin {
	var p Pin
	if err := json.Unmarshal(pinJSON, &p); err != nil || p.URL == "" || len(p.SHA256) != 64 {
		panic("jsruntime: bad embedded deno.lock.json")
	}
	return p
}

const maxZip = 200 << 20

// Provider finds or fetches Deno. Safe for concurrent use: concurrent
// callers share one download.
type Provider struct {
	ToolsDir string
	Pin      Pin
	Client   *http.Client
	Logf     func(string, ...any)

	mu       sync.Mutex
	failedAt time.Time
}

// New returns a provider for <toolsDir>\deno with the embedded pin.
func New(toolsDir string) *Provider {
	return &Provider{
		ToolsDir: toolsDir,
		Pin:      DefaultPin(),
		Client:   &http.Client{Timeout: 10 * time.Minute},
		Logf:     func(string, ...any) {},
	}
}

func (p *Provider) dir() string    { return filepath.Join(p.ToolsDir, "deno") }
func (p *Provider) exe() string    { return filepath.Join(p.dir(), "deno.exe") }
func (p *Provider) marker() string { return filepath.Join(p.dir(), "VERSION") }

// Installed returns deno.exe when the pinned version is already in place.
func (p *Provider) Installed() string {
	b, err := os.ReadFile(p.marker())
	if err != nil || strings.TrimSpace(string(b)) != p.Pin.Version {
		return ""
	}
	if fi, err := os.Stat(p.exe()); err != nil || fi.Size() == 0 {
		return ""
	}
	return p.exe()
}

// Ensure returns deno.exe, downloading it first if needed. After a failure
// it does not try again for ten minutes (each YouTube job would otherwise pay
// for another attempt).
func (p *Provider) Ensure(ctx context.Context) (string, error) {
	if exe := p.Installed(); exe != "" {
		return exe, nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if exe := p.Installed(); exe != "" {
		return exe, nil
	}
	if !p.failedAt.IsZero() && time.Since(p.failedAt) < 10*time.Minute {
		return "", errors.New("the JavaScript runtime download failed recently; not retrying yet")
	}
	exe, err := p.install(ctx)
	if err != nil {
		p.failedAt = time.Now()
		return "", err
	}
	p.failedAt = time.Time{}
	return exe, nil
}

func (p *Provider) install(ctx context.Context) (string, error) {
	p.Logf("downloading the JavaScript runtime for YouTube: Deno %s (one time)", p.Pin.Version)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.Pin.URL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "quick-download")
	resp, err := p.Client.Do(req)
	if err != nil {
		return "", fmt.Errorf("deno download: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("deno download: %s", resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxZip+1))
	if err != nil {
		return "", fmt.Errorf("deno download: %w", err)
	}
	if len(data) > maxZip {
		return "", errors.New("deno download: larger than expected")
	}
	sum := sha256.Sum256(data)
	if got := hex.EncodeToString(sum[:]); !strings.EqualFold(got, p.Pin.SHA256) {
		return "", fmt.Errorf("deno download: SHA-256 %s does not match the pinned %s; not installed", got, p.Pin.SHA256)
	}

	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", fmt.Errorf("deno zip: %w", err)
	}
	var exe *zip.File
	for _, f := range zr.File {
		if strings.EqualFold(f.Name, "deno.exe") {
			exe = f
		}
	}
	if exe == nil {
		return "", errors.New("deno zip has no deno.exe")
	}

	tmp := p.dir() + ".tmp"
	_ = os.RemoveAll(tmp)
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		return "", err
	}
	if err := extract(exe, filepath.Join(tmp, "deno.exe")); err != nil {
		_ = os.RemoveAll(tmp)
		return "", err
	}
	if err := os.WriteFile(filepath.Join(tmp, "VERSION"), []byte(p.Pin.Version+"\n"), 0o644); err != nil {
		_ = os.RemoveAll(tmp)
		return "", err
	}
	_ = os.RemoveAll(p.dir())
	if err := os.Rename(tmp, p.dir()); err != nil {
		_ = os.RemoveAll(tmp)
		return "", err
	}
	p.Logf("Deno %s installed in %s", p.Pin.Version, p.dir())
	return p.exe(), nil
}

func extract(f *zip.File, dst string) error {
	rc, err := f.Open()
	if err != nil {
		return err
	}
	defer rc.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, io.LimitReader(rc, 2*maxZip)); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
