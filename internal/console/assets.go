//go:build console

// Package console 은 팀 콘솔의 정적 자산(HTML/JS/CSS)만 담는다.
// 자산은 빌드 태그 console 이 있을 때만 embed 된다(서버 바이너리). 태그 없는 빌드(PC용 본 바이너리)에는 들어가지 않는다.
package console

import (
	"embed"
	"io/fs"
)

//go:embed static
var static embed.FS

// Available 은 이 빌드에 콘솔 자산이 들어 있는지 알린다.
const Available = true

// FS 는 static 디렉터리를 루트로 하는 파일 시스템을 돌려준다.
func FS() fs.FS {
	sub, err := fs.Sub(static, "static")
	if err != nil {
		panic(err)
	}
	return sub
}
