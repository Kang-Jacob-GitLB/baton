//go:build !windows

package hook

import (
	"os"
	"syscall"
)

// tryLock 은 f 에 배타 잠금을 비차단으로 시도한다. 이미 잡혀 있으면 (false, nil).
func tryLock(f *os.File) (bool, error) {
	err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if err == nil {
		return true, nil
	}
	if err == syscall.EWOULDBLOCK || err == syscall.EAGAIN {
		return false, nil
	}
	return false, err
}

func unlock(f *os.File) { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }
