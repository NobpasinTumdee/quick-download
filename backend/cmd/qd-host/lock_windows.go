package main

import (
	"errors"
	"os"
	"syscall"
	"time"
	"unsafe"
)

var (
	kernel32       = syscall.NewLazyDLL("kernel32.dll")
	procLockFileEx = kernel32.NewProc("LockFileEx")
)

const (
	lockfileExclusiveLock   = 0x2
	lockfileFailImmediately = 0x1
)

// errBusy means another host (another browser's) holds the engine.
var errBusy = errors.New("Quick Download is already in use by another browser window or profile")

// acquireLock takes an exclusive lock on path, retrying for up to wait. The
// lock belongs to the file handle, so Windows releases it when this process
// ends however it ends - there is no stale lock to clean up after a crash.
//
// The wait covers a normal hand-over: when the extension's worker restarts,
// the old host may still be shutting down while Chrome starts the new one.
func acquireLock(path string, wait time.Duration) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(wait)
	for {
		var ol syscall.Overlapped
		r, _, _ := procLockFileEx.Call(f.Fd(), lockfileExclusiveLock|lockfileFailImmediately, 0, 1, 0,
			uintptr(unsafe.Pointer(&ol)))
		if r != 0 {
			return f, nil
		}
		if time.Now().After(deadline) {
			f.Close()
			return nil, errBusy
		}
		time.Sleep(100 * time.Millisecond)
	}
}
