package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/quick-download/backend/internal/config"
	"github.com/quick-download/backend/internal/downloader"
)

// newTestHandler builds the real routed handler around a manager whose worker
// pool is never started, so an accepted job just sits in the queue.
func newTestHandler(t *testing.T) http.Handler {
	t.Helper()
	dir := t.TempDir()
	cfg := &config.Config{
		Host:              "127.0.0.1",
		Port:              9090,
		DownloadDir:       dir,
		TempDir:           dir,
		LogDir:            dir,
		MaxChunks:         4,
		MinChunkSize:      1 << 20,
		MaxConcurrentJobs: 1,
	}
	hub := NewHub()
	return New(cfg, downloader.NewManager(cfg, hub), hub, nil).Handler()
}

type apiCall struct {
	method, path, host, origin, contentType, body string
}

func (c apiCall) do(h http.Handler) *httptest.ResponseRecorder {
	req := httptest.NewRequest(c.method, c.path, strings.NewReader(c.body))
	req.Host = c.host
	if c.origin != "" {
		req.Header.Set("Origin", c.origin)
	}
	if c.contentType != "" {
		req.Header.Set("Content-Type", c.contentType)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

const enqueueBody = `{"url":"https://example.com/clip.mp4"}`

// TestGuardBlocksCrossSiteRequests covers the attack this guard exists for: a
// web page the user happens to visit driving the local engine.
func TestGuardBlocksCrossSiteRequests(t *testing.T) {
	h := newTestHandler(t)
	cases := []struct {
		name string
		call apiCall
		want int
	}{
		{"cross-site JSON enqueue", apiCall{"POST", "/api/enqueue", "127.0.0.1:9090", "https://evil.example", "application/json", enqueueBody}, http.StatusForbidden},
		{"cross-site simple text/plain enqueue", apiCall{"POST", "/api/enqueue", "127.0.0.1:9090", "https://evil.example", "text/plain", enqueueBody}, http.StatusForbidden},
		{"cross-site form post", apiCall{"POST", "/api/clear", "127.0.0.1:9090", "null", "application/x-www-form-urlencoded", "a=b"}, http.StatusForbidden},
		{"cross-site preflight", apiCall{"OPTIONS", "/api/enqueue", "127.0.0.1:9090", "https://evil.example", "", ""}, http.StatusForbidden},
		{"cross-site snapshot read", apiCall{"GET", "/api/downloads", "127.0.0.1:9090", "https://evil.example", "", ""}, http.StatusForbidden},
		{"GET cannot cancel (img src)", apiCall{"GET", "/api/cancel?id=x", "127.0.0.1:9090", "", "", ""}, http.StatusMethodNotAllowed},
		{"text/plain without origin", apiCall{"POST", "/api/enqueue", "127.0.0.1:9090", "", "text/plain", enqueueBody}, http.StatusUnsupportedMediaType},
		{"rebinding host", apiCall{"POST", "/api/enqueue", "evil.example:9090", "", "application/json", enqueueBody}, http.StatusForbidden},
		{"empty host", apiCall{"GET", "/api/health", "", "", "", ""}, http.StatusForbidden},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := tc.call.do(h)
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d (body %q)", rec.Code, tc.want, rec.Body.String())
			}
			if v := rec.Header().Get("Access-Control-Allow-Origin"); v != "" {
				t.Fatalf("CORS header leaked: %q", v)
			}
		})
	}
}

// TestGuardAllowsOwnClients makes sure the lock did not shut out the clients
// that are supposed to get in.
func TestGuardAllowsOwnClients(t *testing.T) {
	h := newTestHandler(t)
	cases := []struct {
		name string
		call apiCall
		want int
	}{
		{"host relay (no Origin)", apiCall{"POST", "/api/enqueue", "127.0.0.1:9090", "", "application/json", enqueueBody}, http.StatusAccepted},
		{"dashboard", apiCall{"POST", "/api/enqueue", "127.0.0.1:9090", "http://127.0.0.1:9090", "application/json; charset=utf-8", enqueueBody}, http.StatusAccepted},
		{"dashboard via localhost", apiCall{"POST", "/api/clear", "localhost:9090", "http://localhost:9090", "application/json", "{}"}, http.StatusOK},
		{"ipv6 loopback", apiCall{"GET", "/api/health", "[::1]:9090", "", "", ""}, http.StatusOK},
		{"extension page", apiCall{"GET", "/api/downloads", "127.0.0.1:9090", "chrome-extension://abcdefghijklmnopabcdefghijklmnop", "", ""}, http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if rec := tc.call.do(h); rec.Code != tc.want {
				t.Fatalf("status = %d, want %d (body %q)", rec.Code, tc.want, rec.Body.String())
			}
		})
	}
}

func TestHostAllowed(t *testing.T) {
	for _, h := range []string{"127.0.0.1", "127.0.0.1:9090", "localhost:9090", "[::1]:9090", "[::1]"} {
		if !hostAllowed(h) {
			t.Errorf("%q should be allowed", h)
		}
	}
	for _, h := range []string{"", "evil.example", "127.0.0.1.evil.example:9090", "0.0.0.0:9090", "[::2]:9090"} {
		if hostAllowed(h) {
			t.Errorf("%q should be refused", h)
		}
	}
}
