package client

import (
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"syscall"
	"testing"
	"time"
)

// CA 체인 오류만 "CA 교체" 분류(CertError)이고, 호스트명·만료는 원문 그대로 둔다.
func TestIsCertErrorOnlyCAChain(t *testing.T) {
	if !isCertError(fmt.Errorf("x: %w", x509.UnknownAuthorityError{})) {
		t.Fatal("UnknownAuthority 는 CA 교체 분류여야 한다")
	}
	if isCertError(x509.HostnameError{}) || isCertError(x509.CertificateInvalidError{Reason: x509.Expired}) {
		t.Fatal("호스트명·만료는 CA 교체가 아니다")
	}
}

// IsUnreachable 은 네트워크 오류만 true 다.
func TestIsUnreachableNetworkOnly(t *testing.T) {
	refused := &url.Error{Op: "Get", URL: "https://x", Err: &net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}}
	for name, c := range map[string]struct {
		err  error
		want bool
	}{
		"연결 거부":   {refused, true},
		"시간 초과":   {&url.Error{Op: "Get", Err: os.ErrDeadlineExceeded}, true},
		"JSON 해석": {errors.New("invalid character"), false},
		"호스트명":    {&url.Error{Op: "Get", Err: x509.HostnameError{}}, false},
		"CA 오류":   {&CertError{Err: errors.New("x")}, false},
		"서버 응답":   {&APIError{Status: 500}, false},
		"nil":     {nil, false},
	} {
		if got := IsUnreachable(c.err); got != c.want {
			t.Errorf("%s: IsUnreachable = %v, 기대 %v", name, got, c.want)
		}
	}
}

// 쿨다운 기록의 시각이 미래면(시계 역행·깨진 기록) 쿨다운을 무시한다.
func TestServerDownIgnoresFutureRecord(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	NoteServerFailure(dir, now.Add(2*time.Hour))
	NoteServerFailure(dir, now.Add(2*time.Hour))
	if ServerDown(dir, now) {
		t.Fatal("미래 기록이 쿨다운을 잡고 있다")
	}
	NoteServerFailure(dir, now)
	NoteServerFailure(dir, now)
	if !ServerDown(dir, now.Add(time.Second)) {
		t.Fatal("정상 기록은 쿨다운이어야 한다")
	}
}
