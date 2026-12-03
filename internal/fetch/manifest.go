package fetch

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// 매니페스트 v1(DIST 11.1)이 허용하는 파일 이름. 형식은 버전 간 공유 계약이라 바꾸지 않는다.
var manifestNames = map[string]bool{
	"baton-darwin-amd64":      true,
	"baton-darwin-arm64":      true,
	"baton-linux-amd64":       true,
	"baton-linux-arm64":       true,
	"baton-windows-amd64.exe": true,
}

var shaRE = regexp.MustCompile(`^[0-9a-f]{64}$`)

// ValidSHA 는 소문자 hex 64자인지 본다.
func ValidSHA(s string) bool { return shaRE.MatchString(s) }

// ParseManifest 는 `dist.sha256`(GNU sha256sum 출력 형식)을 이름→SHA 맵으로 읽는다.
// 줄마다 소문자 hex 64자, 공백, 공백 또는 별표, 허용 이름 5개 중 하나만 받는다.
// 줄 끝 CR 은 정확히 한 개만 허용하고(CR 두 개 이상은 이름에 남아 거부된다), NUL 은 어디에 있든 거부한다.
// 길이 0 인 줄만 건너뛰고 공백·탭만 있는 줄은 형식 오류다. 이름 중복은 거부한다. sh·윈도우 런처와 같은 규칙이다(DIST 11.1).
func ParseManifest(r io.Reader) (map[string]string, error) {
	b, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	if bytes.IndexByte(b, 0) >= 0 {
		return nil, fmt.Errorf("매니페스트에 NUL 이 있다")
	}
	out := map[string]string{}
	text := string(b)
	for n := 1; text != ""; n++ {
		var line string
		if i := strings.IndexByte(text, '\n'); i >= 0 {
			line, text = text[:i], text[i+1:]
		} else {
			line, text = text, ""
		}
		line = strings.TrimSuffix(line, "\r")
		if line == "" {
			continue
		}
		if len(line) < 67 || !ValidSHA(line[:64]) || line[64] != ' ' || (line[65] != ' ' && line[65] != '*') {
			return nil, fmt.Errorf("매니페스트 %d행 형식 오류", n)
		}
		name := line[66:]
		if !manifestNames[name] {
			return nil, fmt.Errorf("매니페스트 %d행: 허용하지 않는 이름 %q", n, name)
		}
		if _, dup := out[name]; dup {
			return nil, fmt.Errorf("매니페스트 %d행: 이름 중복 %q", n, name)
		}
		out[name] = line[:64]
	}
	return out, nil
}

// ManifestName 은 플랫폼의 매니페스트 항목 이름이다(윈도우는 .exe).
func ManifestName(goos, goarch string) string {
	if goos == "windows" {
		return "baton-windows-" + goarch + ".exe"
	}
	return "baton-" + goos + "-" + goarch
}

// ExeName 은 `DATA/bin/v/<sha>/` 안의 본 바이너리 파일 이름이다.
func ExeName(goos string) string {
	if goos == "windows" {
		return "baton.exe"
	}
	return "baton"
}

// ManifestSHA 는 root/dist.sha256 에서 플랫폼의 기대 SHA 를 읽는다.
func ManifestSHA(root, goos, goarch string) (string, error) {
	f, err := os.Open(filepath.Join(root, "dist.sha256"))
	if err != nil {
		return "", err
	}
	defer f.Close()
	m, err := ParseManifest(f)
	if err != nil {
		return "", err
	}
	sha, ok := m[ManifestName(goos, goarch)]
	if !ok {
		return "", fmt.Errorf("매니페스트에 %s 항목이 없다", ManifestName(goos, goarch))
	}
	return sha, nil
}
