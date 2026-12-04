// Package client 는 baton 서버와 통신하는 HTTP 클라이언트와 로컬 상태 파일 헬퍼를 담는다.
package client

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// DefaultServer 는 개발 기본 서버 주소다.
const DefaultServer = "https://127.0.0.1:7443"

// Config 는 브리지·훅이 공통으로 쓰는 설정이다.
type Config struct {
	ServerURL string
	Token     string
	CAPath    string
	CASHA256  string // ca.pem(정규 PEM 바이트)의 기대 SHA-256. 비면 지문을 대조하지 않는다.
	DataDir   string
	RootDir   string // CLAUDE_PLUGIN_ROOT. 훅의 선반입·GC가 형제 버전 디렉터리를 찾는 기준이다.
	WakeMode  string
}

// firstEnv 는 비어 있지 않은 첫 환경변수 값을 돌려준다.
func firstEnv(keys ...string) string {
	for _, k := range keys {
		if v := os.Getenv(k); v != "" {
			return v
		}
	}
	return ""
}

// LoadConfig 는 환경변수에서 설정을 읽는다. 우선순위는 BATON_* > CLAUDE_PLUGIN_OPTION_* 이다.
func LoadConfig() Config {
	c := Config{
		ServerURL: firstEnv("BATON_SERVER", "CLAUDE_PLUGIN_OPTION_SERVER_URL"),
		Token:     strings.TrimSpace(firstEnv("BATON_TOKEN", "CLAUDE_PLUGIN_OPTION_TOKEN")), // 붙여넣기로 딸려온 공백·개행을 지운다
		CAPath:    os.Getenv("BATON_CA"),
		CASHA256:  NormalizeSHA(firstEnv("BATON_CA_SHA256", "CLAUDE_PLUGIN_OPTION_CA_SHA256")), // 모든 구현 공통 정규화
		DataDir:   firstEnv("BATON_DATA", "CLAUDE_PLUGIN_DATA"),
		RootDir:   os.Getenv("CLAUDE_PLUGIN_ROOT"),
		WakeMode:  firstEnv("BATON_WAKE_MODE", "CLAUDE_PLUGIN_OPTION_WAKE_MODE"),
	}
	if c.ServerURL == "" {
		c.ServerURL = DefaultServer
	}
	if c.CAPath == "" {
		if c.DataDir != "" {
			c.CAPath = filepath.Join(c.DataDir, "ca.pem")
		}
	}
	if c.WakeMode == "" {
		c.WakeMode = "hook"
	}
	return c
}

// Validate 는 서버 호출에 필요한 값이 모두 있는지 본다.
func (c Config) Validate() error {
	if err := c.validateServer(); err != nil {
		return err
	}
	if c.Token == "" {
		return errors.New("baton: 토큰이 설정되지 않았다 (BATON_TOKEN 또는 플러그인 token 옵션)")
	}
	return nil
}

// validateServer 는 토큰을 뺀 서버 호출 설정(주소·CA 경로)을 본다.
func (c Config) validateServer() error {
	if u, err := url.Parse(c.ServerURL); err != nil || u.Scheme != "https" || u.Host == "" {
		return fmt.Errorf("baton: server_url 은 https:// 주소여야 한다: %q", c.ServerURL)
	}
	if c.CAPath == "" {
		return errors.New("baton: CA 경로를 알 수 없다 (BATON_CA 또는 CLAUDE_PLUGIN_DATA/ca.pem)")
	}
	return nil
}

// NormalizeSHA 는 ca_sha256 을 모든 구현 공통 규칙으로 정규화한다: 앞뒤 ASCII 공백(" \t\r\n\v\f")만 자르고 ASCII 소문자로 바꾼다.
// 유니코드 공백이나 대문자는 건드리지 않아 64자 hex 검사에서 걸러진다(sh·Windows 런처와 같은 결과).
func NormalizeSHA(s string) string {
	b := []byte(strings.Trim(s, " \t\r\n\v\f"))
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}
