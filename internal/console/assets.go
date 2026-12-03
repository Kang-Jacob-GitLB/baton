// Package console 은 팀 콘솔의 정적 자산(HTML/JS/CSS)만 담는다.
package console

import (
	"embed"
	"io/fs"
)

//go:embed static
var static embed.FS

// FS 는 static 디렉터리를 루트로 하는 파일 시스템을 돌려준다.
func FS() fs.FS {
	sub, err := fs.Sub(static, "static")
	if err != nil {
		panic(err)
	}
	return sub
}
