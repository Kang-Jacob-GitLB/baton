//go:build !linux && !darwin

package server

// diskFree 는 이 OS 에서 여유 공간을 알아내지 않는다(검사를 건너뛴다).
func diskFree(string) (uint64, bool) { return 0, false }
