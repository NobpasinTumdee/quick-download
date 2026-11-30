package main

import (
	"os"
	"path/filepath"
	"syscall"
	"unsafe"
)

var (
	shell32                  = syscall.NewLazyDLL("shell32.dll")
	ole32                    = syscall.NewLazyDLL("ole32.dll")
	procSHGetKnownFolderPath = shell32.NewProc("SHGetKnownFolderPath")
	procCoTaskMemFree        = ole32.NewProc("CoTaskMemFree")
)

// folderIDDownloads is FOLDERID_Downloads {374DE290-123F-4565-9164-39C4925E467B}.
var folderIDDownloads = syscall.GUID{
	Data1: 0x374DE290, Data2: 0x123F, Data3: 0x4565,
	Data4: [8]byte{0x91, 0x64, 0x39, 0xC4, 0x92, 0x5E, 0x46, 0x7B},
}

// downloadsFolder is the user's real Downloads folder, which may have been
// moved to another drive; %USERPROFILE%\Downloads is only the fallback.
func downloadsFolder() string {
	var p *uint16
	if r, _, _ := procSHGetKnownFolderPath.Call(uintptr(unsafe.Pointer(&folderIDDownloads)), 0, 0,
		uintptr(unsafe.Pointer(&p))); r == 0 && p != nil {
		defer procCoTaskMemFree.Call(uintptr(unsafe.Pointer(p)))
		if s := syscall.UTF16ToString((*[1 << 15]uint16)(unsafe.Pointer(p))[:]); s != "" {
			return s
		}
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "Downloads")
}

// stateDir is %LOCALAPPDATA%\QuickDownload, or QD_HOME when set (tests).
func stateDir() string {
	if v := os.Getenv("QD_HOME"); v != "" {
		return v
	}
	base, err := os.UserCacheDir() // %LOCALAPPDATA% on Windows
	if err != nil {
		base = os.TempDir()
	}
	return filepath.Join(base, "QuickDownload")
}

// defaultRoot is the folder approved out of the box.
func defaultRoot() string {
	if v := os.Getenv("QD_DEFAULT_ROOT"); v != "" {
		return v
	}
	return filepath.Join(downloadsFolder(), "QuickDownload")
}
