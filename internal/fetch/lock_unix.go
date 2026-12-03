//go:build !windows

package fetch

import (
	"errors"
	"syscall"
)

// pidAlive 는 pid 프로세스가 살아 있는지 본다(권한 부족도 살아 있는 것).
func pidAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
