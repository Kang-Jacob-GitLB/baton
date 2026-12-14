//go:build !console

// Package console 은 팀 콘솔의 정적 자산(HTML/JS/CSS)만 담는다.
// 이 파일은 태그 없는 빌드용이다: 자산을 embed 하지 않으므로 FS 는 비어 있다.
package console

import (
	"io/fs"
)

// Available 은 이 빌드에 콘솔 자산이 들어 있는지 알린다.
const Available = false

type emptyFS struct{}

func (emptyFS) Open(name string) (fs.File, error) {
	return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
}

// FS 는 빈 파일 시스템을 돌려준다.
func FS() fs.FS { return emptyFS{} }
