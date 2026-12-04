package store

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	passwordScheme = "pbkdf2-sha256"
	passwordSalt   = 16
	passwordKeyLen = 32

	// MinPasswordLen·MaxPasswordLen 은 비밀번호 길이 규칙이다(UTF-8 바이트).
	MinPasswordLen = 10
	MaxPasswordLen = 128

	// 저장된 해시의 반복 횟수 허용 범위(손상된 행이 서버를 오래 붙잡지 못하게 한다).
	minStoredIter = 1
	maxStoredIter = 10_000_000
)

// PasswordIterations 는 새 비밀번호 해시의 PBKDF2 반복 횟수다. 검증은 저장된 해시 안의 횟수를 쓴다.
// 시험에서만 낮춘다(운영 코드는 건드리지 않는다).
var PasswordIterations = 600000

// ErrWeakPassword 는 비밀번호가 규칙(10~128바이트, 아이디 미포함)에 맞지 않을 때의 오류다.
var ErrWeakPassword = errors.New("비밀번호가 규칙에 맞지 않다")

// CheckPassword 는 비밀번호 규칙을 검사한다: 10~128바이트, 아이디(대소문자 무시)를 포함하면 안 된다.
func CheckPassword(id, pw string) error {
	if len(pw) < MinPasswordLen || len(pw) > MaxPasswordLen {
		return fmt.Errorf("길이는 %d~%d바이트여야 한다: %w", MinPasswordLen, MaxPasswordLen, ErrWeakPassword)
	}
	if id != "" && strings.Contains(strings.ToLower(pw), strings.ToLower(id)) {
		return fmt.Errorf("아이디를 포함하면 안 된다: %w", ErrWeakPassword)
	}
	return nil
}

// HashPassword 는 "pbkdf2-sha256$<반복>$<b64 salt>$<b64 hash>" 형식의 해시를 만든다. 수백 ms 걸리니 트랜잭션 밖에서 부른다.
func HashPassword(pw string) (string, error) {
	salt := make([]byte, passwordSalt)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	iter := PasswordIterations
	key, err := pbkdf2.Key(sha256.New, pw, salt, iter, passwordKeyLen)
	if err != nil {
		return "", err
	}
	enc := base64.RawStdEncoding
	return passwordScheme + "$" + strconv.Itoa(iter) + "$" + enc.EncodeToString(salt) + "$" + enc.EncodeToString(key), nil
}

var (
	dummyOnce sync.Once
	dummyHash string
)

// VerifyPassword 는 비밀번호가 저장된 해시와 맞는지 상수 시간으로 비교한다. stored 가 비었거나 해석할 수 없으면
// (없는 사람·비밀번호 미설정) 더미 해시로 같은 비용을 치르고 false 를 돌려준다(응답 시간으로 존재가 드러나지 않게).
func VerifyPassword(stored, pw string) bool {
	iter, salt, want, ok := parsePasswordHash(stored)
	if !ok {
		dummyOnce.Do(func() { dummyHash, _ = HashPassword("dummy-password-for-timing") })
		iter, salt, want, _ = parsePasswordHash(dummyHash)
		got, _ := pbkdf2.Key(sha256.New, pw, salt, iter, passwordKeyLen)
		subtle.ConstantTimeCompare(got, want)
		return false
	}
	got, err := pbkdf2.Key(sha256.New, pw, salt, iter, len(want))
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(got, want) == 1
}

func parsePasswordHash(s string) (iter int, salt, key []byte, ok bool) {
	parts := strings.Split(s, "$")
	if len(parts) != 4 || parts[0] != passwordScheme {
		return 0, nil, nil, false
	}
	iter, err := strconv.Atoi(parts[1])
	if err != nil || iter < minStoredIter || iter > maxStoredIter {
		return 0, nil, nil, false
	}
	enc := base64.RawStdEncoding
	salt, err1 := enc.DecodeString(parts[2])
	key, err2 := enc.DecodeString(parts[3])
	if err1 != nil || err2 != nil || len(salt) == 0 || len(key) == 0 {
		return 0, nil, nil, false
	}
	return iter, salt, key, true
}

// PasswordHash 는 사람의 저장된 비밀번호 해시를 돌려준다. 없는 사람이면 exists=false, 미설정이면 ""(exists=true).
func (t *Tx) PasswordHash(id string) (hash string, exists bool, err error) {
	err = t.tx.QueryRow(`SELECT pw_hash FROM persons WHERE id=?`, id).Scan(&hash)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return hash, err == nil, err
}

// SetupCooldown 은 login/setup 으로 비밀번호를 정한 뒤 토큰 재발급을 막는 시간이다(토큰 탈취자가 setup 을 선점하고 곧바로
// 토큰을 바꿔 주인을 잠그는 것을 막는다). 가입 초대·재설정 초대·CLI 로 정한 비밀번호에는 적용하지 않는다.
const SetupCooldown = 24 * time.Hour

// SetPassword 는 비밀번호 해시를 무조건 덮어쓴다(가입·재설정 초대처럼 권한이 이미 확인된 경로). 없는 사람이면 ErrNotFound.
// setup 경로 표시(pw_set_via)는 지운다.
func (t *Tx) SetPassword(id, hash string) error { return t.SetPasswordVia(id, hash, "") }

// SetPasswordVia 는 SetPassword 에 경로 표시(pw_set_via)를 준다. "setup" 이면 setup 과 같은 24시간 토큰 발급 지연(SetupCooldown)이 걸린다
// (토큰이 하나도 없는 사람이 링크만으로 재설정한 경우). 비활성화된 사람에게 비밀번호를 정하는 것은 ErrPersonDisabled 다(지우는 것, hash=="" 은 허용).
func (t *Tx) SetPasswordVia(id, hash, via string) error {
	if hash != "" {
		if err := t.checkEnabled(id); err != nil {
			return err
		}
	}
	r, err := t.tx.Exec(`UPDATE persons SET pw_hash=?, pw_set_at=?, pw_set_via=? WHERE id=?`, hash, ts(t.now), via, id)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return fmt.Errorf("사람 %q 이 없다: %w", id, ErrNotFound)
	}
	return nil
}

// SetPasswordIf 는 저장된 해시가 old 와 같을 때만(경합 확인) 바꾼다. 바꿨으면 true. old=="" 면 미설정일 때만이다.
// 아직 지연 중인 setup 표시와 그 시각은 그대로 둔다(비밀번호를 바꿔 재발급 지연을 풀 수 없다). 지연이 끝났으면 표시를 지운다.
func (t *Tx) SetPasswordIf(id, old, hash string) (bool, error) {
	if err := t.checkEnabled(id); err != nil {
		return false, err
	}
	keep := `(pw_set_via='setup' AND pw_set_at>?)`
	cut := ts(t.now.Add(-SetupCooldown))
	r, err := t.tx.Exec(`UPDATE persons SET pw_hash=?,
		pw_set_at=CASE WHEN `+keep+` THEN pw_set_at ELSE ? END,
		pw_set_via=CASE WHEN `+keep+` THEN 'setup' ELSE '' END
		WHERE id=? AND pw_hash=?`, hash, cut, ts(t.now), cut, id, old)
	if err != nil {
		return false, err
	}
	n, _ := r.RowsAffected()
	return n == 1, nil
}

// SetPasswordSetup 은 비밀번호가 없는 사람의 비밀번호를 login/setup 으로 정한다(미설정일 때만). 바꿨으면 true.
func (t *Tx) SetPasswordSetup(id, hash string) (bool, error) {
	if err := t.checkEnabled(id); err != nil {
		return false, err
	}
	r, err := t.tx.Exec(`UPDATE persons SET pw_hash=?, pw_set_at=?, pw_set_via='setup' WHERE id=? AND pw_hash=''`, hash, ts(t.now), id)
	if err != nil {
		return false, err
	}
	n, _ := r.RowsAffected()
	return n == 1, nil
}

// ReissueCooldown 은 setup 으로 비밀번호를 정한 뒤 토큰 재발급이 막힌 남은 시간을 돌려준다. 막혀 있지 않으면 0.
func (t *Tx) ReissueCooldown(id string) (time.Duration, error) {
	var via string
	var at int64
	err := t.tx.QueryRow(`SELECT pw_set_via, pw_set_at FROM persons WHERE id=?`, id).Scan(&via, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil || via != "setup" {
		return 0, err
	}
	if left := fromTS(at).Add(SetupCooldown).Sub(t.now); left > 0 {
		return left, nil
	}
	return 0, nil
}
