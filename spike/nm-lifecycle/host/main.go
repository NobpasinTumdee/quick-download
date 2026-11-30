// Command spike-host is a throwaway Native Messaging host that records, with
// timestamps, what Chrome does to it. It answers two questions for the v2
// design:
//
//	(a) does an open connectNative port keep the extension's service worker
//	    alive, with no other traffic?
//	(b) what happens to the host - and to a child it started - when the port
//	    closes or Chrome exits?
//
// Everything goes to lifecycle.log next to the executable. After stdin closes
// the host keeps logging a heartbeat for 90 s: if those lines stop early, the
// process was killed rather than allowed to exit.
package main

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

var (
	logMu   sync.Mutex
	logFile *os.File
	tag     string
)

func logf(format string, args ...any) {
	logMu.Lock()
	defer logMu.Unlock()
	line := fmt.Sprintf("%s [%s] %s\n", time.Now().Format("15:04:05.000"), tag, fmt.Sprintf(format, args...))
	_, _ = logFile.WriteString(line)
}

func main() {
	exe, _ := os.Executable()
	dir := filepath.Dir(exe)
	var err error
	logFile, err = os.OpenFile(filepath.Join(dir, "lifecycle.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		os.Exit(1)
	}

	if len(os.Args) > 1 && os.Args[1] == "--child" {
		runChild()
		return
	}

	tag = "host " + strconv.Itoa(os.Getpid())
	ppid, pname := parentProcess()
	inJob, flags := jobInfo()
	logf("START argv=%q ppid=%d parent=%s inJob=%v jobLimitFlags=0x%x killOnJobClose=%v breakawayOK=%v silentBreakawayOK=%v",
		os.Args[1:], ppid, pname, inJob, flags, flags&0x2000 != 0, flags&0x800 != 0, flags&0x1000 != 0)

	child := exec.Command(exe, "--child")
	if err := child.Start(); err != nil {
		logf("child start failed: %v", err)
	} else {
		logf("spawned child pid=%d (inherits our job, like yt-dlp would)", child.Process.Pid)
	}

	out := &writer{w: os.Stdout}
	eof := make(chan struct{})
	go readLoop(eof)

	silent, then := scenario(dir)
	logf("scenario: stay silent %v, then %q", silent, then)
	scenarioTimer := time.After(silent)

	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	connectedAt := time.Now()
	for {
		select {
		case <-heartbeat.C:
			logf("alive, connected for %v", time.Since(connectedAt).Round(time.Second))
		case <-scenarioTimer:
			if then != "" && then != "none" {
				logf("scenario: asking the worker to report, then %q", then)
				out.send(map[string]string{"cmd": "report"})
				time.Sleep(500 * time.Millisecond)
				out.send(map[string]string{"cmd": then})
			}
		case <-eof:
			logf("stdin EOF after %v connected - port closed", time.Since(connectedAt).Round(time.Millisecond))
			for i := 1; i <= 90; i++ {
				time.Sleep(time.Second)
				if i%5 == 0 || i <= 3 {
					logf("still alive %ds after EOF", i)
				}
			}
			logf("EXIT normally after 90 s grace")
			return
		}
	}
}

// runChild stands in for a yt-dlp/ffmpeg process: it only logs that it lives.
func runChild() {
	tag = "child " + strconv.Itoa(os.Getpid())
	ppid, _ := parentProcess()
	logf("child START ppid=%d", ppid)
	for i := 1; i <= 15*60/5; i++ {
		time.Sleep(5 * time.Second)
		logf("child alive %ds", i*5)
	}
	logf("child EXIT normally")
}

func readLoop(eof chan<- struct{}) {
	br := bufio.NewReader(os.Stdin)
	for {
		var hdr [4]byte
		if _, err := io.ReadFull(br, hdr[:]); err != nil {
			logf("read header: %v", err)
			close(eof)
			return
		}
		n := binary.LittleEndian.Uint32(hdr[:])
		buf := make([]byte, n)
		if _, err := io.ReadFull(br, buf); err != nil {
			logf("read body: %v", err)
			close(eof)
			return
		}
		logf("recv %s", buf)
	}
}

type writer struct {
	mu sync.Mutex
	w  io.Writer
}

func (w *writer) send(v any) {
	payload, _ := json.Marshal(v)
	frame := make([]byte, 4, 4+len(payload))
	binary.LittleEndian.PutUint32(frame, uint32(len(payload)))
	frame = append(frame, payload...)
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, err := w.w.Write(frame); err != nil {
		logf("send failed: %v", err)
		return
	}
	logf("sent %s", payload)
}

// scenario reads "silent=<seconds> then=<cmd>" from scenario.txt.
func scenario(dir string) (time.Duration, string) {
	silent, then := 420*time.Second, "disconnect"
	raw, err := os.ReadFile(filepath.Join(dir, "scenario.txt"))
	if err != nil {
		return silent, then
	}
	for _, f := range strings.Fields(string(raw)) {
		k, v, _ := strings.Cut(f, "=")
		switch k {
		case "silent":
			if n, err := strconv.Atoi(v); err == nil {
				silent = time.Duration(n) * time.Second
			}
		case "then":
			then = v
		}
	}
	return silent, then
}

func parentProcess() (int, string) {
	snap, err := syscall.CreateToolhelp32Snapshot(syscall.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return 0, "?"
	}
	defer syscall.CloseHandle(snap)
	entries := map[uint32]syscall.ProcessEntry32{}
	var e syscall.ProcessEntry32
	e.Size = uint32(unsafe.Sizeof(e))
	for err = syscall.Process32First(snap, &e); err == nil; err = syscall.Process32Next(snap, &e) {
		entries[e.ProcessID] = e
	}
	self, ok := entries[uint32(os.Getpid())]
	if !ok {
		return 0, "?"
	}
	parent, ok := entries[self.ParentProcessID]
	if !ok {
		return int(self.ParentProcessID), "(exited)"
	}
	return int(self.ParentProcessID), syscall.UTF16ToString(parent.ExeFile[:])
}

var (
	kernel32                      = syscall.NewLazyDLL("kernel32.dll")
	procIsProcessInJob            = kernel32.NewProc("IsProcessInJob")
	procQueryInformationJobObject = kernel32.NewProc("QueryInformationJobObject")
)

// jobBasicLimits mirrors JOBOBJECT_BASIC_LIMIT_INFORMATION.
type jobBasicLimits struct {
	PerProcessUserTimeLimit int64
	PerJobUserTimeLimit     int64
	LimitFlags              uint32
	MinimumWorkingSetSize   uintptr
	MaximumWorkingSetSize   uintptr
	ActiveProcessLimit      uint32
	Affinity                uintptr
	PriorityClass           uint32
	SchedulingClass         uint32
}

// jobExtendedLimits mirrors JOBOBJECT_EXTENDED_LIMIT_INFORMATION.
type jobExtendedLimits struct {
	Basic                 jobBasicLimits
	IoInfo                [6]uint64
	ProcessMemoryLimit    uintptr
	JobMemoryLimit        uintptr
	PeakProcessMemoryUsed uintptr
	PeakJobMemoryUsed     uintptr
}

// jobInfo reports whether Chrome put us in a job object, and its limit flags
// (KILL_ON_JOB_CLOSE means everything in the job dies with Chrome).
func jobInfo() (bool, uint32) {
	self, _ := syscall.GetCurrentProcess()
	var in int32
	if r, _, _ := procIsProcessInJob.Call(uintptr(self), 0, uintptr(unsafe.Pointer(&in))); r == 0 || in == 0 {
		return false, 0
	}
	var info jobExtendedLimits
	const jobObjectExtendedLimitInformation = 9
	r, _, _ := procQueryInformationJobObject.Call(0, jobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), unsafe.Sizeof(info), 0)
	if r == 0 {
		return true, 0
	}
	return true, info.Basic.LimitFlags
}
