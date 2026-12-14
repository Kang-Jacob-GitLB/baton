//go:build linux

package server

import (
	"errors"
	"os"
	"syscall"
)

// allocPart 는 fallocate 로 블록을 실제로 잡는다(디스크가 모자라면 ENOSPC). 파일 시스템이 지원하지 않으면 희소 파일로 늘린다.
func allocPart(f *os.File, size int64) (bool, error) {
	err := syscall.Fallocate(int(f.Fd()), 0, 0, size)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, syscall.EOPNOTSUPP) || errors.Is(err, syscall.ENOSYS) || errors.Is(err, syscall.EINVAL) {
		return false, f.Truncate(size)
	}
	return false, err
}
