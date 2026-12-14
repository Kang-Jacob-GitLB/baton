//go:build linux || darwin

package server

import "syscall"

// diskFree 는 path 가 있는 파일 시스템에서 일반 사용자가 쓸 수 있는 여유 바이트다.
func diskFree(path string) (uint64, bool) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, false
	}
	return uint64(st.Bavail) * uint64(st.Bsize), true
}
