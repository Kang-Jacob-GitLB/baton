//go:build !linux

package server

import "os"

// allocPart 는 이 OS 에서 희소 파일로만 늘린다.
func allocPart(f *os.File, size int64) (bool, error) { return false, f.Truncate(size) }
