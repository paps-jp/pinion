// SPDX-License-Identifier: MIT OR Apache-2.0

package plugin

import (
	"fmt"
	"os/exec"
	"sync"
	"syscall"
	"unsafe"
)

// On Windows a child process outlives its parent. Plugin processes are put
// in a job object that kills them when its last handle closes: the server's
// handle, held until the server process ends (or is killed).

var (
	kernel32                     = syscall.NewLazyDLL("kernel32.dll")
	procCreateJobObjectW         = kernel32.NewProc("CreateJobObjectW")
	procSetInformationJobObject  = kernel32.NewProc("SetInformationJobObject")
	procAssignProcessToJobObject = kernel32.NewProc("AssignProcessToJobObject")

	jobOnce sync.Once
	job     syscall.Handle
	jobErr  error
)

const (
	jobObjectExtendedLimitInformation = 9
	jobObjectLimitKillOnJobClose      = 0x2000
	processSetQuota                   = 0x0100
	processTerminate                  = 0x0001
)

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

type ioCounters struct {
	ReadOperationCount, WriteOperationCount, OtherOperationCount uint64
	ReadTransferCount, WriteTransferCount, OtherTransferCount    uint64
}

type jobExtendedLimits struct {
	Basic                 jobBasicLimits
	IO                    ioCounters
	ProcessMemoryLimit    uintptr
	JobMemoryLimit        uintptr
	PeakProcessMemoryUsed uintptr
	PeakJobMemoryUsed     uintptr
}

// pluginJob returns the job object of this process's plugins.
func pluginJob() (syscall.Handle, error) {
	jobOnce.Do(func() {
		h, _, err := procCreateJobObjectW.Call(0, 0)
		if h == 0 {
			jobErr = fmt.Errorf("CreateJobObject: %w", err)
			return
		}
		var info jobExtendedLimits
		info.Basic.LimitFlags = jobObjectLimitKillOnJobClose
		if ok, _, err := procSetInformationJobObject.Call(h, jobObjectExtendedLimitInformation,
			uintptr(unsafe.Pointer(&info)), unsafe.Sizeof(info)); ok == 0 {
			syscall.CloseHandle(syscall.Handle(h))
			jobErr = fmt.Errorf("SetInformationJobObject: %w", err)
			return
		}
		job = syscall.Handle(h) // kept open for the life of the process
	})
	return job, jobErr
}

// startProcess starts a plugin process that ends with this one.
func startProcess(cmd *exec.Cmd) error {
	if err := cmd.Start(); err != nil {
		return err
	}
	j, err := pluginJob()
	if err != nil {
		return nil // the plugin runs, but may outlive a server that is killed
	}
	h, err := syscall.OpenProcess(processSetQuota|processTerminate, false, uint32(cmd.Process.Pid))
	if err != nil {
		return nil
	}
	defer syscall.CloseHandle(h)
	_, _, _ = procAssignProcessToJobObject.Call(uintptr(j), uintptr(h))
	return nil
}
