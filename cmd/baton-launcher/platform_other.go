//go:build !windows

package main

import (
	"errors"
	"syscall"
)

// 런처는 Windows 전용이다. 이 파일은 Linux·macOS 에서 단위 시험과 vet 이 돌게 하는 대역이다.

func jobKillOnClose() {}

func isSharingViolation(error) bool { return false }

func pidAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
