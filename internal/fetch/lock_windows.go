//go:build windows

package fetch

import (
	"errors"
	"syscall"
)

const (
	processQueryLimitedInformation = 0x1000
	stillActive                    = 259
)

// pidAlive 는 pid 프로세스가 살아 있는지 본다. 접근 거부는 살아 있는 것으로 본다(런처 platform_windows.go 와 같다).
// 그 밖의 이유로 열 수 없으면(없는 pid 등) 죽은 것으로 본다.
func pidAlive(pid int) bool {
	h, err := syscall.OpenProcess(processQueryLimitedInformation, false, uint32(pid))
	if err != nil {
		return errors.Is(err, syscall.ERROR_ACCESS_DENIED)
	}
	defer syscall.CloseHandle(h)
	var code uint32
	if err := syscall.GetExitCodeProcess(h, &code); err != nil {
		return true
	}
	return code == stillActive
}
