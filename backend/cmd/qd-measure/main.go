//go:build windows

// qd-measure drives a real qd-host over Native Messaging against local test
// servers and reports what the host costs: memory and CPU while connected and
// idle, during a large direct download and during an HLS download (yt-dlp +
// ffmpeg), and whether it exits by itself when idle (zero processes).
//
//	go run ./cmd/qd-measure -size 1024 -ytdlp ..\build\stage\tools\yt-dlp\yt-dlp.exe -ffmpeg ..\bin\ffmpeg.exe
//
// Development tool only; nothing here ships.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/quick-download/backend/internal/nativemsg"
)

func main() {
	sizeMB := flag.Int("size", 1024, "size of the direct download in MiB")
	ytdlp := flag.String("ytdlp", "", "yt-dlp.exe for the HLS run (skipped if empty)")
	ffmpeg := flag.String("ffmpeg", "", "ffmpeg.exe that can encode H.264 (makes the HLS test stream)")
	hostFfmpeg := flag.String("host-ffmpeg", "", "ffmpeg.exe the host uses (default: -ffmpeg); pass the shipped LGPL build")
	idleWait := flag.Duration("idle", 30*time.Second, "QD_IDLE_EXIT for the host")
	flag.Parse()
	if *hostFfmpeg == "" {
		hostFfmpeg = ffmpeg
	}

	work, _ := os.MkdirTemp("", "qd-measure-")
	defer os.RemoveAll(work)
	exe := filepath.Join(work, "qd-host.exe")
	build := exec.Command("go", "build", "-ldflags", "-s -w -X main.version=0.0.0-measure", "-o", exe, "./cmd/qd-host")
	build.Env = append(os.Environ(), "GOOS=windows", "GOARCH=amd64")
	if out, err := build.CombinedOutput(); err != nil {
		fail("build: %v\n%s", err, out)
	}
	fi, _ := os.Stat(exe)
	// The first start of a freshly built exe is not typical (Windows reads the
	// whole new image once); measure from the second start, like real use.
	_ = exec.Command(exe, "--self-test").Run()
	fmt.Printf("qd-host.exe: %.1f MB\n", mb(fi.Size()))

	// A large file with Range support, generated on the fly (not held in memory).
	size := int64(*sizeMB) << 20
	direct := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		http.ServeContent(w, r, "big.mp4", time.Time{}, io.NewSectionReader(patternReader{}, 0, size))
	}))
	defer direct.Close()

	home, root := filepath.Join(work, "home"), filepath.Join(work, "Downloads")
	cmd := exec.Command(exe, "chrome-extension://measure/")
	cmd.Env = append(os.Environ(), "QD_HOME="+home, "QD_DEFAULT_ROOT="+root, "QD_IDLE_EXIT="+idleWait.String(),
		"QD_NO_UPDATES=1", "QD_NO_JS_RUNTIME=1")
	if *ytdlp != "" {
		cmd.Env = append(cmd.Env, "QD_YTDLP="+*ytdlp, "QD_FFMPEG="+*hostFfmpeg)
	}
	if os.Getenv("QD_MEASURE_STDERR") != "" {
		cmd.Stderr = os.Stderr // e.g. with GODEBUG=gctrace=1
	}
	stdin, _ := cmd.StdinPipe()
	stdout, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		fail("start: %v", err)
	}
	pid := cmd.Process.Pid
	exited := make(chan time.Time, 1)
	go func() { _ = cmd.Wait(); exited <- time.Now() }()

	h := &host{w: nativemsg.NewWriter(stdin), replies: map[string]chan map[string]any{}, snaps: make(chan []any, 4096)}
	go h.read(nativemsg.NewReader(stdout))

	start := time.Now()
	h.call("hello", nil)
	fmt.Printf("hello answered after %v\n", time.Since(start).Round(time.Millisecond))

	// 1. Connected and idle.
	time.Sleep(3 * time.Second)
	cpu0 := cpuTime(pid)
	time.Sleep(10 * time.Second)
	ws, priv := memory(pid)
	fmt.Printf("idle, port open: working set %.1f MB, private %.1f MB, CPU %v over 10 s\n", mb(ws), mb(priv), (cpuTime(pid) - cpu0).Round(time.Millisecond))

	// 2. Direct download.
	peak := &peakSampler{pid: pid}
	peak.start()
	cpu0 = cpuTime(pid)
	t0 := time.Now()
	id := h.enqueue(map[string]any{"url": direct.URL + "/big.mp4"})
	snap := h.wait(id)
	d := time.Since(t0)
	peak.stop()
	fmt.Printf("direct %d MiB: %s in %v (%.0f MB/s), peak working set %.1f MB, peak private %.1f MB, CPU %v\n",
		*sizeMB, snap["state"], d.Round(time.Millisecond), mb(size)/d.Seconds(), mb(peak.ws), mb(peak.priv), (cpuTime(pid) - cpu0).Round(time.Millisecond))
	if p, _ := snap["path"].(string); p != "" {
		if got, want := fileSHA(p), patternSHA(size); got != want {
			fail("downloaded file differs from the source")
		}
		fmt.Println("  file verified (SHA-256 matches the source)")
		_ = os.Remove(p)
	}

	// 3. HLS through yt-dlp + ffmpeg.
	if *ytdlp != "" {
		dir := filepath.Join(work, "hls")
		_ = os.MkdirAll(dir, 0o755)
		gen := exec.Command(*ffmpeg, "-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i", "testsrc2=duration=120:size=1280x720:rate=30",
			"-f", "lavfi", "-i", "sine=frequency=440:duration=120", "-c:v", "libx264", "-preset", "veryfast", "-g", "60", "-c:a", "aac", "-hls_time", "4",
			"-hls_playlist_type", "vod", "-hls_segment_filename", filepath.Join(dir, "s%03d.ts"), filepath.Join(dir, "index.m3u8"))
		if out, err := gen.CombinedOutput(); err != nil {
			fail("make HLS: %v %s", err, out)
		}
		var origins sync.Map
		hls := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			origins.Store(r.Header.Get("Origin"), true)
			http.FileServer(http.Dir(dir)).ServeHTTP(w, r)
		}))
		defer hls.Close()
		all := &peakSampler{pid: pid, children: true}
		all.start()
		t0 = time.Now()
		id = h.enqueue(map[string]any{"url": hls.URL + "/index.m3u8", "referrer": "https://player.example/watch/1", "userAgent": "Mozilla/5.0 measure", "title": "hls test"})
		snap = h.wait(id)
		all.stop()
		fmt.Printf("HLS 120 s 720p (%d segments): %s in %v; peak working set host %.1f MB, host+yt-dlp+ffmpeg %.1f MB\n",
			30, snap["state"], time.Since(t0).Round(time.Millisecond), mb(all.ws), mb(all.total))
		if snap["state"] != "completed" {
			fmt.Printf("  error: %v\n", snap["error"])
		}
		_, sawOrigin := origins.Load("https://player.example")
		fmt.Printf("  segment requests carried Origin https://player.example: %v\n", sawOrigin)
		if p, _ := snap["path"].(string); p != "" {
			out, _ := exec.Command(*ffmpeg, "-hide_banner", "-i", p).CombinedOutput()
			fmt.Printf("  output %s: video=%v audio=%v\n", filepath.Base(p), strings.Contains(string(out), "Video:"), strings.Contains(string(out), "Audio:"))
		}
	}

	// 4. Idle exit with the port still open, then zero processes.
	t0 = time.Now()
	select {
	case at := <-exited:
		fmt.Printf("idle exit: host left by itself %v after the last job (QD_IDLE_EXIT=%v)\n", at.Sub(t0).Round(time.Second), *idleWait)
	case <-time.After(*idleWait + time.Minute):
		fail("the host did not exit when idle")
	}
	if alive(pid) {
		fail("process %d still alive", pid)
	}
	n := countProcesses(filepath.Base(exe), exe)
	fmt.Printf("processes left running from this host: %d\n", n)
	_ = stdin.Close()
}

// ---------------------------------------------------------------- NM client

type host struct {
	w       *nativemsg.Writer
	mu      sync.Mutex
	seq     int
	replies map[string]chan map[string]any
	snaps   chan []any
}

func (h *host) read(r *nativemsg.Reader) {
	for {
		raw, err := r.ReadRaw()
		if err != nil {
			return
		}
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		if m["type"] == "result" {
			h.mu.Lock()
			ch := h.replies[fmt.Sprint(m["id"])]
			h.mu.Unlock()
			if ch != nil {
				ch <- m
			}
		} else if m["event"] == "snapshot" {
			data, _ := m["data"].(map[string]any)
			jobs, _ := data["jobs"].([]any)
			select {
			case h.snaps <- jobs:
			default:
			}
		}
	}
}

func (h *host) call(typ string, fields map[string]any) map[string]any {
	h.mu.Lock()
	h.seq++
	id := strconv.Itoa(h.seq)
	ch := make(chan map[string]any, 1)
	h.replies[id] = ch
	h.mu.Unlock()
	msg := map[string]any{"v": 1, "id": id, "type": typ}
	for k, v := range fields {
		msg[k] = v
	}
	if err := h.w.Write(msg); err != nil {
		fail("write: %v", err)
	}
	select {
	case r := <-ch:
		if r["ok"] != true {
			fail("%s: %v", typ, r["error"])
		}
		d, _ := r["data"].(map[string]any)
		return d
	case <-time.After(60 * time.Second):
		fail("%s: no reply", typ)
	}
	return nil
}

func (h *host) enqueue(req map[string]any) string {
	return fmt.Sprint(h.call("enqueue", map[string]any{"request": req})["jobId"])
}

func (h *host) wait(id string) map[string]any {
	deadline := time.After(30 * time.Minute)
	for {
		select {
		case jobs := <-h.snaps:
			for _, j := range jobs {
				m, _ := j.(map[string]any)
				if m["id"] == id {
					switch m["state"] {
					case "completed", "failed", "canceled":
						return m
					}
				}
			}
		case <-deadline:
			fail("job %s did not finish", id)
		}
	}
}

// ---------------------------------------------------------------- data

// patternReader is an endless deterministic byte stream.
type patternReader struct{}

func (patternReader) ReadAt(p []byte, off int64) (int, error) {
	for i := range p {
		x := uint64(off + int64(i))
		x ^= x >> 13
		x *= 0x9E3779B97F4A7C15
		p[i] = byte(x >> 56)
	}
	return len(p), nil
}

func patternSHA(size int64) string {
	h := sha256.New()
	_, _ = io.Copy(h, io.NewSectionReader(patternReader{}, 0, size))
	return hex.EncodeToString(h.Sum(nil))
}

func fileSHA(p string) string {
	f, err := os.Open(p)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := sha256.New()
	_, _ = io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil))
}

// ---------------------------------------------------------------- process stats

var (
	psapi                = syscall.NewLazyDLL("psapi.dll")
	getProcessMemoryInfo = psapi.NewProc("GetProcessMemoryInfo")
)

type memCounters struct {
	cb                         uint32
	pageFaultCount             uint32
	peakWorkingSetSize         uintptr
	workingSetSize             uintptr
	quotaPeakPagedPoolUsage    uintptr
	quotaPagedPoolUsage        uintptr
	quotaPeakNonPagedPoolUsage uintptr
	quotaNonPagedPoolUsage     uintptr
	pagefileUsage              uintptr
	peakPagefileUsage          uintptr
	privateUsage               uintptr
}

const processQueryLimited = 0x1000

func memory(pid int) (ws, private int64) {
	h, err := syscall.OpenProcess(processQueryLimited, false, uint32(pid))
	if err != nil {
		return 0, 0
	}
	defer syscall.CloseHandle(h)
	var c memCounters
	c.cb = uint32(unsafe.Sizeof(c))
	if r, _, _ := getProcessMemoryInfo.Call(uintptr(h), uintptr(unsafe.Pointer(&c)), uintptr(c.cb)); r == 0 {
		return 0, 0
	}
	return int64(c.workingSetSize), int64(c.privateUsage)
}

func cpuTime(pid int) time.Duration {
	h, err := syscall.OpenProcess(processQueryLimited, false, uint32(pid))
	if err != nil {
		return 0
	}
	defer syscall.CloseHandle(h)
	var c, e, k, u syscall.Filetime
	if syscall.GetProcessTimes(h, &c, &e, &k, &u) != nil {
		return 0
	}
	// Kernel and user times are durations in 100 ns units (not dates).
	ticks := func(t syscall.Filetime) int64 { return int64(t.HighDateTime)<<32 | int64(t.LowDateTime) }
	return time.Duration((ticks(k) + ticks(u)) * 100)
}

func alive(pid int) bool {
	h, err := syscall.OpenProcess(processQueryLimited, false, uint32(pid))
	if err != nil {
		return false
	}
	defer syscall.CloseHandle(h)
	var code uint32
	return syscall.GetExitCodeProcess(h, &code) == nil && code == 259 // STILL_ACTIVE
}

// childPIDs lists yt-dlp/ffmpeg processes whose parent chain leads to pid.
func childPIDs(pid int) []int {
	out, _ := exec.Command("powershell", "-NoProfile", "-Command",
		"Get-CimInstance Win32_Process | Select-Object ProcessId,ParentProcessId | ConvertTo-Json -Compress").Output()
	var rows []struct{ ProcessId, ParentProcessId int }
	_ = json.Unmarshal(out, &rows)
	parent := map[int]int{}
	for _, r := range rows {
		parent[r.ProcessId] = r.ParentProcessId
	}
	var kids []int
	for p := range parent {
		for q, depth := parent[p], 0; q != 0 && depth < 8; q, depth = parent[q], depth+1 {
			if q == pid {
				kids = append(kids, p)
				break
			}
		}
	}
	return kids
}

func countProcesses(image, path string) int {
	out, _ := exec.Command("powershell", "-NoProfile", "-Command",
		fmt.Sprintf("@(Get-CimInstance Win32_Process -Filter \"Name='%s'\" | Where-Object { $_.ExecutablePath -eq '%s' }).Count", image, path)).Output()
	n, _ := strconv.Atoi(strings.TrimSpace(string(out)))
	return n
}

type peakSampler struct {
	pid      int
	children bool
	ws, priv int64
	total    int64
	done     chan struct{}
	wg       sync.WaitGroup
}

func (s *peakSampler) start() {
	s.done = make(chan struct{})
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		kids := []int{}
		tick := time.NewTicker(200 * time.Millisecond)
		defer tick.Stop()
		for i := 0; ; i++ {
			ws, priv := memory(s.pid)
			s.ws, s.priv = max(s.ws, ws), max(s.priv, priv)
			if s.children {
				if i%10 == 0 {
					kids = childPIDs(s.pid)
				}
				sum := ws
				for _, k := range kids {
					w, _ := memory(k)
					sum += w
				}
				s.total = max(s.total, sum)
			}
			select {
			case <-s.done:
				return
			case <-tick.C:
			}
		}
	}()
}

func (s *peakSampler) stop() { close(s.done); s.wg.Wait() }

func mb(n int64) float64 { return float64(n) / (1 << 20) }

func fail(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "FAIL: "+format+"\n", args...)
	os.Exit(1)
}
