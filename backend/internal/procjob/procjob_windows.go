// Package procjob ties the lifetime of every child process to the host.
//
// The lifecycle spike showed that Chrome and Edge start a native host through
// cmd.exe without a job object, and that a child the host started (yt-dlp,
// and the ffmpeg it starts) keeps running after the host is gone. So the host
// puts itself in its own job object with KILL_ON_JOB_CLOSE: children inherit
// the job, and when the host exits - cleanly, by crash or by Task Manager -
// Windows closes the last handle and terminates everything left in it.
package procjob

import (
	"fmt"
	"syscall"
	"unsafe"
)

var (
	kernel32                     = syscall.NewLazyDLL("kernel32.dll")
	procCreateJobObject          = kernel32.NewProc("CreateJobObjectW")
	procSetInformationJobObject  = kernel32.NewProc("SetInformationJobObject")
	procAssignProcessToJobObject = kernel32.NewProc("AssignProcessToJobObject")
)

const (
	jobObjectExtendedLimitInformation = 9
	limitKillOnJobClose               = 0x2000
)

type basicLimits struct {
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

type extendedLimits struct {
	Basic                 basicLimits
	IoInfo                [6]uint64
	ProcessMemoryLimit    uintptr
	JobMemoryLimit        uintptr
	PeakProcessMemoryUsed uintptr
	PeakJobMemoryUsed     uintptr
}

// handle is deliberately never closed: closing it is what kills the job, and
// that must happen exactly when this process ends.
var handle syscall.Handle

// KillChildrenWithMe places the current process in a new kill-on-close job.
// Every process started afterwards inherits it.
func KillChildrenWithMe() error {
	h, _, err := procCreateJobObject.Call(0, 0)
	if h == 0 {
		return fmt.Errorf("CreateJobObject: %w", err)
	}
	info := extendedLimits{Basic: basicLimits{LimitFlags: limitKillOnJobClose}}
	if r, _, err := procSetInformationJobObject.Call(h, jobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), unsafe.Sizeof(info)); r == 0 {
		syscall.CloseHandle(syscall.Handle(h))
		return fmt.Errorf("SetInformationJobObject: %w", err)
	}
	self, _ := syscall.GetCurrentProcess()
	if r, _, err := procAssignProcessToJobObject.Call(h, uintptr(self)); r == 0 {
		syscall.CloseHandle(syscall.Handle(h))
		return fmt.Errorf("AssignProcessToJobObject: %w", err)
	}
	handle = syscall.Handle(h)
	return nil
}
