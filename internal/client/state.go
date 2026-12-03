package client

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
)

// SessionState 는 sessions/<claude_session_id>.json 의 내용이다.
type SessionState struct {
	Name       string `json:"name"`
	SessionKey string `json:"session_key"`
	Server     string `json:"server"`
	Cursor     int64  `json:"cursor"`
}

var sidRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// ValidSID 는 세션 id 가 파일 이름으로 안전한지 본다(경로 이탈 방지).
func ValidSID(sid string) bool { return sidRe.MatchString(sid) }

// StatePath 는 상태 파일 경로를 돌려준다.
func StatePath(dataDir, sid string) (string, error) {
	if dataDir == "" {
		return "", errors.New("baton: 데이터 디렉터리가 설정되지 않았다")
	}
	if !ValidSID(sid) {
		return "", fmt.Errorf("baton: 잘못된 session_ref: %q", sid)
	}
	return filepath.Join(dataDir, "sessions", sid+".json"), nil
}

// LoadState 는 상태 파일을 읽는다.
func LoadState(dataDir, sid string) (SessionState, error) {
	var st SessionState
	p, err := StatePath(dataDir, sid)
	if err != nil {
		return st, err
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return st, err
	}
	if err := json.Unmarshal(b, &st); err != nil {
		return st, fmt.Errorf("baton: 상태 파일이 손상됐다: %w", err)
	}
	if st.SessionKey == "" {
		return st, errors.New("baton: 상태 파일에 session_key 가 없다")
	}
	return st, nil
}

// SaveState 는 상태 파일을 0600, 디렉터리를 0700 으로 원자적으로 쓴다.
func SaveState(dataDir, sid string, st SessionState) error {
	p, err := StatePath(dataDir, sid)
	if err != nil {
		return err
	}
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return WriteFile0600(p, b)
}

// WriteFile0600 은 상위 디렉터리를 0700 으로 만들고 임시 파일에 쓴 뒤 이름을 바꾼다.
func WriteFile0600(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return err
	}
	if err := os.Chmod(name, 0o600); err != nil {
		os.Remove(name)
		return err
	}
	return os.Rename(name, path)
}
