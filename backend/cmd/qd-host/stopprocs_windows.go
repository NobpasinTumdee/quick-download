package main

import (
	"os"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// stopProcessesUnder terminates every process (other than this one) whose
// executable lies in base\bin or base\tools - qd-host, and the yt-dlp,
// ffmpeg and Deno it started - and waits up to wait for them to be gone.
// Processes of other installations or other programs are never touched, nor
// anything else in base: the uninstaller itself runs from base\unins000.exe.
func stopProcessesUnder(base string, wait time.Duration) int {
	root := strings.ToLower(filepath.Clean(base)) + `\`
	prefixes := []string{root + `bin\`, root + `tools\`}
	ours := func(image string) bool {
		image = strings.ToLower(image)
		for _, p := range prefixes {
			if strings.HasPrefix(image, p) {
				return true
			}
		}
		return false
	}
	self := uint32(os.Getpid())
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return 0
	}
	defer windows.CloseHandle(snap)

	var handles []windows.Handle
	var e windows.ProcessEntry32
	e.Size = uint32(unsafe.Sizeof(e))
	for err = windows.Process32First(snap, &e); err == nil; err = windows.Process32Next(snap, &e) {
		if e.ProcessID == self || e.ProcessID == 0 {
			continue
		}
		h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.PROCESS_TERMINATE|windows.SYNCHRONIZE, false, e.ProcessID)
		if err != nil {
			continue
		}
		buf := make([]uint16, windows.MAX_LONG_PATH)
		n := uint32(len(buf))
		if windows.QueryFullProcessImageName(h, 0, &buf[0], &n) != nil ||
			!ours(windows.UTF16ToString(buf[:n])) {
			windows.CloseHandle(h)
			continue
		}
		if windows.TerminateProcess(h, 1) == nil {
			handles = append(handles, h)
		} else {
			windows.CloseHandle(h)
		}
	}
	deadline := time.Now().Add(wait)
	for _, h := range handles {
		ms := uint32(max(0, time.Until(deadline).Milliseconds()))
		_, _ = windows.WaitForSingleObject(h, ms)
		windows.CloseHandle(h)
	}
	return len(handles)
}
