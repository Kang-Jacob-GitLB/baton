//go:build windows

package hook

import (
	"os"
	"syscall"
)

const (
	processSynchronize = 0x00100000
	waitTimeout        = 0x102
)

// watchParent 는 부모 프로세스 핸들을 열어 두고, 부모가 종료(신호 상태)되면 false 를 돌려준다.
// 런처가 중간에 있으면 ppid 는 런처이므로 BATON_PARENT_PID(Claude)를 우선한다.
func watchParent() func() bool {
	pid := os.Getppid()
	if p, ok := envParentPID(); ok {
		pid = p
	}
	h, err := syscall.OpenProcess(processSynchronize, false, uint32(pid))
	if err != nil {
		return func() bool { return false }
	}
	return func() bool {
		ev, err := syscall.WaitForSingleObject(h, 0)
		return err == nil && ev == waitTimeout
	}
}
