package client

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
)

// APIError 는 서버가 돌려준 오류 응답이다.
type APIError struct {
	Status     int
	Code       string
	Message    string
	Candidates []json.RawMessage
}

func (e *APIError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("%s (%d %s)", e.Message, e.Status, e.Code)
	}
	return fmt.Sprintf("서버 오류 %d %s", e.Status, e.Code)
}

// Client 는 서버 HTTP 클라이언트다.
type Client struct {
	cfg  Config
	http *http.Client
	base string
}

// ErrCAMismatch 는 ca.pem 의 SHA-256 이 기대 지문(ca_sha256)과 다를 때의 오류다.
var ErrCAMismatch = errors.New("baton: CA 지문 불일치: 관리자에게 확인")

// CertError 는 서버 인증서를 ca.pem 으로 검증하지 못한 오류다(서버 CA 가 교체됐거나 ca.pem 이 낡았을 때 나온다).
type CertError struct{ Err error }

func (e *CertError) Error() string {
	return "baton: ca_mismatch: 서버 인증서를 ca.pem 으로 검증하지 못했다. 서버 CA 가 교체됐을 수 있다: 관리자에게 새 ca_sha256 을 받아 /plugin 설정을 바꾸고 Claude Code 를 다시 시작하라 (" + e.Err.Error() + ")"
}

func (e *CertError) Unwrap() error { return e.Err }

// isCertError 는 서버 인증서가 ca.pem 의 체인으로 검증되지 않는 오류(CA 교체·낡은 ca.pem)인지 본다.
// 호스트명 불일치·만료 같은 다른 인증서 오류는 "CA 교체" 안내가 틀리므로 여기에 넣지 않고 원문 그대로 둔다.
func isCertError(err error) bool {
	var ua x509.UnknownAuthorityError
	return errors.As(err, &ua)
}

// isX509Error 는 인증서 검증 계열 오류 전체(체인·호스트명·만료 등)인지 본다.
func isX509Error(err error) bool {
	var (
		ua x509.UnknownAuthorityError
		ci x509.CertificateInvalidError
		he x509.HostnameError
		cv *tls.CertificateVerificationError
	)
	return errors.As(err, &ua) || errors.As(err, &ci) || errors.As(err, &he) || errors.As(err, &cv)
}

// TLSConfig 는 caPath 의 인증서만 신뢰하고 TLS 1.3 이상만 허용하는 설정을 만든다.
// wantSHA 가 비어 있지 않으면 파일 바이트의 SHA-256 을 먼저 대조한다(NormalizeSHA 로 정규화한 값과).
func TLSConfig(caPath, wantSHA string) (*tls.Config, error) {
	pemBytes, err := os.ReadFile(caPath)
	if err != nil {
		return nil, fmt.Errorf("baton: CA 파일을 읽을 수 없다: %w", err)
	}
	if wantSHA != "" {
		sum := sha256.Sum256(pemBytes)
		if hex.EncodeToString(sum[:]) != NormalizeSHA(wantSHA) {
			return nil, ErrCAMismatch
		}
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pemBytes) {
		return nil, fmt.Errorf("baton: CA 파일에 유효한 인증서가 없다: %s", caPath)
	}
	return &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS13}, nil
}

// New 는 ca.pem 만 신뢰하고 TLS 1.3 이상만 허용하는 클라이언트를 만든다.
func New(cfg Config) (*Client, error) {
	cfg.Token = strings.TrimSpace(cfg.Token) // LoadConfig 를 거치지 않은 설정도 같은 규칙이다
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return newClient(cfg)
}

// NewAnonymous 는 토큰 없이(Authorization 헤더 없이) 부르는 클라이언트다. 장치 승인(/v1/pair/*)처럼 무인증 엔드포인트용이며
// cfg.Token 이 있어도 보내지 않는다. CA 고정·TLS 1.3·프록시 미사용은 New 와 같다.
func NewAnonymous(cfg Config) (*Client, error) {
	cfg.Token = ""
	if err := cfg.validateServer(); err != nil {
		return nil, err
	}
	return newClient(cfg)
}

func newClient(cfg Config) (*Client, error) {
	tc, err := TLSConfig(cfg.CAPath, cfg.CASHA256)
	if err != nil {
		return nil, err
	}
	tr := &http.Transport{
		// 환경 프록시를 쓰지 않는다(토큰이 프록시로 새는 것을 막는다).
		Proxy:           nil,
		TLSClientConfig: tc,
	}
	return &Client{cfg: cfg, http: &http.Client{Transport: tr}, base: strings.TrimRight(cfg.ServerURL, "/")}, nil
}

// Do 는 JSON 요청을 보내고 2xx 응답을 out 에 디코딩한다. session 이 비어 있지 않으면 X-Baton-Session 을 단다.
// 2xx 가 아니면 *APIError 를 돌려준다. out 이 nil 이면 본문을 버린다.
func (c *Client) Do(ctx context.Context, method, path, session string, body, out any) error {
	var rd io.Reader
	if body != nil {
		// &·<·> 를 \u0026 같은 6바이트로 부풀리지 않는다(서버의 본문 크기 제한과 같은 기준을 지키기 위해).
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(body); err != nil {
			return err
		}
		rd = &buf
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, rd)
	if err != nil {
		return err
	}
	if c.cfg.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.cfg.Token)
	}
	if session != "" {
		req.Header.Set("X-Baton-Session", session)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if isCertError(err) {
			return &CertError{Err: err}
		}
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		ae := &APIError{Status: resp.StatusCode, Code: http.StatusText(resp.StatusCode)}
		var eb struct {
			Error      string            `json:"error"`
			Message    string            `json:"message"`
			Candidates []json.RawMessage `json:"candidates"`
		}
		if json.Unmarshal(data, &eb) == nil {
			if eb.Error != "" {
				ae.Code = eb.Error
			}
			ae.Message = eb.Message
			ae.Candidates = eb.Candidates
		}
		return ae
	}
	if out == nil || len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	return json.Unmarshal(data, out)
}
