// Package fetch 는 서버 /dist 에서 CA 와 본 바이너리를 받아 DATA 에 설치한다(DIST 8.5).
// 선반입(hook wait)과 CA 재수령(hook session-start)이 쓴다. 런처(cmd/baton-launcher)는 이 패키지를 쓰지 않고 같은 계약을 따로 구현한다.
package fetch

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"baton/internal/client"
)

const (
	maxBinary   = 64 << 20 // 응답 상한
	maxCA       = 1 << 20
	httpTimeout = 120 * time.Second
	lockWait    = 60 * time.Second
)

// Fetcher 는 /dist 다운로드 설정이다.
type Fetcher struct {
	Server   string      // https://host:port
	TLS      *tls.Config // 바이너리용: ca.pem 으로 핀(client.TLSConfig). CA 수령에는 쓰지 않는다.
	DataDir  string
	CAPath   string        // FetchCA 가 쓰는 위치. 비면 DATA/ca.pem
	LockWait time.Duration // 0 이면 60초
}

// BinPath 는 내용 주소 본 바이너리 경로다(버전 간 공유 계약 DIST 8.3-1).
func BinPath(dataDir, sha, goos string) string {
	return filepath.Join(dataDir, "bin", "v", sha, ExeName(goos))
}

func httpClient(tc *tls.Config) *http.Client {
	return &http.Client{
		Transport: &http.Transport{Proxy: nil, TLSClientConfig: tc},
		Timeout:   httpTimeout,
		// 리다이렉트는 따르지 않는다(핀 대상 서버 밖으로 나가지 않는다).
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// statusError 는 /dist 가 돌려준 오류 응답이다. Code 는 not_found·ca_unavailable·dist_disabled·busy 등.
type statusError struct {
	Status int
	Code   string
	Path   string
}

func (e *statusError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("서버 응답 %d %s: %s", e.Status, e.Code, e.Path)
	}
	return fmt.Sprintf("서버 응답 %d: %s", e.Status, e.Path)
}

// get 은 path 를 GET 해 응답 본문을 limit 바이트까지 w 로 복사한다.
func (f Fetcher) get(ctx context.Context, tc *tls.Config, path string, limit int64, w io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, httpTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(f.Server, "/")+path, nil)
	if err != nil {
		return err
	}
	resp, err := httpClient(tc).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		se := &statusError{Status: resp.StatusCode, Path: path}
		var eb struct {
			Error string `json:"error"`
		}
		if b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096)); json.Unmarshal(b, &eb) == nil {
			se.Code = eb.Error
		}
		return se
	}
	n, err := io.Copy(w, io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return err
	}
	if n > limit {
		return fmt.Errorf("응답이 상한(%d바이트)을 넘었다: %s", limit, path)
	}
	return nil
}

// downloadVerified 는 path 를 DATA/bin 안 임시 파일로 받아 SHA-256 을 확인하고 mode 로 만든 뒤 dst 로 rename 한다.
// 검증에 실패하면 임시 파일을 지우고 dst 는 만들지 않는다.
func (f Fetcher) downloadVerified(ctx context.Context, tc *tls.Config, path string, limit int64, want, dst string, mode os.FileMode) error {
	binDir := filepath.Join(f.DataDir, "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(binDir, ".tmp-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	h := sha256.New()
	err = f.get(ctx, tc, path, limit, io.MultiWriter(tmp, h))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		return fmt.Errorf("받은 바이트의 SHA-256 이 다르다(받은 값 앞 12자 %s)", got[:12])
	}
	if err := os.Chmod(tmp.Name(), mode); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), dst)
}

// FetchCA 는 /dist/ca.pem 을 인증서 검증 없이 받되 바이트의 SHA-256 이 wantSHA 와 같을 때만 DATA/ca.pem 으로 교체한다.
// 지문이 다르면 client.ErrCAMismatch 를 감싼 오류를 돌려주고 기존 파일은 건드리지 않는다.
func (f Fetcher) FetchCA(ctx context.Context, wantSHA string) error {
	wantSHA = client.NormalizeSHA(wantSHA)
	if !ValidSHA(wantSHA) {
		return errors.New("ca_sha256 형식 오류(소문자 hex 64자)")
	}
	if err := os.MkdirAll(f.DataDir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(f.DataDir, ".ca-tmp-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	h := sha256.New()
	// 인증서 검증 없이 받는 것은 지문 대조가 진위를 보장하기 때문이다(DIST 8.5-4).
	tc := &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS13}
	err = f.get(ctx, tc, "/dist/ca.pem", maxCA, io.MultiWriter(tmp, h))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != wantSHA {
		return fmt.Errorf("%w (서버가 준 ca.pem 앞 12자 %s)", client.ErrCAMismatch, got[:12])
	}
	if err := os.Chmod(tmp.Name(), 0o644); err != nil {
		return err
	}
	dst := f.CAPath
	if dst == "" {
		dst = filepath.Join(f.DataDir, "ca.pem")
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), dst)
}

// Install 은 SHA 로 지정한 본 바이너리를 DATA/bin/v/<sha>/ 에 설치한다. 대상 파일이 이미 있고 SHA-256 이 맞으면 아무것도 받지 않는다.
// 있어도 SHA 가 다르면(손상·변조) 다시 받아 교체한다.
// 잠금(DIST 8.3-3)을 쥔 뒤 다시 확인하므로 동시에 여러 프로세스가 불러도 다운로드는 한 번이다.
func (f Fetcher) Install(ctx context.Context, sha, goos string) (string, error) {
	sha = strings.ToLower(sha)
	if !ValidSHA(sha) {
		return "", errors.New("SHA 형식 오류")
	}
	if f.TLS == nil {
		return "", errors.New("TLS 설정이 없다")
	}
	dst := BinPath(f.DataDir, sha, goos)
	if fileMatches(dst, sha) {
		return dst, nil
	}
	wait := f.LockWait
	if wait == 0 {
		wait = lockWait
	}
	release, err := Lock(ctx, f.DataDir, wait)
	if err != nil {
		if fileMatches(dst, sha) { // 잠금 보유자가 끝내 설치했을 수 있다.
			return dst, nil
		}
		return "", err
	}
	defer release()
	if fileMatches(dst, sha) {
		return dst, nil
	}
	if err := f.downloadVerified(ctx, f.TLS, "/dist/sha256/"+sha, maxBinary, sha, dst, 0o755); err != nil {
		_ = os.Remove(filepath.Dir(dst)) // 빈 디렉터리만 지워진다.
		return "", err
	}
	return dst, nil
}

// fileMatches 는 p 가 정규 파일이고 SHA-256 이 want 와 같은지 본다.
func fileMatches(p, want string) bool {
	f, err := os.Open(p)
	if err != nil {
		return false
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return false
	}
	h := sha256.New()
	if _, err := io.Copy(h, io.LimitReader(f, maxBinary+1)); err != nil {
		return false
	}
	return hex.EncodeToString(h.Sum(nil)) == want
}
