// Package server exposes the local control plane: a small JSON API, the
// WebSocket progress feed and the embedded GUI.
//
// Everything binds to 127.0.0.1 only. That alone protects nothing: any web
// page you visit can send requests to a loopback port, and the same-origin
// policy only stops it from READING the answer, not from causing side effects.
// See withGuard and mutating for what actually keeps other sites out.
package server

import (
	"encoding/json"
	"io/fs"
	"log"
	"mime"
	"net/http"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/quick-download/backend/internal/config"
	"github.com/quick-download/backend/internal/downloader"
)

// Server wires the manager, the hub and the static GUI together.
type Server struct {
	cfg *config.Config
	mgr *downloader.Manager
	hub *Hub
	web fs.FS
}

// New builds the server. web is the embedded GUI file system (may be nil).
func New(cfg *config.Config, mgr *downloader.Manager, hub *Hub, web fs.FS) *Server {
	return &Server{cfg: cfg, mgr: mgr, hub: hub, web: web}
}

// Handler returns the fully routed http.Handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("/api/health", s.handleHealth)
	mux.HandleFunc("/api/tools", s.handleTools)
	mux.HandleFunc("/api/downloads", s.handleDownloads)
	mux.HandleFunc("/api/enqueue", mutating(s.handleEnqueue))
	mux.HandleFunc("/api/cancel", mutating(s.handleCancel))
	mux.HandleFunc("/api/retry", mutating(s.handleRetry))
	mux.HandleFunc("/api/clear", mutating(s.handleClear))
	mux.HandleFunc("/api/reveal", mutating(s.handleReveal))
	mux.HandleFunc("/ws", s.handleWS)

	if s.web != nil {
		mux.Handle("/", http.FileServer(http.FS(s.web)))
	}
	return s.withGuard(mux)
}

// withGuard is the gate every request passes:
//
//   - a non-loopback Host header is refused, which defeats DNS rebinding;
//   - a browser Origin must be the dashboard itself or an extension page.
//     Browsers attach Origin to every cross-origin request that could change
//     anything (all POSTs, every CORS fetch, WebSocket upgrades), so a random
//     website is turned away before any handler runs;
//   - no CORS headers are ever sent, so another origin can neither pass a
//     preflight nor read a response.
//
// The host relay and other native clients send no Origin and are let through.
func (s *Server) withGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !hostAllowed(r.Host) {
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}
		if !originAllowed(r.Header.Get("Origin"), s.cfg.Port) {
			http.Error(w, "origin not allowed", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// hostAllowed accepts only the loopback names the server is reachable under.
// An empty Host (an HTTP/1.0 request) is refused: nothing we ship sends one.
func hostAllowed(hostport string) bool {
	host := hostport
	if i := strings.LastIndex(host, ":"); i > 0 && !strings.HasSuffix(host, "]") {
		host = host[:i]
	}
	switch strings.Trim(host, "[]") {
	case "127.0.0.1", "localhost", "::1":
		return true
	}
	return false
}

// mutating guards an endpoint that changes state.
//
// POST only, so an <img src> or a link cannot trigger it. A JSON body only,
// because that is the one thing a cross-origin page cannot send without a
// CORS preflight - and this server never approves one. Plain HTML forms and
// no-cors fetches are limited to text/plain, urlencoded and multipart bodies.
func mutating(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			writeErr(w, http.StatusMethodNotAllowed, "POST only")
			return
		}
		if ct, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || ct != "application/json" {
			writeErr(w, http.StatusUnsupportedMediaType, "Content-Type must be application/json")
			return
		}
		h(w, r)
	}
}

// ---------------------------------------------------------------------------
// JSON API
// ---------------------------------------------------------------------------

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status":      "ok",
		"version":     config.Version,
		"downloadDir": s.cfg.DownloadDir,
		"maxChunks":   s.cfg.MaxChunks,
		"toolsReady":  s.cfg.Tools().Ready(),
	})
}

// handleTools reports whether yt-dlp and ffmpeg are available. Resolution runs
// per request, so dropping the binaries into bin/ takes effect immediately.
func (s *Server) handleTools(w http.ResponseWriter, r *http.Request) {
	tools := s.cfg.Tools()
	writeJSON(w, http.StatusOK, map[string]any{
		"ytdlp":      tools.YtDlp,
		"ffmpeg":     tools.Ffmpeg,
		"ready":      tools.Ready(),
		"searchedIn": tools.SearchedIn,
	})
}

func (s *Server) handleDownloads(w http.ResponseWriter, r *http.Request) {
	// Polling fallback for clients that cannot use WebSockets.
	writeJSON(w, http.StatusOK, map[string]any{
		"type": "snapshot",
		"jobs": s.mgr.Snapshot(),
	})
}

func (s *Server) handleEnqueue(w http.ResponseWriter, r *http.Request) {
	var req downloader.Request
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	job, err := s.mgr.Enqueue(req)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "id": job.ID})
}

func (s *Server) handleCancel(w http.ResponseWriter, r *http.Request) {
	id := jobID(w, r)
	if !s.mgr.Cancel(id) {
		writeErr(w, http.StatusNotFound, "no such job")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleRetry(w http.ResponseWriter, r *http.Request) {
	job, err := s.mgr.Retry(jobID(w, r))
	if err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "id": job.ID})
}

func (s *Server) handleClear(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "removed": s.mgr.ClearFinished()})
}

// handleReveal opens the OS file manager on the finished file.
func (s *Server) handleReveal(w http.ResponseWriter, r *http.Request) {
	job, ok := s.mgr.Get(jobID(w, r))
	if !ok {
		writeErr(w, http.StatusNotFound, "no such job")
		return
	}
	path := job.Snapshot().Path
	if path == "" {
		writeErr(w, http.StatusBadRequest, "file not written yet")
		return
	}
	if err := reveal(path); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func reveal(path string) error {
	switch runtime.GOOS {
	case "windows":
		// explorer.exe exits with code 1 even on success, so ignore the error.
		_ = exec.Command("explorer.exe", "/select,"+filepath.Clean(path)).Start()
		return nil
	case "darwin":
		return exec.Command("open", "-R", path).Start()
	default:
		return exec.Command("xdg-open", filepath.Dir(path)).Start()
	}
}

func jobID(w http.ResponseWriter, r *http.Request) string {
	if id := r.URL.Query().Get("id"); id != "" {
		return id
	}
	var body struct {
		ID string `json:"id"`
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&body)
	return body.ID
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]any{"ok": false, "error": msg})
}

// ---------------------------------------------------------------------------
// WebSocket endpoint + hub
// ---------------------------------------------------------------------------

// handleWS needs no Origin check of its own: withGuard has already applied it,
// and that check is what stops any website from opening this socket.
func (s *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	conn, err := upgrade(w, r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	client := s.hub.add(conn)

	// Send the current state immediately so a fresh tab is never blank.
	if payload, err := json.Marshal(map[string]any{
		"type": "snapshot",
		"jobs": s.mgr.Snapshot(),
	}); err == nil {
		client.enqueue(payload)
	}

	go client.writeLoop()
	go client.readLoop(s.hub)
}

// originAllowed permits only the dashboard itself and the extension pages.
// An empty Origin (a native client, curl) is allowed; a random website is not.
func originAllowed(origin string, port int) bool {
	if origin == "" {
		return true
	}
	if strings.HasPrefix(origin, "chrome-extension://") ||
		strings.HasPrefix(origin, "moz-extension://") {
		return true
	}
	for _, host := range []string{"127.0.0.1", "localhost", "[::1]"} {
		if origin == "http://"+host+portSuffix(port) {
			return true
		}
	}
	return false
}

func portSuffix(port int) string {
	if port == 80 {
		return ""
	}
	return ":" + itoa(port)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [12]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

// Hub fans one message out to every connected GUI.
type Hub struct {
	mu      sync.RWMutex
	clients map[*client]struct{}
}

// NewHub creates an empty hub.
func NewHub() *Hub { return &Hub{clients: make(map[*client]struct{})} }

// Publish marshals v once and pushes it to all clients.
// It satisfies downloader.EventSink.
func (h *Hub) Publish(v any) {
	payload, err := json.Marshal(v)
	if err != nil {
		log.Printf("hub: marshal: %v", err)
		return
	}
	h.mu.RLock()
	clients := make([]*client, 0, len(h.clients))
	for c := range h.clients {
		clients = append(clients, c)
	}
	h.mu.RUnlock()

	for _, c := range clients {
		c.enqueue(payload)
	}
}

// Count reports how many GUIs are connected.
func (h *Hub) Count() int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.clients)
}

func (h *Hub) add(conn *wsConn) *client {
	c := &client{conn: conn, send: make(chan []byte, 32), done: make(chan struct{})}
	h.mu.Lock()
	h.clients[c] = struct{}{}
	h.mu.Unlock()
	return c
}

func (h *Hub) remove(c *client) {
	h.mu.Lock()
	if _, ok := h.clients[c]; ok {
		delete(h.clients, c)
		close(c.done)
	}
	h.mu.Unlock()
	_ = c.conn.close()
}

// client is one connected dashboard.
type client struct {
	conn *wsConn
	send chan []byte
	done chan struct{}
	once sync.Once
}

// enqueue never blocks: a dashboard that cannot keep up simply drops frames.
// Progress messages are absolute snapshots, so dropping one is harmless.
func (c *client) enqueue(payload []byte) {
	select {
	case c.send <- payload:
	default:
	}
}

func (c *client) writeLoop() {
	ping := time.NewTicker(30 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-c.done:
			return
		case payload := <-c.send:
			if err := c.conn.writeFrame(opText, payload); err != nil {
				c.shutdown()
				return
			}
		case <-ping.C:
			if err := c.conn.writeFrame(opPing, nil); err != nil {
				c.shutdown()
				return
			}
		}
	}
}

// readLoop drains incoming frames. The dashboard sends nothing meaningful, but
// we must answer pings and honour close frames to shut down cleanly.
func (c *client) readLoop(h *Hub) {
	defer h.remove(c)
	for {
		opcode, payload, err := c.conn.readFrame()
		if err != nil {
			return
		}
		switch opcode {
		case opClose:
			_ = c.conn.writeFrame(opClose, payload)
			return
		case opPing:
			_ = c.conn.writeFrame(opPong, payload)
		case opPong, opText, opBinary, opContinuation:
			// nothing to do
		}
	}
}

func (c *client) shutdown() {
	c.once.Do(func() { _ = c.conn.close() })
}
