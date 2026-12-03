package main

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"time"
)

// 핀 TLS 다운로드(DIST.md 10.3). Windows 인증서 저장소·프록시를 쓰지 않는다.

const (
	maxBinary = 64 << 20
	maxCA     = 1 << 20
	httpLimit = 120 * time.Second
)

// installError 는 설치 실패의 분류(code)와 사용자에게 보일 한 줄(msg)이다.
type installError struct {
	code, msg string
}

func (e *installError) Error() string { return e.code + ": " + e.msg }

func newClient(tlsCfg *tls.Config) *http.Client {
	return &http.Client{
		Timeout: httpLimit,
		Transport: &http.Transport{
			Proxy:               nil,
			TLSClientConfig:     tlsCfg,
			DialContext:         (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
			TLSHandshakeTimeout: 10 * time.Second,
			DisableKeepAlives:   true,
		},
		// 리다이렉트는 따르지 않는다(핀 대상이 아닌 곳으로 새지 않게).
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// pinnedClient 는 DATA/ca.pem 만 신뢰하는 TLS 1.3 클라이언트다.
func pinnedClient(caPath string) (*http.Client, error) {
	pemBytes, err := os.ReadFile(caPath)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pemBytes) {
		return nil, errors.New("ca.pem 에 인증서가 없음")
	}
	return newClient(&tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS13}), nil
}

// insecureClient 는 ca.pem 을 받을 때만 쓴다. 받은 바이트는 호출자가 ca_sha256 으로 대조한다.
func insecureClient() *http.Client {
	return newClient(&tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS13}) //nolint:gosec // 지문 대조로 대체
}

func validServer(server string) bool {
	u, err := url.Parse(server)
	return err == nil && u.Scheme == "https" && u.Host != ""
}

// get 은 GET 한 뒤 본문을 limit 까지 w 로 흘린다. 200 이 아니면 서버의 오류 코드를 분류한다.
func get(ctx context.Context, c *http.Client, url string, limit int64, w io.Writer) *installError {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return &installError{"network", "server_url 이 올바르지 않음"}
	}
	resp, err := c.Do(req)
	if err != nil {
		return classifyNet(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return classifyStatus(resp)
	}
	n, err := io.Copy(w, io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return classifyNet(err)
	}
	if n > limit {
		return &installError{"too_large", "서버 응답이 너무 큼 → 설치 안 함"}
	}
	return nil
}

func classifyNet(err error) *installError {
	var (
		cv *tls.CertificateVerificationError
		ua x509.UnknownAuthorityError
		he x509.HostnameError
		ci x509.CertificateInvalidError
	)
	if errors.As(err, &cv) || errors.As(err, &ua) || errors.As(err, &he) || errors.As(err, &ci) {
		return &installError{"tls", "TLS 검증 실패 → 시계, server_url 호스트명이 인증서 SAN 에 있는지 확인"}
	}
	return &installError{"network", "서버에 연결할 수 없음 → server_url 과 서버 상태 확인"}
}

// classifyStatus 는 API.md 의 /dist 오류 코드(not_found·ca_unavailable·dist_disabled·busy)로 분류한다.
func classifyStatus(resp *http.Response) *installError {
	var body struct {
		Error string `json:"error"`
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	_ = json.Unmarshal(b, &body)
	switch {
	case resp.StatusCode == http.StatusNotFound && body.Error == "ca_unavailable":
		return &installError{"ca_unavailable", "서버에 ca.pem 이 없음 → 관리자가 TLS 디렉터리에 두었는지 확인"}
	case resp.StatusCode == http.StatusNotFound && body.Error == "dist_disabled":
		return &installError{"dist_disabled", "서버가 바이너리 배포를 꺼 둠(dist 비활성) → 관리자에게 확인"}
	case resp.StatusCode == http.StatusNotFound:
		return &installError{"not_found", "서버에 이 버전 바이너리 없음(404) → 관리자가 dist 를 올렸는지 확인"}
	case resp.StatusCode == http.StatusTooManyRequests:
		return &installError{"busy", "서버가 바쁨(429) → 잠시 뒤 자동 재시도"}
	}
	return &installError{"http_" + fmt.Sprint(resp.StatusCode), fmt.Sprintf("서버 응답 %d → 서버 상태 확인", resp.StatusCode)}
}

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}
