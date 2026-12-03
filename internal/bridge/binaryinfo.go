package bridge

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"runtime"
	"sync"

	"baton/internal/fetch"
)

// Version 은 빌드 때 `-X main.version` 값을 main 이 넣어 준다(whoami 의 binary=).
var Version = "dev"

// exePath 는 테스트에서 바꿀 수 있다.
var exePath = os.Executable

var (
	selfOnce sync.Once
	selfSHA  string
)

// selfSHA256 은 실행 중인 바이너리 파일의 SHA-256(소문자 hex)이다. 첫 호출 때 한 번만 계산한다. 실패하면 "-".
func selfSHA256() string {
	selfOnce.Do(func() {
		selfSHA = "-"
		p, err := exePath()
		if err != nil {
			return
		}
		f, err := os.Open(p)
		if err != nil {
			return
		}
		defer f.Close()
		h := sha256.New()
		if _, err := io.Copy(h, f); err != nil {
			return
		}
		selfSHA = hex.EncodeToString(h.Sum(nil))
	})
	return selfSHA
}

// binaryInfo 는 whoami 에 덧붙이는 한 줄이다(docs/API.md, DIST 4.4-4).
// `binary=<version> sha=<앞12> expected=<매니페스트의 현재 플랫폼 SHA 전체 64자> launcher_abi=<n>`.
// 매니페스트를 읽지 못하면 expected 를, 런처를 거치지 않았으면 launcher_abi 를 빈 값으로 둔다.
func binaryInfo(rootDir string) string {
	sha := selfSHA256()
	if len(sha) > 12 {
		sha = sha[:12]
	}
	expected := ""
	if rootDir != "" {
		if e, err := fetch.ManifestSHA(rootDir, runtime.GOOS, runtime.GOARCH); err == nil {
			expected = e
		}
	}
	return "binary=" + Version + " sha=" + sha + " expected=" + expected + " launcher_abi=" + os.Getenv("BATON_LAUNCHER_ABI")
}
