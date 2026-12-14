package client

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// SessionState 는 sessions/<claude_session_id>.json 의 내용이다.
type SessionState struct {
	Name       string `json:"name"`
	SessionKey string `json:"session_key"`
	Server     string `json:"server"`
	Cursor     int64  `json:"cursor"`
	// EndedBySelf 는 SessionEnd 가 서버 등록을 끝냈다는 표식이다. 재개 때 재등록이 실패해 이 상태가 남아 있으면,
	// 다음 prompt 의 410 을 관리자 종료가 아니라 우리가 끝낸 것으로 보고 같은 키로 재등록을 시도한다.
	EndedBySelf bool `json:"ended_by_self,omitempty"`
	// TokenFP 는 등록 때 쓴 토큰의 지문(TokenFP)이다. 토큰을 바꾼 뒤 열려 있던 대화가 410 을 받았을 때 "토큰이 바뀌어 끊긴 것"인지 가려, 같은 키로 재등록하는 근거다.
	TokenFP string `json:"token_fp,omitempty"`
}

// TokenFP 는 토큰의 짧은 지문이다(상태 파일에만 둔다. 토큰 자체는 쓰지 않는다). 토큰이 비면 빈 문자열.
func TokenFP(token string) string {
	if token == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("baton-token-fp\x00" + token))
	return hex.EncodeToString(sum[:6])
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

// joinedPath 는 join 기록(joined/<sid>) 경로다. 이 파일이 있어야 세션이 baton 에 가입한 것이다.
// sessions/<sid>.json 은 키 캐시일 뿐이라 가입 여부의 근거가 아니다.
func joinedPath(dataDir, sid string) (string, error) {
	if dataDir == "" {
		return "", errors.New("baton: 데이터 디렉터리가 설정되지 않았다")
	}
	if !ValidSID(sid) {
		return "", fmt.Errorf("baton: 잘못된 session_ref: %q", sid)
	}
	return filepath.Join(dataDir, "joined", sid), nil
}

// IsJoined 는 이 세션이 join 했는지 본다. 경로가 잘못됐으면 false.
func IsJoined(dataDir, sid string) bool {
	p, err := joinedPath(dataDir, sid)
	if err != nil {
		return false
	}
	_, err = os.Stat(p)
	return err == nil
}

// AnyJoined 는 join 기록이 하나라도 있는지 본다. 없으면 /clear 인계 기록이 있을 수 없다.
func AnyJoined(dataDir string) bool {
	if dataDir == "" {
		return false
	}
	ents, err := os.ReadDir(filepath.Join(dataDir, "joined"))
	if err != nil {
		return false
	}
	for _, e := range ents {
		if !strings.HasPrefix(e.Name(), ".tmp-") {
			return true
		}
	}
	return false
}

// SetJoined 는 join 기록을 남긴다.
func SetJoined(dataDir, sid string) error {
	p, err := joinedPath(dataDir, sid)
	if err != nil {
		return err
	}
	return WriteFile0600(p, []byte(time.Now().UTC().Format(time.RFC3339)+"\n"))
}

// TouchJoined 는 join 기록의 mtime 을 지금으로 갱신한다(오래 열어 둔 대화가 90일 정리에 지워지지 않게).
// 기록이 없으면 아무것도 하지 않는다(없는 기록을 만들지 않는다).
func TouchJoined(dataDir, sid string, now time.Time) {
	if p, err := joinedPath(dataDir, sid); err == nil {
		_ = os.Chtimes(p, now, now)
	}
}

// StateModTime 은 상태 파일의 mtime 이다. 없으면 (zero, false).
func StateModTime(dataDir, sid string) (time.Time, bool) {
	p, err := StatePath(dataDir, sid)
	if err != nil {
		return time.Time{}, false
	}
	fi, err := os.Stat(p)
	if err != nil {
		return time.Time{}, false
	}
	return fi.ModTime(), true
}

// RemoveSession 은 join 기록과 상태 파일을 모두 지운다(leave·410·/clear 인계).
func RemoveSession(dataDir, sid string) {
	if p, err := joinedPath(dataDir, sid); err == nil {
		_ = os.Remove(p)
	}
	if p, err := StatePath(dataDir, sid); err == nil {
		_ = os.Remove(p)
	}
}

// Seen 은 seen/<sid>.json 의 내용이다. SessionStart 가 적격 세션에 한해 네트워크 없이 남긴다.
type Seen struct {
	CWD            string `json:"cwd"`
	TranscriptPath string `json:"transcript_path"`
	Source         string `json:"source"`
	At             string `json:"at"`
}

func seenPath(dataDir, sid string) (string, error) {
	if dataDir == "" {
		return "", errors.New("baton: 데이터 디렉터리가 설정되지 않았다")
	}
	if !ValidSID(sid) {
		return "", fmt.Errorf("baton: 잘못된 session_ref: %q", sid)
	}
	return filepath.Join(dataDir, "seen", sid+".json"), nil
}

// SaveSeen 은 seen 기록을 쓴다.
func SaveSeen(dataDir, sid string, s Seen) error {
	p, err := seenPath(dataDir, sid)
	if err != nil {
		return err
	}
	if s.At == "" {
		s.At = time.Now().UTC().Format(time.RFC3339)
	}
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return WriteFile0600(p, b)
}

// LoadSeen 은 seen 기록을 읽는다. 없으면 os.ErrNotExist 를 감싼 오류.
func LoadSeen(dataDir, sid string) (Seen, error) {
	var s Seen
	p, err := seenPath(dataDir, sid)
	if err != nil {
		return s, err
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return s, fmt.Errorf("baton: seen 기록이 손상됐다: %w", err)
	}
	return s, nil
}

// Carry 는 /clear 인계 기록이다. SessionEnd(reason=clear)가 옛 sid 를 남기고 SessionStart(source=clear)가 소비한다.
type Carry struct {
	OldSID        string `json:"old_sid"`
	TranscriptDir string `json:"transcript_dir,omitempty"`
	// Key 는 옛 대화의 세션 키다. 아무도 소비하지 않은 인계 기록을 정리할 때 그 키로 /end 를 보낸다.
	Key string    `json:"key,omitempty"`
	At  time.Time `json:"at"`
}

// 인계 기록의 유효 시간. pid 로 짝을 지으면 넉넉히, pid 를 모를 때(폴백)는 짧게 본다.
const (
	CarryMaxAge         = 60 * time.Second
	CarryFallbackMaxAge = 10 * time.Second
)

func carryDir(dataDir string) string { return filepath.Join(dataDir, "carry") }

// SaveCarry 는 인계 기록을 쓴다. pid>0 이면 carry/<pid>.json, 아니면 carry/nopid-<옛 sid>.json.
func SaveCarry(dataDir string, pid int, c Carry) error {
	if dataDir == "" || !ValidSID(c.OldSID) {
		return errors.New("baton: 인계 기록을 쓸 수 없다")
	}
	name := "nopid-" + c.OldSID + ".json"
	if pid > 0 {
		name = strconv.Itoa(pid) + ".json"
	}
	if c.At.IsZero() {
		c.At = time.Now()
	}
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return WriteFile0600(filepath.Join(carryDir(dataDir), name), b)
}

func readCarry(path string) (Carry, bool) {
	var c Carry
	b, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(b, &c) != nil || !ValidSID(c.OldSID) {
		return Carry{}, false
	}
	return c, true
}

// TakeCarry 는 인계 기록을 찾아 소비한다(파일을 지운다). 없거나 오래됐거나 모호하면 false.
// pid>0 이면 그 pid 의 기록만 본다. pid==0 이면 같은 transcript 디렉터리(dir)의 pid 없는 기록 중
// CarryFallbackMaxAge 안의 것이 정확히 하나일 때만 소비한다. 모호하면 인계하지 않는다.
func TakeCarry(dataDir string, pid int, dir string, now time.Time) (Carry, bool) {
	if dataDir == "" {
		return Carry{}, false
	}
	if pid > 0 {
		p := filepath.Join(carryDir(dataDir), strconv.Itoa(pid)+".json")
		c, ok := readCarry(p)
		if !ok {
			return Carry{}, false
		}
		_ = os.Remove(p)
		if now.Sub(c.At) > CarryMaxAge {
			return Carry{}, false
		}
		return c, true
	}
	if dir == "" {
		return Carry{}, false
	}
	ents, _ := os.ReadDir(carryDir(dataDir))
	var path string
	var found Carry
	n := 0
	for _, e := range ents {
		// 다른 소비자가 선점해 둔 nopid-*.json.claim 은 건너뛴다(집으면 같은 인계를 두 번 가져간다).
		if !strings.HasPrefix(e.Name(), "nopid-") || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		p := filepath.Join(carryDir(dataDir), e.Name())
		c, ok := readCarry(p)
		if !ok || now.Sub(c.At) > CarryMaxAge {
			_ = os.Remove(p)
			continue
		}
		if c.TranscriptDir != dir || now.Sub(c.At) > CarryFallbackMaxAge {
			continue
		}
		path, found = p, c
		n++
	}
	if n != 1 {
		return Carry{}, false
	}
	// 소비자가 둘이어도 한 쪽만 성공하도록 이름을 바꿔 선점한다.
	claim := path + ".claim"
	if err := os.Rename(path, claim); err != nil {
		return Carry{}, false
	}
	_ = os.Remove(claim)
	return found, true
}

// DropCarries 는 옛 대화가 sid 이거나 키가 key 인 인계 기록을 모두 지운다(key 가 비면 sid 만 본다).
// 그 대화가 되살아났거나 이미 다른 대화가 이어받았으면 인계 기록의 /end 정리가 살아 있는 키를 끊기 때문이다.
func DropCarries(dataDir, sid, key string) {
	if dataDir == "" {
		return
	}
	ents, _ := os.ReadDir(carryDir(dataDir))
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		p := filepath.Join(carryDir(dataDir), e.Name())
		c, ok := readCarry(p)
		if ok && (c.OldSID == sid || (key != "" && c.Key == key)) {
			_ = os.Remove(p)
		}
	}
}

// TakeStaleCarries 는 CarryMaxAge 가 지나도록 소비되지 않은 인계 기록을 지우며 최대 max 개 돌려준다.
// 인계가 실패한 옛 대화(다른 pid 등)는 서버에 유령 세션으로 남으므로, 호출자가 Key 로 /end 를 보낸다.
func TakeStaleCarries(dataDir string, now time.Time, max int) []Carry {
	if dataDir == "" {
		return nil
	}
	ents, _ := os.ReadDir(carryDir(dataDir))
	var out []Carry
	for _, e := range ents {
		if len(out) >= max || e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		p := filepath.Join(carryDir(dataDir), e.Name())
		c, ok := readCarry(p)
		if !ok || now.Sub(c.At) <= CarryMaxAge {
			continue
		}
		// 소비자가 둘이어도 한 쪽만 처리하도록 이름을 바꿔 선점한다.
		claim := p + ".claim"
		if err := os.Rename(p, claim); err != nil {
			continue
		}
		_ = os.Remove(claim)
		out = append(out, c)
	}
	return out
}

func currentPath(dataDir string, pid int) (string, error) {
	if dataDir == "" || pid <= 0 {
		return "", errors.New("baton: current 기록 경로를 만들 수 없다")
	}
	return filepath.Join(dataDir, "current", strconv.Itoa(pid)), nil
}

// SaveCurrent 는 Claude 프로세스(pid)가 지금 돌리는 대화의 sid 를 남긴다(current/<pid>).
// /clear·resume 으로 sid 가 바뀌면 옛 sid 의 대기자가 이 기록으로 자기가 낡았음을 안다.
func SaveCurrent(dataDir string, pid int, sid string) error {
	p, err := currentPath(dataDir, pid)
	if err != nil {
		return err
	}
	if !ValidSID(sid) {
		return fmt.Errorf("baton: 잘못된 session_ref: %q", sid)
	}
	return WriteFile0600(p, []byte(sid+"\n"))
}

// LoadCurrent 는 current/<pid> 의 sid 를 읽는다. 없거나 잘못됐으면 ("", false).
func LoadCurrent(dataDir string, pid int) (string, bool) {
	p, err := currentPath(dataDir, pid)
	if err != nil {
		return "", false
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return "", false
	}
	sid := strings.TrimSpace(string(b))
	if !ValidSID(sid) {
		return "", false
	}
	return sid, true
}

// TouchSeen 은 seen 기록의 mtime 을 지금으로 갱신한다(오래 열어 둔 세션이 정리되지 않게). 없으면 아무것도 안 한다.
func TouchSeen(dataDir, sid string, now time.Time) {
	if p, err := seenPath(dataDir, sid); err == nil {
		_ = os.Chtimes(p, now, now)
	}
}

// 정리 기준 나이와 디렉터리당 검사 상한.
const (
	SeenMaxAge    = 30 * 24 * time.Hour
	CarryGCAge    = time.Hour
	JoinedMaxAge  = 90 * 24 * time.Hour
	IdleMaxAge    = 7 * 24 * time.Hour
	CurrentMaxAge = 30 * 24 * time.Hour
	gcScanLimit   = 200
)

// GCStale 는 오래된 seen·carry·joined·idle·current 기록을 지운다(최선 노력). 디렉터리당 gcScanLimit 개까지만 본다.
func GCStale(dataDir string, now time.Time) {
	if dataDir == "" {
		return
	}
	for _, d := range []struct {
		sub string
		age time.Duration
	}{{"seen", SeenMaxAge}, {"carry", CarryGCAge}, {"joined", JoinedMaxAge}, {"idle", IdleMaxAge}, {"current", CurrentMaxAge}} {
		dir := filepath.Join(dataDir, d.sub)
		ents, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		if len(ents) > gcScanLimit {
			ents = ents[:gcScanLimit]
		}
		for _, e := range ents {
			if e.IsDir() {
				continue
			}
			if fi, err := e.Info(); err == nil && now.Sub(fi.ModTime()) > d.age {
				_ = os.Remove(filepath.Join(dir, e.Name()))
			}
		}
	}
}
