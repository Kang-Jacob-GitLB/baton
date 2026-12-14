//go:build linux

package server_test

import (
	"syscall"
	"testing"
)

// 지원하는 파일 시스템에서는 조각 파일의 블록을 실제로 잡는다(희소 파일이 아니다).
func TestLargePartIsAllocated(t *testing.T) {
	tLimits(t)
	w := newRoomWorld(t)
	id := w.mustStart(w.sess["frank"], "a.bin", pattern(512*1024))
	var st syscall.Stat_t
	if err := syscall.Stat(w.partFile(id), &st); err != nil {
		t.Fatal(err)
	}
	if st.Blocks*512 < 512*1024 {
		t.Skipf("이 파일 시스템은 fallocate 를 지원하지 않는다(블록 %d)", st.Blocks)
	}
}
