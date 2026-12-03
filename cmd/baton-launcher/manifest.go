package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// manifestFiles 는 매니페스트 v1 이 허용하는 이름이다(11.1, 8.3-4 동결).
var manifestFiles = map[string]bool{
	"baton-darwin-amd64":      true,
	"baton-darwin-arm64":      true,
	"baton-linux-amd64":       true,
	"baton-linux-arm64":       true,
	"baton-windows-amd64.exe": true,
}

func isHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// parseManifest 는 `<64hex>` + 공백 + (공백|별표) + 이름 형식의 줄만 받는다.
// 줄 끝 CR 은 정확히 한 개만 허용하고(\r\r\n 은 거부) 빈 줄은 건너뛴다. NUL 을 담은 줄, 공백만 있는 줄,
// 형식 위반·허용 밖 이름·이름 중복은 전체를 거부한다.
func parseManifest(b []byte) (map[string]string, error) {
	out := map[string]string{}
	for i, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSuffix(line, "\r")
		if line == "" {
			continue
		}
		if strings.IndexByte(line, 0) >= 0 || strings.TrimSpace(line) == "" {
			return nil, fmt.Errorf("매니페스트 %d행 NUL 또는 공백만 있는 줄", i+1)
		}
		if len(line) < 67 || !isHex64(line[:64]) || line[64] != ' ' || (line[65] != ' ' && line[65] != '*') {
			return nil, fmt.Errorf("매니페스트 %d행 형식 오류", i+1)
		}
		name := line[66:]
		if !manifestFiles[name] {
			return nil, fmt.Errorf("매니페스트 %d행 허용 밖 이름 %q", i+1, name)
		}
		if _, dup := out[name]; dup {
			return nil, fmt.Errorf("매니페스트 %d행 이름 중복 %q", i+1, name)
		}
		out[name] = line[:64]
	}
	return out, nil
}

// manifestSHA 는 ROOT/dist.sha256 에서 이 런처 플랫폼(줄 이름 baton-windows-amd64.exe)의 기대 SHA 를 읽는다.
func manifestSHA(root string) (string, error) {
	b, err := os.ReadFile(filepath.Join(root, "dist.sha256"))
	if err != nil {
		return "", err
	}
	m, err := parseManifest(b)
	if err != nil {
		return "", err
	}
	sha, ok := m[manifestName]
	if !ok {
		return "", errors.New("매니페스트에 " + manifestName + " 줄이 없음")
	}
	return sha, nil
}

// binaryPath 는 내용 주소 경로 DATA/bin/v/<sha>/baton.exe 다(8.3-1).
func binaryPath(data, sha string) string {
	return filepath.Join(data, "bin", "v", sha, binaryName)
}

// expectedBinary 는 기대 SHA 의 본 바이너리 경로와 SHA 를 돌려준다. 입력이 모자라면 빈 문자열이다.
func (a *app) expectedBinary(cfg config) (path, sha string) {
	if cfg.data == "" || cfg.root == "" {
		return "", ""
	}
	sha, err := manifestSHA(cfg.root)
	if err != nil {
		return "", ""
	}
	return binaryPath(cfg.data, sha), sha
}
