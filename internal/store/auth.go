package store

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// PersonIDRe 는 사람 id 규칙이다(PLAN 5.5).
var PersonIDRe = regexp.MustCompile(`^[a-z][a-z0-9]{1,15}$`)

const (
	// TokenTTL 은 토큰 수명이다: 마지막 사용(없으면 발급) 뒤 180일. 인증에 성공하면 만료일을 now+TokenTTL 로 민다.
	TokenTTL = 180 * 24 * time.Hour
	// tokenSlideEvery 는 만료일을 미는 최소 간격이다(하루에 한 번만 바뀐다).
	tokenSlideEvery = 24 * time.Hour
	// TokenMaxLife 는 슬라이딩 연장과 무관한 발급일 기준 절대 수명이다(훔친 토큰이 계속 쓰이는 것으로 영구화되지 않게).
	TokenMaxLife = 365 * 24 * time.Hour
	// MaxActiveTokens 는 사람당 활성 토큰 상한이다(PC 마다 하나).
	MaxActiveTokens = 5
	// MaxTokenLabel 은 토큰 라벨의 최대 길이(룬)다.
	MaxTokenLabel   = 40
	prefixSecretLen = 6
)

// ReservedPersonIDs 는 감사 actor 로 쓰는 예약 id 다. 사람 id 로 만들 수 없다.
var ReservedPersonIDs = map[string]bool{"cli": true, "system": true, "anonymous": true}

// ErrReservedID 는 예약 id 로 사람을 만들려 할 때의 오류다.
var ErrReservedID = errors.New("예약된 id 다")

var ErrTooManyTokens = fmt.Errorf("활성 토큰이 이미 최대(%d개)다", MaxActiveTokens)

// ErrPersonDisabled 는 비활성화(퇴사)된 사람에게 토큰·초대·비밀번호를 만들려 할 때의 오류다(스토어 단 방어선).
var ErrPersonDisabled = errors.New("비활성화된 사람이다")

// checkEnabled 는 사람이 비활성화돼 있으면 ErrPersonDisabled 를 돌려준다.
func (t *Tx) checkEnabled(id string) error {
	dis, err := t.PersonDisabled(id)
	if err != nil {
		return err
	}
	if dis {
		return fmt.Errorf("사람 %q: %w", id, ErrPersonDisabled)
	}
	return nil
}

// ErrInvalidLabel 은 토큰 라벨이 규칙(최대 40자, 제어문자 없음)을 어길 때의 오류다.
var ErrInvalidLabel = errors.New("라벨은 40자 이하이고 제어·서식 문자(방향 전환·폭 0 등)를 포함할 수 없다")

// CleanLabel 은 라벨의 앞뒤 공백을 지우고 규칙을 확인한다.
func CleanLabel(l string) (string, error) {
	l = strings.TrimSpace(l)
	if utf8.RuneCountInString(l) > MaxTokenLabel || strings.IndexFunc(l, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) >= 0 {
		return "", ErrInvalidLabel
	}
	return l, nil
}

// HashToken 은 토큰 평문의 SHA-256 hex 다.
func HashToken(tok string) string {
	h := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(h[:])
}

// HashKey 는 session_key 의 해시다.
func HashKey(key string) string { return HashToken(key) }

type Token struct {
	Hash     string
	Person   string
	Prefix   string
	Issued   time.Time
	Expires  time.Time
	Revoked  time.Time
	LastUsed time.Time
	LastIP   string
	Label    string

	// EndedSessions 는 회수하면서 종료한 살아 있는 세션 수다(회수 직후에만 채워진다).
	EndedSessions int
}

func (t *Tx) AddPerson(id string) error {
	if !PersonIDRe.MatchString(id) {
		return fmt.Errorf("사람 id 는 %s 규칙이어야 한다", PersonIDRe)
	}
	if ReservedPersonIDs[id] {
		return fmt.Errorf("사람 id %q: %w", id, ErrReservedID)
	}
	_, err := t.tx.Exec(`INSERT INTO persons(id, created) VALUES(?,?)`, id, ts(t.now))
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return ErrExists
		}
		return err
	}
	return nil
}

func (t *Tx) PersonExists(id string) (bool, error) {
	var n int
	err := t.tx.QueryRow(`SELECT COUNT(*) FROM persons WHERE id=?`, id).Scan(&n)
	return n > 0, err
}

// PersonDisabled 는 사람이 비활성화(퇴사)됐는지 알려 준다. 없는 사람은 false.
func (t *Tx) PersonDisabled(id string) (bool, error) {
	var n int
	err := t.tx.QueryRow(`SELECT COUNT(*) FROM persons WHERE id=? AND disabled=1`, id).Scan(&n)
	return n > 0, err
}

// DisablePerson 은 사람을 비활성화하고 접근 수단을 모두 회수한다: 활성 토큰(그 토큰의 Claude 세션 포함)·남은 살아 있는 세션·
// 개인·관리 콘솔 세션·대기 초대·비밀번호. 이미 비활성이어도 같은 정리를 다시 한다(멱등). 없는 사람이면 ErrNotFound.
func (t *Tx) DisablePerson(id string) (DisableResult, error) {
	var r DisableResult
	res, err := t.tx.Exec(`UPDATE persons SET disabled=1, disabled_at=CASE WHEN disabled=1 THEN disabled_at ELSE ? END WHERE id=?`, ts(t.now), id)
	if err != nil {
		return r, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return r, fmt.Errorf("사람 %q 이 없다: %w", id, ErrNotFound)
	}
	if r.Revoked, r.EndedSessions, err = t.RevokeAllTokens(id); err != nil {
		return r, err
	}
	names, err := t.EndSessionsByPerson(id)
	if err != nil {
		return r, err
	}
	r.EndedSessions += len(names)
	if r.ConsoleSessions, err = t.DeleteConsoleSessionsByPerson(id); err != nil {
		return r, err
	}
	if _, err = t.DeleteAdminSessionsByPerson(id); err != nil {
		return r, err
	}
	if r.InvitesRevoked, err = t.RevokeInvites(id); err != nil {
		return r, err
	}
	// 모든 방에서 내보낸다(재활성화해도 되살리지 않는다). 방 자체와 owner 표기는 그대로 둔다: 관리자가 owner 를 지정한다.
	if r.Rooms, err = t.RemoveFromAllRooms(id); err != nil {
		return r, err
	}
	// 러너 번호를 반납한다. 재활성화해도 되살리지 않고, 다시 가입(초대 redeem)할 때 새로 정한다.
	if _, err = t.tx.Exec(`UPDATE persons SET runner=NULL WHERE id=?`, id); err != nil {
		return r, err
	}
	return r, t.SetPassword(id, "")
}

// DisableResult 는 DisablePerson 이 정리한 수다.
type DisableResult struct {
	Revoked, EndedSessions, ConsoleSessions, InvitesRevoked int
	Rooms                                                   []string // 내보낸 방의 슬러그
}

// EnablePerson 은 비활성화를 푼다(토큰·비밀번호는 복구하지 않는다: 다시 가입 초대가 필요하다). 없는 사람이면 ErrNotFound.
func (t *Tx) EnablePerson(id string) error {
	r, err := t.tx.Exec(`UPDATE persons SET disabled=0, disabled_at=0 WHERE id=?`, id)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return fmt.Errorf("사람 %q 이 없다: %w", id, ErrNotFound)
	}
	// 러너는 되살리지 않는다: 비밀번호가 비어 있어 다시 가입(초대 redeem)해야 하고, 그때 배정받는다.
	return nil
}

// PersonAdmin 은 사람이 웹 콘솔 관리자인지 알려 준다. 없는 사람은 false.
func (t *Tx) PersonAdmin(id string) (bool, error) {
	var n int
	err := t.tx.QueryRow(`SELECT COUNT(*) FROM persons WHERE id=? AND admin=1`, id).Scan(&n)
	return n > 0, err
}

// SetPersonAdmin 은 관리자 표시를 켜고 끈다. 없는 사람이면 ErrNotFound.
func (t *Tx) SetPersonAdmin(id string, on bool) error {
	v := 0
	if on {
		v = 1
	}
	r, err := t.tx.Exec(`UPDATE persons SET admin=? WHERE id=?`, v, id)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return fmt.Errorf("사람 %q 이 없다: %w", id, ErrNotFound)
	}
	if on { // 관리자는 팀원이 아니므로 러너 번호를 반납한다
		_, err = t.tx.Exec(`UPDATE persons SET runner=NULL WHERE id=?`, id)
	}
	return err
}

// PersonRow 는 관리 화면의 사람 한 명이다. InviteStatus 는 가장 최근 가입 초대의 상태(없으면 "none")다.
type PersonRow struct {
	ID           string
	Admin        bool
	Disabled     bool
	PasswordSet  bool
	Created      time.Time
	ActiveTokens int
	LiveSessions int
	InviteStatus string
	InviteExpiry time.Time
	InviteUsedAt time.Time
}

// AdminPersons 는 모든 사람의 관리 정보를 id 순으로 돌려준다.
func (t *Tx) AdminPersons() ([]PersonRow, error) {
	rows, err := t.tx.Query(`SELECT p.id, p.admin, p.disabled, p.created, p.pw_hash<>'',
		(SELECT COUNT(*) FROM tokens k WHERE k.person=p.id AND k.revoked=0 AND k.expires>?1),
		(SELECT COUNT(*) FROM sessions s WHERE s.person=p.id AND s.kind='claude' AND s.state<>'ended')
		FROM persons p ORDER BY p.id`, ts(t.now))
	if err != nil {
		return nil, err
	}
	var out []PersonRow
	for rows.Next() {
		var p PersonRow
		var adm, dis, pw int
		var cr int64
		if err := rows.Scan(&p.ID, &adm, &dis, &cr, &pw, &p.ActiveTokens, &p.LiveSessions); err != nil {
			rows.Close()
			return nil, err
		}
		p.Admin, p.Disabled, p.PasswordSet, p.Created = adm != 0, dis != 0, pw != 0, fromTS(cr)
		out = append(out, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	invs, err := t.ListInvites() // 최신순
	if err != nil {
		return nil, err
	}
	latest := map[string]Invite{}
	for _, i := range invs {
		if _, ok := latest[i.Person]; !ok && i.Kind == InviteJoin { // 상태 표시는 가입 초대만 본다(재설정 링크가 덮어쓰지 않게)
			latest[i.Person] = i
		}
	}
	for k := range out {
		p := &out[k]
		p.InviteStatus = "none"
		if i, ok := latest[p.ID]; ok {
			p.InviteStatus, p.InviteExpiry, p.InviteUsedAt = i.Status(t.now), i.Expires, i.UsedAt
		}
	}
	return out, nil
}

// Persons 는 활성(비활성화되지 않은) 사람 id 를 id 순으로 돌려준다.
func (t *Tx) Persons() ([]string, error) {
	rows, err := t.tx.Query(`SELECT id FROM persons WHERE disabled=0 ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// IssueToken 은 새 토큰을 만들어 해시만 저장하고 평문을 돌려준다.
func (t *Tx) IssueToken(person string) (string, error) { return t.IssueTokenLabel(person, "") }

// IssueTokenLabel 은 IssueToken 에 PC 이름 같은 라벨을 붙인다(CleanLabel 을 통과한 값이어야 한다).
func (t *Tx) IssueTokenLabel(person, label string) (string, error) {
	ok, err := t.PersonExists(person)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", fmt.Errorf("사람 %q 이 없다: %w", person, ErrNotFound)
	}
	if err := t.checkEnabled(person); err != nil {
		return "", err
	}
	var active int
	if err := t.tx.QueryRow(`SELECT COUNT(*) FROM tokens WHERE person=? AND revoked=0 AND expires>?`,
		person, ts(t.now)).Scan(&active); err != nil {
		return "", err
	}
	if active >= MaxActiveTokens {
		return "", ErrTooManyTokens
	}
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	secret := base64.RawURLEncoding.EncodeToString(raw[:]) // 43자
	tok := "btk_" + person + "_" + secret
	prefix := "btk_" + person + "_" + secret[:prefixSecretLen]
	t.tokens = true
	_, err = t.tx.Exec(`INSERT INTO tokens(hash, person, prefix, label, issued, expires) VALUES(?,?,?,?,?,?)`,
		HashToken(tok), person, prefix, label, ts(t.now), ts(t.now.Add(TokenTTL)))
	if err != nil {
		return "", err
	}
	return tok, nil
}

// LookupToken 은 해시로 유효(미회수·미만료) 토큰을 찾는다.
func (t *Tx) LookupToken(hash string) (Token, bool, error) {
	var tk Token
	var iss, exp, rev, lu int64
	err := t.tx.QueryRow(`SELECT hash, person, prefix, label, issued, expires, revoked, last_used, last_ip FROM tokens
		WHERE hash=? AND revoked=0 AND expires>?`, hash, ts(t.now)).
		Scan(&tk.Hash, &tk.Person, &tk.Prefix, &tk.Label, &iss, &exp, &rev, &lu, &tk.LastIP)
	if errors.Is(err, sql.ErrNoRows) {
		return Token{}, false, nil
	}
	if err != nil {
		return Token{}, false, err
	}
	tk.Issued, tk.Expires, tk.Revoked, tk.LastUsed = fromTS(iss), fromTS(exp), fromTS(rev), fromTS(lu)
	return tk, true, nil
}

// TouchToken 은 last_used·last_ip 를 갱신한다(IP 가 바뀌었거나 1분 넘게 지났을 때만 쓴다).
// 만료일이 now+TokenTTL 보다 하루 넘게 앞서 있으면 now+TokenTTL 로 민다(그래서 만료일은 하루에 한 번만 바뀌고 줄지 않는다).
func (t *Tx) TouchToken(hash, ip string) error {
	full := ts(t.now.Add(TokenTTL))
	maxLife := int64(TokenMaxLife) // issued 는 UnixNano 라 같은 단위다
	_, err := t.tx.Exec(`UPDATE tokens SET last_used=?, last_ip=?,
		expires=CASE WHEN expires<? AND expires<issued+? THEN MIN(?, issued+?) ELSE expires END WHERE hash=?`,
		ts(t.now), ip, ts(t.now.Add(TokenTTL-tokenSlideEvery)), maxLife, full, maxLife, hash)
	return err
}

// TokenInfo 는 토큰 목록의 한 줄이다(평문·해시는 없다). ID 는 prefix 다.
type TokenInfo struct {
	ID       string
	Label    string
	Issued   time.Time
	LastUsed time.Time
	LastIP   string
	Expires  time.Time
	Hash     string // 서버 내부 비교용. 응답에 싣지 않는다
}

// ListTokens 는 사람의 활성(미회수·미만료) 토큰을 발급 최신순으로 돌려준다.
func (t *Tx) ListTokens(person string) ([]TokenInfo, error) {
	rows, err := t.tx.Query(`SELECT hash, prefix, label, issued, last_used, expires, last_ip FROM tokens
		WHERE person=? AND revoked=0 AND expires>? ORDER BY issued DESC, rowid DESC`, person, ts(t.now))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TokenInfo
	for rows.Next() {
		var k TokenInfo
		var iss, lu, ex int64
		if err := rows.Scan(&k.Hash, &k.ID, &k.Label, &iss, &lu, &ex, &k.LastIP); err != nil {
			return nil, err
		}
		k.Issued, k.LastUsed, k.Expires = fromTS(iss), fromTS(lu), fromTS(ex)
		out = append(out, k)
	}
	return out, rows.Err()
}

// RevokeOwnToken 은 사람 소유의 활성 토큰 1개를 prefix(ID) 정확히 일치로 회수한다. 없으면 ok=false.
// 그 토큰으로 등록한 Claude 세션을 종료하고 묶인 콘솔 세션을 지운다.
func (t *Tx) RevokeOwnToken(person, id string) (Token, bool, error) {
	var h string
	err := t.tx.QueryRow(`SELECT hash FROM tokens WHERE person=? AND prefix=? AND revoked=0 AND expires>?`, person, id, ts(t.now)).Scan(&h)
	if errors.Is(err, sql.ErrNoRows) {
		return Token{}, false, nil
	}
	if err != nil {
		return Token{}, false, err
	}
	return t.RevokeHash(h)
}

// RevokeAllExcept 는 사람의 활성 토큰 중 keepHash 가 아닌 것을 모두 회수한다(keepHash 가 비면 전부). 회수한 수와 종료한 Claude 세션 수를 돌려준다.
func (t *Tx) RevokeAllExcept(person, keepHash string) (revoked, ended int, err error) {
	list, err := t.ListTokens(person)
	if err != nil {
		return 0, 0, err
	}
	for _, k := range list {
		if k.Hash == keepHash {
			continue
		}
		tk, did, err := t.RevokeHash(k.Hash)
		if err != nil {
			return 0, 0, err
		}
		if did {
			revoked++
			ended += tk.EndedSessions
		}
	}
	return revoked, ended, nil
}

// RevokeAllAccess 는 계정 침해 대응이다: 활성 토큰 전부·콘솔 세션·대기 초대를 회수하고 비밀번호를 지운다(복구는 새 가입 초대).
// 콘솔 "전부 회수"와 CLI `token revoke --all` 이 같이 쓴다.
func (t *Tx) RevokeAllAccess(person string) (DisableResult, error) {
	var r DisableResult
	var err error
	if r.Revoked, r.EndedSessions, err = t.RevokeAllTokens(person); err != nil {
		return r, err
	}
	if r.ConsoleSessions, err = t.DeleteConsoleSessionsByPerson(person); err != nil {
		return r, err
	}
	if r.InvitesRevoked, err = t.RevokeInvites(person); err != nil {
		return r, err
	}
	return r, t.SetPassword(person, "")
}

// ActiveTokenCount 는 사람의 활성 토큰 수다.
func (t *Tx) ActiveTokenCount(person string) (n int, err error) {
	err = t.tx.QueryRow(`SELECT COUNT(*) FROM tokens WHERE person=? AND revoked=0 AND expires>?`, person, ts(t.now)).Scan(&n)
	return
}

// RevokeHash 는 해시와 일치하는 활성 토큰을 회수한다. 회수했으면 그 token 을 돌려준다.
func (t *Tx) RevokeHash(hash string) (Token, bool, error) {
	tk, ok, err := t.LookupToken(hash)
	if err != nil || !ok {
		return Token{}, false, err
	}
	t.tokens = true
	if _, err = t.tx.Exec(`UPDATE tokens SET revoked=? WHERE hash=?`, ts(t.now), hash); err != nil {
		return Token{}, false, err
	}
	if _, err = t.tx.Exec(`DELETE FROM console_sessions WHERE token_hash=?`, hash); err != nil {
		return Token{}, false, err
	}
	tk.EndedSessions, err = t.endForRevokedToken(hash, tk.Person)
	return tk, err == nil, err
}

// RevokePrefix 는 prefix("btk_<person>_<앞 6자>" 의 앞부분)로 활성 토큰 정확히 1개를 회수한다.
func (t *Tx) RevokePrefix(prefix string) (Token, error) {
	if len(prefix) < len("btk_ab_")+2 {
		return Token{}, errors.New("prefix 가 너무 짧다")
	}
	rows, err := t.tx.Query(`SELECT hash, person, prefix FROM tokens WHERE revoked=0`)
	if err != nil {
		return Token{}, err
	}
	var hits []Token
	for rows.Next() {
		var tk Token
		if err := rows.Scan(&tk.Hash, &tk.Person, &tk.Prefix); err != nil {
			rows.Close()
			return Token{}, err
		}
		if strings.HasPrefix(tk.Prefix, prefix) {
			hits = append(hits, tk)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return Token{}, err
	}
	switch len(hits) {
	case 0:
		return Token{}, ErrNotFound
	case 1:
		t.tokens = true
		if _, err := t.tx.Exec(`UPDATE tokens SET revoked=? WHERE hash=?`, ts(t.now), hits[0].Hash); err != nil {
			return Token{}, err
		}
		var err error
		if _, err = t.tx.Exec(`DELETE FROM console_sessions WHERE token_hash=?`, hits[0].Hash); err != nil {
			return Token{}, err
		}
		hits[0].EndedSessions, err = t.endForRevokedToken(hits[0].Hash, hits[0].Person)
		return hits[0], err
	}
	return Token{}, fmt.Errorf("prefix %q 가 토큰 %d개와 일치한다. 더 길게 지정하라", prefix, len(hits))
}

// AuditRow 는 감사 로그 한 줄이다.
type AuditRow struct {
	ID     int64
	At     time.Time
	Actor  string
	Action string
	Target string
	IP     string
	Detail string
}

// Audit 은 감사 로그를 남긴다. detail 은 JSON 으로 직렬화한다(본문은 넣지 않는다).
func (t *Tx) Audit(actor, action, target, ip string, detail any) error {
	dj := ""
	if detail != nil {
		b, err := json.Marshal(detail)
		if err != nil {
			return err
		}
		dj = string(b)
	}
	_, err := t.tx.Exec(`INSERT INTO audit(at, actor, action, target, ip, detail_json) VALUES(?,?,?,?,?,?)`,
		ts(t.now), actor, action, target, ip, dj)
	return err
}

// ListAuditBefore 는 id<before(0 이면 처음부터)인 감사 행을 최신순으로 limit 건 돌려준다.
func (t *Tx) ListAuditBefore(before int64, limit int) ([]AuditRow, error) {
	if before <= 0 {
		before = 1<<62 - 1
	}
	rows, err := t.tx.Query(`SELECT id, at, actor, action, target, ip, detail_json FROM audit WHERE id<? ORDER BY id DESC LIMIT ?`, before, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AuditRow
	for rows.Next() {
		var r AuditRow
		var at int64
		if err := rows.Scan(&r.ID, &at, &r.Actor, &r.Action, &r.Target, &r.IP, &r.Detail); err != nil {
			return nil, err
		}
		r.At = fromTS(at)
		out = append(out, r)
	}
	return out, rows.Err()
}

// ListAudit 은 최근 limit 건을 최신순으로 돌려준다.
func (t *Tx) ListAudit(limit int) ([]AuditRow, error) {
	rows, err := t.tx.Query(`SELECT id, at, actor, action, target, ip, detail_json FROM audit ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AuditRow
	for rows.Next() {
		var r AuditRow
		var at int64
		if err := rows.Scan(&r.ID, &at, &r.Actor, &r.Action, &r.Target, &r.IP, &r.Detail); err != nil {
			return nil, err
		}
		r.At = fromTS(at)
		out = append(out, r)
	}
	return out, rows.Err()
}

// DataVersion 은 `PRAGMA data_version` 이다. 같은 연결에서는 다른 연결(다른 프로세스)이 커밋했을 때만 바뀐다.
func (t *Tx) DataVersion() (int64, error) {
	var v int64
	err := t.tx.QueryRow(`PRAGMA data_version`).Scan(&v)
	return v, err
}

// ActiveTokenHashes 는 미회수·미만료 토큰 해시 집합이다.
func (t *Tx) ActiveTokenHashes() (map[string]bool, error) {
	rows, err := t.tx.Query(`SELECT hash FROM tokens WHERE revoked=0 AND expires>?`, ts(t.now))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			return nil, err
		}
		out[h] = true
	}
	return out, rows.Err()
}
