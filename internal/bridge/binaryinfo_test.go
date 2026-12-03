package bridge

import (
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"

	"baton/internal/fetch"
)

func TestWhoamiBinaryInfo(t *testing.T) {
	// 실행 파일 자리에 알려진 내용의 파일을 둔다.
	dir := t.TempDir()
	exe := filepath.Join(dir, "baton")
	os.WriteFile(exe, []byte("fake-binary"), 0o755)
	oldExe, oldVer := exePath, Version
	exePath = func() (string, error) { return exe, nil }
	Version = "v9.9.9"
	t.Cleanup(func() { exePath, Version = oldExe, oldVer })
	selfOnce = sync.Once{} // 다른 테스트가 먼저 계산했을 수 있어 초기화한다.

	root := t.TempDir()
	want := strings.Repeat("c", 64)
	os.WriteFile(filepath.Join(root, "dist.sha256"), []byte(want+"  "+fetch.ManifestName(runtime.GOOS, runtime.GOARCH)+"\n"), 0o644)
	t.Setenv("BATON_LAUNCHER_ABI", "1")

	s := setup(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) })
	s.cfg.RootDir = root
	out, isErr := callText(t, s, "whoami", `{"session_ref":"`+sid+`"}`)
	if isErr {
		t.Fatal(out)
	}
	re := regexp.MustCompile(`binary=v9\.9\.9 sha=[0-9a-f]{12} expected=` + want + ` launcher_abi=1`)
	if !re.MatchString(out) || !strings.Contains(out, "alice.mbp.api#1") {
		t.Fatal(out)
	}

	// 값이 없으면 빈 값.
	t.Setenv("BATON_LAUNCHER_ABI", "")
	s.cfg.RootDir = ""
	out, _ = callText(t, s, "whoami", `{"session_ref":"`+sid+`"}`)
	if !strings.HasSuffix(out, " expected= launcher_abi=") {
		t.Fatal(out)
	}
}
