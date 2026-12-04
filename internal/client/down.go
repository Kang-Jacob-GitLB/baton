package client

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// 서버 불통 쿨다운. 입력마다 도는 훅(prompt)이 서버가 응답하지 않을 때마다 시간 초과까지 기다리지 않도록,
// 연속 실패가 DownAfter 번 쌓이면 지수적으로 늘어나는 시간 동안 서버를 부르지 않는다.
// 상태는 DATA/server-down 에 두고(0600), 성공하면 지운다. 서버가 4xx·5xx 로 응답한 것은 불통이 아니다.
const (
	// DownAfter 는 쿨다운이 시작되는 연속 실패 수다(한두 번의 일시 오류로는 멈추지 않는다).
	DownAfter    = 2
	downBase     = 30 * time.Second
	downMax      = 5 * time.Minute
	downFileName = "server-down"
)

type downState struct {
	Fails int   `json:"fails"`
	Last  int64 `json:"last"` // 마지막 실패의 epoch 초
}

func downPath(dataDir string) string { return filepath.Join(dataDir, downFileName) }

func loadDown(dataDir string) downState {
	var st downState
	if dataDir == "" {
		return st
	}
	if b, err := os.ReadFile(downPath(dataDir)); err == nil {
		_ = json.Unmarshal(b, &st)
	}
	return st
}

// downFor 는 연속 실패 n 번째의 쿨다운 길이다(DownAfter 번째가 downBase, 이후 두 배씩, 상한 downMax).
func downFor(n int) time.Duration {
	if n < DownAfter {
		return 0
	}
	d := downBase
	for i := DownAfter; i < n && d < downMax; i++ {
		d *= 2
	}
	return min(d, downMax)
}

// ServerDown 은 지금이 서버 불통 쿨다운 안인지 본다(서버를 부르지 말아야 하면 true).
func ServerDown(dataDir string, now time.Time) bool {
	st := loadDown(dataDir)
	if st.Fails < DownAfter {
		return false
	}
	last := time.Unix(st.Last, 0)
	if last.After(now) { // 시계가 뒤로 갔거나 기록이 깨졌다: 쿨다운을 영원히 붙잡지 않는다
		return false
	}
	return now.Before(last.Add(downFor(st.Fails)))
}

// NoteServerFailure 는 연결 실패(시간 초과·거부·TLS 외 네트워크 오류)를 한 번 센다.
func NoteServerFailure(dataDir string, now time.Time) {
	if dataDir == "" {
		return
	}
	st := loadDown(dataDir)
	st.Fails++
	st.Last = now.Unix()
	if b, err := json.Marshal(st); err == nil {
		_ = WriteFile0600(downPath(dataDir), b)
	}
}

// NoteServerOK 는 서버가 응답했으니 쿨다운 기록을 지운다.
func NoteServerOK(dataDir string) {
	if dataDir == "" {
		return
	}
	if err := os.Remove(downPath(dataDir)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return
	}
}

// IsUnreachable 는 오류가 서버에 닿지 못한 것인지 알려 준다: 네트워크 오류(net.Error·연결 거부·시간 초과)만 해당한다.
// 서버 응답(APIError)·CA·인증서 오류·응답 해석 오류 같은 비-네트워크 오류는 쿨다운 대상이 아니다.
func IsUnreachable(err error) bool {
	if err == nil {
		return false
	}
	var ae *APIError
	var ce *CertError
	if errors.As(err, &ae) || errors.As(err, &ce) || isX509Error(err) {
		return false
	}
	var ne net.Error
	return errors.As(err, &ne) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, syscall.ECONNREFUSED)
}
