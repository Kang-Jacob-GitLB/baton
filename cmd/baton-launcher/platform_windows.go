//go:build windows

package main

import (
	"errors"
	"syscall"
	"unsafe"
)

const (
	errorSharingViolation             = 32
	jobObjectLimitKillOnClose         = 0x2000
	jobObjectExtendedLimitInformation = 9
	processQueryLimitedInformation    = 0x1000
	stillActive                       = 259
)

type jobBasicLimit struct {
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

type jobExtendedLimit struct {
	Basic                 jobBasicLimit
	IO                    ioCounters
	ProcessMemoryLimit    uintptr
	JobMemoryLimit        uintptr
	PeakProcessMemoryUsed uintptr
	PeakJobMemoryUsed     uintptr
}

var (
	// 표준 syscall 에는 NewLazySystemDLL 이 없다(x/sys 는 쓰지 않는다, 10.4). 다만 syscall.LoadDLL 은
	// kernel32.dll 같은 시스템 DLL 이름이면 LOAD_LIBRARY_SEARCH_SYSTEM32 로만 찾으므로 DLL 선점 위험이 없다.
	kernel32       = syscall.NewLazyDLL("kernel32.dll")
	procCreateJob  = kernel32.NewProc("CreateJobObjectW")
	procSetInfoJob = kernel32.NewProc("SetInformationJobObject")
	procAssignJob  = kernel32.NewProc("AssignProcessToJobObject")
	jobHandle      uintptr // 프로세스가 끝날 때까지 닫지 않는다. 닫히면(런처 종료) 작업 안의 자식도 죽는다.
)

// jobKillOnClose 는 런처를 KILL_ON_JOB_CLOSE Job Object 에 넣는다. 자식이 상속하므로
// Claude 가 런처를 끝내면 본 바이너리도 끝난다(7.6-1). 실패(이미 다른 Job 에 있는 등)는 무시한다.
func jobKillOnClose() {
	if jobHandle != 0 {
		return
	}
	h, _, _ := procCreateJob.Call(0, 0)
	if h == 0 {
		return
	}
	var info jobExtendedLimit
	info.Basic.LimitFlags = jobObjectLimitKillOnClose
	r, _, _ := procSetInfoJob.Call(h, jobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&info)), unsafe.Sizeof(info))
	if r == 0 {
		syscall.CloseHandle(syscall.Handle(h))
		return
	}
	self, err := syscall.GetCurrentProcess()
	if err != nil {
		syscall.CloseHandle(syscall.Handle(h))
		return
	}
	if r, _, _ := procAssignJob.Call(h, uintptr(self)); r == 0 {
		syscall.CloseHandle(syscall.Handle(h))
		return
	}
	jobHandle = h
}

func isSharingViolation(err error) bool {
	var en syscall.Errno
	return errors.As(err, &en) && en == errorSharingViolation
}

// pidAlive 는 OpenProcess 로 pid 의 생존을 본다(10.2). 접근 거부는 살아 있다는 뜻이다.
func pidAlive(pid int) bool {
	h, err := syscall.OpenProcess(processQueryLimitedInformation, false, uint32(pid))
	if err != nil {
		return errors.Is(err, syscall.ERROR_ACCESS_DENIED)
	}
	defer syscall.CloseHandle(h)
	var code uint32
	if syscall.GetExitCodeProcess(h, &code) != nil {
		return true
	}
	return code == stillActive
}
