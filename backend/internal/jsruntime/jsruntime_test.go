package jsruntime

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func fakeZip(t *testing.T) []byte {
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	f, _ := w.Create("deno.exe")
	f.Write([]byte("MZ fake deno"))
	w.Close()
	return buf.Bytes()
}

func serve(t *testing.T, body []byte, hits *atomic.Int32) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func provider(t *testing.T, url, sha string) *Provider {
	p := New(t.TempDir())
	p.Pin = Pin{Version: "9.9.9", URL: url, SHA256: sha}
	p.Logf = t.Logf
	return p
}

func TestEnsureDownloadsVerifiesAndCaches(t *testing.T) {
	z := fakeZip(t)
	sum := sha256.Sum256(z)
	var hits atomic.Int32
	srv := serve(t, z, &hits)
	p := provider(t, srv.URL+"/deno.zip", hex.EncodeToString(sum[:]))

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ { // concurrent YouTube jobs share one download
		wg.Add(1)
		go func() {
			defer wg.Done()
			exe, err := p.Ensure(context.Background())
			if err != nil || filepath.Base(exe) != "deno.exe" {
				t.Errorf("Ensure: %q %v", exe, err)
			}
		}()
	}
	wg.Wait()
	if hits.Load() != 1 {
		t.Fatalf("downloaded %d times", hits.Load())
	}
	if b, _ := os.ReadFile(p.exe()); string(b) != "MZ fake deno" {
		t.Fatal("deno.exe content")
	}
	if p.Installed() == "" {
		t.Fatal("not reported as installed")
	}
	// A different pin means the installed copy no longer counts.
	p.Pin.Version = "10.0.0"
	if p.Installed() != "" {
		t.Fatal("an old version counted as installed")
	}
}

func TestHashMismatchInstallsNothing(t *testing.T) {
	var hits atomic.Int32
	srv := serve(t, fakeZip(t), &hits)
	p := provider(t, srv.URL+"/deno.zip", strings.Repeat("0", 64))
	if _, err := p.Ensure(context.Background()); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("err %v", err)
	}
	if _, err := os.Stat(p.dir()); !os.IsNotExist(err) {
		t.Fatal("something was installed")
	}
	// And it backs off instead of downloading again for every job.
	if _, err := p.Ensure(context.Background()); err == nil || hits.Load() != 1 {
		t.Fatalf("retried at once (%d downloads, %v)", hits.Load(), err)
	}
}

func TestEmbeddedPinMatchesToolsLock(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "tools", "tools.lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	var lock struct {
		Tools map[string]Pin `json:"tools"`
	}
	if err := json.Unmarshal(b, &lock); err != nil {
		t.Fatal(err)
	}
	if got, want := DefaultPin(), lock.Tools["deno"]; got != want {
		t.Fatalf("backend/internal/jsruntime/deno.lock.json %+v differs from tools.lock.json %+v", got, want)
	}
}
