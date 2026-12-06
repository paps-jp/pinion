// SPDX-License-Identifier: MIT OR Apache-2.0

//go:build windows

package winsvc

import (
	"context"
	"errors"
	"os"
	"runtime"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

var (
	advapi32 = syscall.NewLazyDLL("advapi32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")

	procOpenSCManagerW                = advapi32.NewProc("OpenSCManagerW")
	procCreateServiceW                = advapi32.NewProc("CreateServiceW")
	procOpenServiceW                  = advapi32.NewProc("OpenServiceW")
	procDeleteService                 = advapi32.NewProc("DeleteService")
	procCloseServiceHandle            = advapi32.NewProc("CloseServiceHandle")
	procStartServiceW                 = advapi32.NewProc("StartServiceW")
	procControlService                = advapi32.NewProc("ControlService")
	procQueryServiceStatusEx          = advapi32.NewProc("QueryServiceStatusEx")
	procQueryServiceConfigW           = advapi32.NewProc("QueryServiceConfigW")
	procChangeServiceConfig2W         = advapi32.NewProc("ChangeServiceConfig2W")
	procStartServiceCtrlDispatcherW   = advapi32.NewProc("StartServiceCtrlDispatcherW")
	procRegisterServiceCtrlHandlerExW = advapi32.NewProc("RegisterServiceCtrlHandlerExW")
	procSetServiceStatus              = advapi32.NewProc("SetServiceStatus")
	procConvertStringSD               = advapi32.NewProc("ConvertStringSecurityDescriptorToSecurityDescriptorW")
	procGetSecurityDescriptorDacl     = advapi32.NewProc("GetSecurityDescriptorDacl")
	procSetNamedSecurityInfoW         = advapi32.NewProc("SetNamedSecurityInfoW")
	procLocalFree                     = kernel32.NewProc("LocalFree")
	procSetStdHandle                  = kernel32.NewProc("SetStdHandle")
)

const (
	scManagerConnect       = 0x0001
	scManagerCreateService = 0x0002

	serviceQueryConfig  = 0x0001
	serviceChangeConfig = 0x0002
	serviceQueryStatus  = 0x0004
	serviceStart        = 0x0010
	serviceStop         = 0x0020
	accessDelete        = 0x10000
	serviceAllAccess    = 0xF01FF

	serviceWin32OwnProcess = 0x10
	serviceAutoStart       = 2
	serviceDemandStart     = 3
	serviceErrorNormal     = 1

	stateStopped      = 1
	stateStartPending = 2
	stateStopPending  = 3
	stateRunning      = 4

	controlStop        = 1
	controlInterrogate = 4
	controlShutdown    = 5
	controlPreshutdown = 0x0F

	acceptStop        = 0x001
	acceptPreshutdown = 0x100

	configDescription    = 1
	configFailureActions = 2
	configFailureFlag    = 4

	scActionRestart = 1

	errServiceSpecific  syscall.Errno = 1066
	errNotImplemented   syscall.Errno = 120
	errInsufficientBuf  syscall.Errno = 122
	errNoController     syscall.Errno = 1063
	errServiceNotActive syscall.Errno = 1062
	errServiceNotExist  syscall.Errno = 1060
	errServiceExists    syscall.Errno = 1073
	errMarkedForDelete  syscall.Errno = 1072
	errAlreadyRunning   syscall.Errno = 1056
)

// Errors callers tell apart.
var (
	ErrNotInstalled = errServiceNotExist
	ErrExists       = errServiceExists
	ErrNotActive    = errServiceNotActive
	ErrRunning      = errAlreadyRunning
	ErrMarkedDelete = errMarkedForDelete
	ErrAccessDenied = syscall.ERROR_ACCESS_DENIED
	ErrNotAService  = errNoController
)

type serviceStatus struct {
	ServiceType             uint32
	CurrentState            uint32
	ControlsAccepted        uint32
	Win32ExitCode           uint32
	ServiceSpecificExitCode uint32
	CheckPoint              uint32
	WaitHint                uint32
}

type serviceStatusProcess struct {
	serviceStatus
	ProcessID    uint32
	ServiceFlags uint32
}

type queryServiceConfig struct {
	ServiceType      uint32
	StartType        uint32
	ErrorControl     uint32
	BinaryPathName   *uint16
	LoadOrderGroup   *uint16
	TagID            uint32
	Dependencies     *uint16
	ServiceStartName *uint16
	DisplayName      *uint16
}

type scAction struct {
	Type  uint32
	Delay uint32
}

type failureActions struct {
	ResetPeriod  uint32
	RebootMsg    *uint16
	Command      *uint16
	ActionsCount uint32
	Actions      *scAction
}

// call runs a Win32 function that returns zero on failure.
func call(p *syscall.LazyProc, args ...uintptr) (uintptr, error) {
	r, _, err := p.Call(args...)
	if r == 0 {
		if errno, ok := err.(syscall.Errno); ok && errno != 0 {
			return 0, errno
		}
		return 0, syscall.EINVAL
	}
	return r, nil
}

func u16(s string) *uint16 {
	p, err := syscall.UTF16PtrFromString(s)
	if err != nil {
		p, _ = syscall.UTF16PtrFromString("")
	}
	return p
}

func str(p *uint16) string {
	if p == nil {
		return ""
	}
	var b []uint16
	for q := unsafe.Pointer(p); *(*uint16)(q) != 0; q = unsafe.Add(q, 2) {
		b = append(b, *(*uint16)(q))
	}
	return syscall.UTF16ToString(b)
}

func closeHandle(h uintptr) { procCloseServiceHandle.Call(h) }

func openManager(access uintptr) (uintptr, error) {
	return call(procOpenSCManagerW, 0, 0, access)
}

func openService(name string, access uintptr) (m, h uintptr, err error) {
	if m, err = openManager(scManagerConnect); err != nil {
		return 0, 0, err
	}
	if h, err = call(procOpenServiceW, m, uintptr(unsafe.Pointer(u16(name))), access); err != nil {
		closeHandle(m)
		return 0, 0, err
	}
	return m, h, nil
}

// Config describes a service to install.
type Config struct {
	Name, DisplayName, Description string
	// Command is the whole command line the manager runs, the program
	// quoted.
	Command string
	// Manual leaves the service stopped at boot.
	Manual bool
}

// Install registers the service. It runs as LocalSystem, restarts after
// a failure (5 s, 5 s, then 30 s; the count resets after a day) and
// counts a non-zero exit as a failure.
func Install(c Config) error {
	m, err := openManager(scManagerConnect | scManagerCreateService)
	if err != nil {
		return err
	}
	defer closeHandle(m)
	start := uintptr(serviceAutoStart)
	if c.Manual {
		start = serviceDemandStart
	}
	h, err := call(procCreateServiceW, m,
		uintptr(unsafe.Pointer(u16(c.Name))), uintptr(unsafe.Pointer(u16(c.DisplayName))),
		serviceAllAccess, serviceWin32OwnProcess, start, serviceErrorNormal,
		uintptr(unsafe.Pointer(u16(c.Command))), 0, 0, 0, 0, 0)
	if err != nil {
		return err
	}
	defer closeHandle(h)
	desc := struct{ Description *uint16 }{u16(c.Description)}
	actions := [3]scAction{{scActionRestart, 5000}, {scActionRestart, 5000}, {scActionRestart, 30000}}
	fa := failureActions{ResetPeriod: 24 * 60 * 60, ActionsCount: uint32(len(actions)), Actions: &actions[0]}
	flag := struct{ OnNonCrashFailures int32 }{1}
	_, err = call(procChangeServiceConfig2W, h, configDescription, uintptr(unsafe.Pointer(&desc)))
	if err == nil {
		_, err = call(procChangeServiceConfig2W, h, configFailureActions, uintptr(unsafe.Pointer(&fa)))
	}
	if err == nil {
		_, err = call(procChangeServiceConfig2W, h, configFailureFlag, uintptr(unsafe.Pointer(&flag)))
	}
	runtime.KeepAlive(actions)
	if err != nil {
		procDeleteService.Call(h)
		return err
	}
	return nil
}

// Remove deletes the service; Windows removes it once it has stopped and
// no tool holds it open.
func Remove(name string) error {
	m, h, err := openService(name, accessDelete)
	if err != nil {
		return err
	}
	defer closeHandle(m)
	defer closeHandle(h)
	_, err = call(procDeleteService, h)
	return err
}

// Start asks the manager to start the service.
func Start(name string) error {
	m, h, err := openService(name, serviceStart)
	if err != nil {
		return err
	}
	defer closeHandle(m)
	defer closeHandle(h)
	_, err = call(procStartServiceW, h, 0, 0)
	return err
}

// Stop asks the service to stop and returns at once.
func Stop(name string) error {
	m, h, err := openService(name, serviceStop)
	if err != nil {
		return err
	}
	defer closeHandle(m)
	defer closeHandle(h)
	var s serviceStatus
	_, err = call(procControlService, h, controlStop, uintptr(unsafe.Pointer(&s)))
	return err
}

// Info is the state and settings of an installed service.
type Info struct {
	State   string // stopped, starting, stopping, running or another word
	PID     uint32
	Manual  bool
	Command string
	// ExitCode is the service's own exit code when it stopped after an
	// error (0 otherwise).
	ExitCode uint32
}

// Status reads the state and the settings of the service.
func Status(name string) (Info, error) {
	m, h, err := openService(name, serviceQueryStatus|serviceQueryConfig)
	if err != nil {
		return Info{}, err
	}
	defer closeHandle(m)
	defer closeHandle(h)
	var s serviceStatusProcess
	var need uint32
	if _, err := call(procQueryServiceStatusEx, h, 0, uintptr(unsafe.Pointer(&s)), unsafe.Sizeof(s), uintptr(unsafe.Pointer(&need))); err != nil {
		return Info{}, err
	}
	info := Info{State: stateName(s.CurrentState), PID: s.ProcessID}
	if s.Win32ExitCode == uint32(errServiceSpecific) {
		info.ExitCode = s.ServiceSpecificExitCode
	} else if s.Win32ExitCode != 0 {
		info.ExitCode = s.Win32ExitCode
	}
	if _, err := call(procQueryServiceConfigW, h, 0, 0, uintptr(unsafe.Pointer(&need))); err != nil && !errors.Is(err, errInsufficientBuf) {
		return Info{}, err
	}
	buf := make([]uint64, (need+7)/8) // 8-byte aligned for the pointers inside
	if _, err := call(procQueryServiceConfigW, h, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)*8), uintptr(unsafe.Pointer(&need))); err != nil {
		return Info{}, err
	}
	cfg := (*queryServiceConfig)(unsafe.Pointer(&buf[0]))
	info.Command = str(cfg.BinaryPathName)
	info.Manual = cfg.StartType != serviceAutoStart
	runtime.KeepAlive(buf)
	return info, nil
}

func stateName(s uint32) string {
	switch s {
	case stateStopped:
		return "stopped"
	case stateStartPending:
		return "starting"
	case stateStopPending:
		return "stopping"
	case stateRunning:
		return "running"
	case 5:
		return "continuing"
	case 6:
		return "pausing"
	case 7:
		return "paused"
	}
	return "unknown"
}

// Wait polls the service until it is in one of the states or the time is
// up, and returns the last status read.
func Wait(name string, timeout time.Duration, states ...string) (Info, error) {
	end := time.Now().Add(timeout)
	for {
		info, err := Status(name)
		if err != nil {
			return info, err
		}
		for _, s := range states {
			if info.State == s {
				return info, nil
			}
		}
		if time.Now().After(end) {
			return info, nil
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// SecureDir lets only SYSTEM and the Administrators group into dir and
// everything below it (the settings there hold the root credentials).
func SecureDir(dir string) error {
	var sd uintptr
	if _, err := call(procConvertStringSD, uintptr(unsafe.Pointer(u16("D:PAI(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"))), 1, uintptr(unsafe.Pointer(&sd)), 0); err != nil {
		return err
	}
	defer procLocalFree.Call(sd)
	var present, defaulted int32
	var dacl uintptr
	if _, err := call(procGetSecurityDescriptorDacl, sd, uintptr(unsafe.Pointer(&present)), uintptr(unsafe.Pointer(&dacl)), uintptr(unsafe.Pointer(&defaulted))); err != nil {
		return err
	}
	const fileObject, daclInfo, protectedDacl = 1, 0x4, 0x80000000
	r, _, _ := procSetNamedSecurityInfoW.Call(uintptr(unsafe.Pointer(u16(dir))), fileObject, daclInfo|protectedDacl, 0, 0, dacl, 0)
	if r != 0 {
		return syscall.Errno(r)
	}
	return nil
}

// RedirectStderr sends the process's standard error, including the Go
// runtime's panic reports, to f (a service has no console).
func RedirectStderr(f *os.File) error {
	const stdErrorHandle = ^uint32(11) // (DWORD)-12
	if _, err := call(procSetStdHandle, uintptr(stdErrorHandle), f.Fd()); err != nil {
		return err
	}
	os.Stderr = f
	return nil
}

// The service being run; a process runs one.
var svc struct {
	name    *uint16
	run     func(context.Context) error
	handler uintptr
	err     error

	mu      sync.Mutex
	handle  uintptr
	status  serviceStatus
	cancel  context.CancelFunc
	stopped bool
}

// Run connects to the service manager and runs fn as the service name
// until the manager stops it (fn's context is then cancelled) or fn
// returns. A non-nil error from fn stops the service as failed, which
// makes Windows restart it. Run returns ErrNotAService when the process
// was not started by the service manager.
func Run(name string, fn func(context.Context) error) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	svc.name = u16(name)
	svc.run = fn
	svc.handler = syscall.NewCallback(handler)
	table := [2]struct {
		Name *uint16
		Proc uintptr
	}{{svc.name, syscall.NewCallback(serviceMain)}, {}}
	if _, err := call(procStartServiceCtrlDispatcherW, uintptr(unsafe.Pointer(&table[0]))); err != nil {
		return err
	}
	return svc.err
}

func setStatus(state, accepts uint32, wait time.Duration) {
	svc.mu.Lock()
	defer svc.mu.Unlock()
	if svc.stopped {
		return
	}
	s := &svc.status
	if state == s.CurrentState && (state == stateStartPending || state == stateStopPending) {
		s.CheckPoint++
	} else {
		s.CheckPoint = 0
	}
	s.ServiceType = serviceWin32OwnProcess
	s.CurrentState = state
	s.ControlsAccepted = accepts
	s.WaitHint = uint32(wait / time.Millisecond)
	procSetServiceStatus.Call(svc.handle, uintptr(unsafe.Pointer(s)))
}

func setStopped(failed bool) {
	svc.mu.Lock()
	defer svc.mu.Unlock()
	if svc.stopped {
		return
	}
	svc.stopped = true
	s := &svc.status
	*s = serviceStatus{ServiceType: serviceWin32OwnProcess, CurrentState: stateStopped}
	if failed {
		s.Win32ExitCode = uint32(errServiceSpecific)
		s.ServiceSpecificExitCode = 1
	}
	procSetServiceStatus.Call(svc.handle, uintptr(unsafe.Pointer(s)))
}

func serviceMain(argc, argv uintptr) uintptr {
	h, err := call(procRegisterServiceCtrlHandlerExW, uintptr(unsafe.Pointer(svc.name)), svc.handler, 0)
	if err != nil {
		svc.err = err
		return 0
	}
	ctx, cancel := context.WithCancel(context.Background())
	svc.mu.Lock()
	svc.handle, svc.cancel = h, cancel
	svc.mu.Unlock()
	setStatus(stateStartPending, 0, 10*time.Second)
	setStatus(stateRunning, acceptStop|acceptPreshutdown, 0)
	done := make(chan error, 1)
	go func() { done <- svc.run(ctx) }()
	svc.err = <-done
	cancel()
	setStopped(svc.err != nil && !stopping())
	return 0
}

func stopping() bool {
	svc.mu.Lock()
	defer svc.mu.Unlock()
	return svc.status.CurrentState == stateStopPending
}

func handler(ctl, eventType, eventData, context uintptr) uintptr {
	switch ctl {
	case controlStop, controlShutdown, controlPreshutdown:
		if stopping() {
			return 0
		}
		setStatus(stateStopPending, 0, 30*time.Second)
		go func() { // keep telling the manager that the stop goes on
			for range time.Tick(5 * time.Second) {
				svc.mu.Lock()
				done := svc.stopped
				svc.mu.Unlock()
				if done {
					return
				}
				setStatus(stateStopPending, 0, 30*time.Second)
			}
		}()
		svc.mu.Lock()
		cancel := svc.cancel
		svc.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		return 0
	case controlInterrogate:
		return 0
	}
	return uintptr(errNotImplemented)
}
