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
	"strconv"
	"strings"
	"time"
)

// APIError 는 서버가 돌려준 오류 응답이다.
type APIError struct {
	Status     int
	Code       string
	Message    string
	Candidates []json.RawMessage
	// RetryAfter 는 응답의 Retry-After(초 단위)다. 없거나 해석하지 못하면 0.
	RetryAfter time.Duration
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
		// 첨부 내려받기는 바이트가 그대로여야 sha256 을 대조할 수 있다. 전송 압축을 협상하지 않는다.
		DisableCompression: true,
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
		return apiErrorOf(resp, data)
	}
	if out == nil || len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	return json.Unmarshal(data, out)
}

// parseAPIError 는 2xx 가 아닌 응답 본문을 *APIError 로 만든다. JSON 이 아니면 상태 문구가 코드가 된다.
func parseAPIError(status int, data []byte) *APIError {
	ae := &APIError{Status: status, Code: http.StatusText(status)}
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

// maxErrBody 는 스트리밍 요청이 실패했을 때 읽는 오류 본문의 상한이다.
const maxErrBody = 1 << 20

// Upload 는 body 를 raw application/octet-stream 으로 올린다(POST). size 는 Content-Length 로 보낸다.
// 2xx 응답 JSON 을 out 에 디코딩하고, 아니면 *APIError 를 돌려준다. Do 와 달리 요청 본문을 JSON 으로 감싸지 않는다.
func (c *Client) Upload(ctx context.Context, path, session string, body io.Reader, size int64, out any) error {
	return c.UploadWith(ctx, "POST", path, session, body, size, nil, out)
}

// UploadWith 는 Upload 와 같지만 메서드와 추가 헤더를 고를 수 있다(대용량 조각의 PUT + X-Chunk-SHA256).
// hdr 의 값은 Content-Type 과 인증 헤더보다 먼저 얹으므로 그 둘은 덮어쓸 수 없다.
func (c *Client) UploadWith(ctx context.Context, method, path, session string, body io.Reader, size int64, hdr http.Header, out any) error {
	if size == 0 {
		body = http.NoBody
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return err
	}
	req.ContentLength = size
	for k, vs := range hdr {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	c.authHeaders(req, session)
	resp, err := c.http.Do(req)
	if err != nil {
		if isCertError(err) {
			return &CertError{Err: err}
		}
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxErrBody))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		return apiErrorOf(resp, data)
	}
	if out == nil || len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	return json.Unmarshal(data, out)
}

// maxRetryAfter 는 서버가 준 Retry-After 를 따르는 상한이다(이상한 값으로 호출이 오래 붙잡히지 않게 한다).
const maxRetryAfter = 60 * time.Second

// apiErrorOf 는 오류 응답을 *APIError 로 만들고 Retry-After(초)를 싣는다.
func apiErrorOf(resp *http.Response, data []byte) *APIError {
	ae := parseAPIError(resp.StatusCode, data)
	if n, err := strconv.Atoi(strings.TrimSpace(resp.Header.Get("Retry-After"))); err == nil && n > 0 {
		ae.RetryAfter = min(time.Duration(n)*time.Second, maxRetryAfter)
	}
	return ae
}

// Download 는 GET 응답 본문을 dst 로 흘려 쓴다. 본문이 limit 바이트를 넘으면 ErrTooLarge 로 멈춘다(limit<=0 이면 제한 없음).
// 2xx 가 아니면 dst 에 쓰지 않고 *APIError 를 돌려준다. 쓴 바이트 수를 돌려준다.
func (c *Client) Download(ctx context.Context, path, session string, dst io.Writer, limit int64) (int64, error) {
	n, _, err := c.DownloadTo(ctx, path, session, func(http.Header) (io.Writer, error) { return dst, nil }, limit)
	return n, err
}

// DownloadTo 는 Download 와 같지만 2xx 응답 헤더를 먼저 open 에 넘겨 쓸 곳을 정하게 한다(헤더에서 이름·해시를 읽어 파일을 만드는 경우).
// open 이 오류를 돌려주면 본문을 읽지 않고 그 오류를 그대로 돌려준다. 응답 헤더도 함께 돌려준다.
func (c *Client) DownloadTo(ctx context.Context, path, session string, open func(http.Header) (io.Writer, error), limit int64) (int64, http.Header, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", c.base+path, nil)
	if err != nil {
		return 0, nil, err
	}
	c.authHeaders(req, session)
	resp, err := c.http.Do(req)
	if err != nil {
		if isCertError(err) {
			return 0, nil, &CertError{Err: err}
		}
		return 0, nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrBody))
		return 0, nil, parseAPIError(resp.StatusCode, data)
	}
	h := resp.Header.Clone()
	if resp.ContentLength >= 0 {
		h.Set("Content-Length", fmt.Sprint(resp.ContentLength))
	}
	dst, err := open(h)
	if err != nil {
		return 0, h, err
	}
	var r io.Reader = resp.Body
	if limit > 0 {
		r = io.LimitReader(resp.Body, limit+1)
	}
	n, err := io.Copy(dst, r)
	if err != nil {
		return n, h, err
	}
	if limit > 0 && n > limit {
		return n, h, ErrTooLarge
	}
	return n, h, nil
}

// DownloadRange 는 offset 바이트부터 이어 받는다. offset>0 이면 `Range: bytes=<offset>-` 를 보내고,
// ifRange 가 비어 있지 않으면 `If-Range` 로 싣는다(따옴표까지 포함한 ETag 값). 응답이 200 이나 206 일 때만
// open(status, 헤더)을 부르고, 그 상태 코드로 호출자가 이어 쓸지 처음부터 쓸지 정한다.
// 그 밖의 상태(416 포함)는 *APIError 로 돌려주고, 응답 헤더도 함께 준다(416 의 `Content-Range: bytes */<전체>`).
// 본문이 limit 바이트를 넘으면 ErrTooLarge 로 멈춘다(limit<=0 이면 제한 없음).
func (c *Client) DownloadRange(ctx context.Context, path, session string, offset int64, ifRange string, open func(status int, h http.Header) (io.Writer, error), limit int64) (int64, http.Header, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", c.base+path, nil)
	if err != nil {
		return 0, nil, err
	}
	c.authHeaders(req, session)
	if offset > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
		if ifRange != "" {
			req.Header.Set("If-Range", ifRange)
		}
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if isCertError(err) {
			return 0, nil, &CertError{Err: err}
		}
		return 0, nil, err
	}
	defer resp.Body.Close()
	h := resp.Header.Clone()
	if resp.ContentLength >= 0 {
		h.Set("Content-Length", fmt.Sprint(resp.ContentLength))
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrBody))
		return 0, h, apiErrorOf(resp, data)
	}
	dst, err := open(resp.StatusCode, h)
	if err != nil {
		return 0, h, err
	}
	var r io.Reader = resp.Body
	if limit > 0 {
		r = io.LimitReader(resp.Body, limit+1)
	}
	n, err := io.Copy(dst, r)
	if err != nil {
		return n, h, err
	}
	if limit > 0 && n > limit {
		return n, h, ErrTooLarge
	}
	return n, h, nil
}

// ErrTooLarge 는 내려받는 본문이 기대한 크기를 넘었다는 오류다.
var ErrTooLarge = errors.New("baton: 응답 본문이 기대한 크기를 넘는다")

func (c *Client) authHeaders(req *http.Request, session string) {
	if c.cfg.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.cfg.Token)
	}
	if session != "" {
		req.Header.Set("X-Baton-Session", session)
	}
}
