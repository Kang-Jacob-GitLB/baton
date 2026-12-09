package store

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	// ConsoleSessionTTL 은 콘솔 세션 수명이다(생성 후 정확히 12시간, 연장 없음).
	ConsoleSessionTTL = 12 * time.Hour
	// AdminSessionTTL 은 관리 세션 수명이다(생성 후 정확히 2시간, 연장 없음).
	AdminSessionTTL = 2 * time.Hour
	// InviteTTL 은 초대 코드 만료다.
	InviteTTL = 24 * time.Hour
	// inviteKeep 은 만료된 초대 행을 지우기까지의 보존 기간이다.
	inviteKeep = 30 * 24 * time.Hour

	KindClaude  = "claude"
	KindConsole = "console"

	// 초대 사용 실패 사유(감사 detail 에만 쓴다. 클라이언트에는 구분해 주지 않는다).
	InviteUnknown = "unknown"
	InviteUsed    = "used"
	InviteRevoked = "revoked"
	InviteExpired = "expired"

	// 초대 종류. 가입 초대는 토큰·비밀번호를 새로 만들고, 재설정 초대는 비밀번호만 바꾼다.
	InviteJoin  = "join"
	InviteReset = "reset"
)

// ConsoleSession 은 브라우저 콘솔 로그인 한 건이다. IDHash 는 쿠키 값의 SHA-256 이다.
type ConsoleSession struct {
	IDHash    string
	Person    string
	TokenHash string
	CSRF      string
	Created   time.Time
	Expires   time.Time
	IP        string
}

// NewConsoleSession 은 새 콘솔 세션 행을 만들고 쿠키 값(평문)을 돌려준다.
func (t *Tx) NewConsoleSession(person, tokenHash, ip string) (ConsoleSession, string, error) {
	cookie, err := randB64(32)
	if err != nil {
		return ConsoleSession{}, "", err
	}
	csrf, err := randB64(32)
	if err != nil {
		return ConsoleSession{}, "", err
	}
	cs := ConsoleSession{IDHash: HashToken(cookie), Person: person, TokenHash: tokenHash, CSRF: csrf,
		Created: t.now, Expires: t.now.Add(ConsoleSessionTTL), IP: ip}
	_, err = t.tx.Exec(`INSERT INTO console_sessions(id_hash, person, token_hash, csrf, created, expires, ip) VALUES(?,?,?,?,?,?,?)`,
		cs.IDHash, cs.Person, cs.TokenHash, cs.CSRF, ts(cs.Created), ts(cs.Expires), cs.IP)
	return cs, cookie, err
}

func randB64(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// ConsoleSessionByHash 는 만료되지 않은 콘솔 세션을 찾는다.
func (t *Tx) ConsoleSessionByHash(idHash string) (ConsoleSession, bool, error) {
	var cs ConsoleSession
	var cr, ex int64
	err := t.tx.QueryRow(`SELECT id_hash, person, token_hash, csrf, created, expires, ip FROM console_sessions
		WHERE id_hash=? AND expires>?`, idHash, ts(t.now)).Scan(&cs.IDHash, &cs.Person, &cs.TokenHash, &cs.CSRF, &cr, &ex, &cs.IP)
	if errors.Is(err, sql.ErrNoRows) {
		return ConsoleSession{}, false, nil
	}
	if err != nil {
		return ConsoleSession{}, false, err
	}
	cs.Created, cs.Expires = fromTS(cr), fromTS(ex)
	return cs, true, nil
}

func (t *Tx) DeleteConsoleSession(idHash string) error {
	_, err := t.tx.Exec(`DELETE FROM console_sessions WHERE id_hash=?`, idHash)
	return err
}

// DeleteConsoleSessionsExcept 는 사람의 콘솔 세션 중 keepIDHash 가 아닌 것을 모두 지우고 건수를 돌려준다.
func (t *Tx) DeleteConsoleSessionsExcept(person, keepIDHash string) (int, error) {
	r, err := t.tx.Exec(`DELETE FROM console_sessions WHERE person=? AND id_hash<>?`, person, keepIDHash)
	if err != nil {
		return 0, err
	}
	n, _ := r.RowsAffected()
	return int(n), nil
}

// DeleteConsoleSessionsByPerson 은 사람의 콘솔 세션을 모두 지우고 건수를 돌려준다.
func (t *Tx) DeleteConsoleSessionsByPerson(person string) (int, error) {
	r, err := t.tx.Exec(`DELETE FROM console_sessions WHERE person=?`, person)
	if err != nil {
		return 0, err
	}
	n, _ := r.RowsAffected()
	return int(n), nil
}

// NewAdminSession 은 관리 세션 행을 만들고 쿠키 값(평문)을 돌려준다. ConsoleSession 의 TokenHash 는 비어 있다.
func (t *Tx) NewAdminSession(person, ip string) (ConsoleSession, string, error) {
	cookie, err := randB64(32)
	if err != nil {
		return ConsoleSession{}, "", err
	}
	csrf, err := randB64(32)
	if err != nil {
		return ConsoleSession{}, "", err
	}
	cs := ConsoleSession{IDHash: HashToken(cookie), Person: person, CSRF: csrf,
		Created: t.now, Expires: t.now.Add(AdminSessionTTL), IP: ip}
	_, err = t.tx.Exec(`INSERT INTO admin_sessions(id_hash, person, csrf, created, expires, ip) VALUES(?,?,?,?,?,?)`,
		cs.IDHash, cs.Person, cs.CSRF, ts(cs.Created), ts(cs.Expires), cs.IP)
	return cs, cookie, err
}

// AdminSessionByHash 는 만료되지 않은 관리 세션을 찾는다.
func (t *Tx) AdminSessionByHash(idHash string) (ConsoleSession, bool, error) {
	var cs ConsoleSession
	var cr, ex int64
	err := t.tx.QueryRow(`SELECT id_hash, person, csrf, created, expires, ip FROM admin_sessions
		WHERE id_hash=? AND expires>?`, idHash, ts(t.now)).Scan(&cs.IDHash, &cs.Person, &cs.CSRF, &cr, &ex, &cs.IP)
	if errors.Is(err, sql.ErrNoRows) {
		return ConsoleSession{}, false, nil
	}
	if err != nil {
		return ConsoleSession{}, false, err
	}
	cs.Created, cs.Expires = fromTS(cr), fromTS(ex)
	return cs, true, nil
}

func (t *Tx) DeleteAdminSession(idHash string) error {
	_, err := t.tx.Exec(`DELETE FROM admin_sessions WHERE id_hash=?`, idHash)
	return err
}

// DeleteAdminSessionsByPerson 은 사람의 관리 세션을 모두 지우고 건수를 돌려준다.
func (t *Tx) DeleteAdminSessionsByPerson(person string) (int, error) {
	r, err := t.tx.Exec(`DELETE FROM admin_sessions WHERE person=?`, person)
	if err != nil {
		return 0, err
	}
	n, _ := r.RowsAffected()
	return int(n), nil
}

// SweepConsole 은 만료된 콘솔·관리 세션과 만료 후 30일 지난 초대를 지운다.
func (t *Tx) SweepConsole() error {
	if _, err := t.tx.Exec(`DELETE FROM console_sessions WHERE expires<=?`, ts(t.now)); err != nil {
		return err
	}
	if _, err := t.tx.Exec(`DELETE FROM admin_sessions WHERE expires<=?`, ts(t.now)); err != nil {
		return err
	}
	_, err := t.tx.Exec(`DELETE FROM invites WHERE expires<=?`, ts(t.now.Add(-inviteKeep)))
	return err
}

// ---- 초대 ----

// Invite 는 초대 한 건의 상태다(코드 평문은 없다).
type Invite struct {
	Hash      string
	Person    string
	Kind      string // InviteJoin | InviteReset
	Created   time.Time
	Expires   time.Time
	UsedAt    time.Time
	UsedIP    string
	RevokedAt time.Time
}

// Status 는 now 기준 상태 문구다: pending | used | revoked | expired.
func (i Invite) Status(now time.Time) string {
	switch {
	case !i.UsedAt.IsZero():
		return InviteUsed
	case !i.RevokedAt.IsZero():
		return InviteRevoked
	case !i.Expires.After(now):
		return InviteExpired
	}
	return "pending"
}

// CreateInvite 는 사람의 가입 초대 코드(`bti_` + 43자)를 새로 만들고 평문을 돌려준다. CreateInviteKind(InviteJoin) 와 같다.
func (t *Tx) CreateInvite(person, createdBy string) (string, error) {
	return t.CreateInviteKind(person, createdBy, InviteJoin)
}

// CreateInviteKind 는 사람의 초대 코드를 새로 만들고 평문을 돌려준다. 가입(join)은 `bti_`, 재설정(reset)은 `btr_` 접두에 43자다.
// 해시만 저장한다. 그 사람의 같은 종류 이전 미사용 초대는 폐기한다(종류별로 대기 중 초대는 1개). 없는 사람이면 ErrNotFound.
// createdBy 는 발급 주체('cli' 또는 웹 관리자의 사람 id)로 감사·권한 회수에 쓴다.
func (t *Tx) CreateInviteKind(person, createdBy, kind string) (string, error) {
	prefix := "bti_"
	switch kind {
	case InviteJoin:
	case InviteReset:
		prefix = "btr_"
	default:
		return "", fmt.Errorf("알 수 없는 초대 종류 %q", kind)
	}
	ok, err := t.PersonExists(person)
	if err != nil {
		return "", err
	}
	if ok {
		if err := t.checkEnabled(person); err != nil {
			return "", err
		}
	}
	if !ok {
		return "", fmt.Errorf("사람 %q 이 없다: %w", person, ErrNotFound)
	}
	if _, err := t.tx.Exec(`UPDATE invites SET revoked_at=? WHERE person=? AND kind=? AND used_at=0 AND revoked_at=0`,
		ts(t.now), person, kind); err != nil {
		return "", err
	}
	secret, err := randB64(32)
	if err != nil {
		return "", err
	}
	code := prefix + secret
	_, err = t.tx.Exec(`INSERT INTO invites(hash, person, created, expires, created_by, kind) VALUES(?,?,?,?,?,?)`,
		HashToken(code), person, ts(t.now), ts(t.now.Add(InviteTTL)), createdBy, kind)
	return code, err
}

// RevokeInvites 는 사람의 사용 전 초대를(종류 무관) 폐기하고 건수를 돌려준다.
func (t *Tx) RevokeInvites(person string) (int, error) {
	r, err := t.tx.Exec(`UPDATE invites SET revoked_at=? WHERE person=? AND used_at=0 AND revoked_at=0`, ts(t.now), person)
	if err != nil {
		return 0, err
	}
	n, _ := r.RowsAffected()
	return int(n), nil
}

// RevokeInvitesCreatedBy 는 createdBy 가 발급한 사용 전 초대를 모두 폐기하고 건수를 돌려준다(관리자 권한 회수용).
func (t *Tx) RevokeInvitesCreatedBy(createdBy string) (int, error) {
	r, err := t.tx.Exec(`UPDATE invites SET revoked_at=? WHERE created_by=? AND used_at=0 AND revoked_at=0`, ts(t.now), createdBy)
	if err != nil {
		return 0, err
	}
	n, _ := r.RowsAffected()
	return int(n), nil
}

// InviteOrigin 은 코드(평문)로 초대의 발급 주체와 발급 시각을 읽는다. 없으면 ok=false.
func (t *Tx) InviteOrigin(code string) (createdBy string, created time.Time, ok bool, err error) {
	var cr int64
	err = t.tx.QueryRow(`SELECT created_by, created FROM invites WHERE hash=?`, HashToken(code)).Scan(&createdBy, &cr)
	if errors.Is(err, sql.ErrNoRows) {
		return "", time.Time{}, false, nil
	}
	return createdBy, fromTS(cr), err == nil, err
}

// InvitePending 은 해시가 일치하는 대기 초대(미사용·미폐기·미만료)가 있는지 알려 준다. 부작용이 없다.
func (t *Tx) InvitePending(hash string) (bool, error) {
	var n int
	err := t.tx.QueryRow(`SELECT COUNT(*) FROM invites WHERE hash=? AND used_at=0 AND revoked_at=0 AND expires>?`, hash, ts(t.now)).Scan(&n)
	return n > 0, err
}

// RevokeInviteByHash 는 해시가 일치하는 대기 초대를 폐기한다(본문에 유출된 코드용). 폐기했으면 그 사람 id 와 true.
func (t *Tx) RevokeInviteByHash(hash string) (string, bool, error) {
	var person string
	err := t.tx.QueryRow(`SELECT person FROM invites WHERE hash=? AND used_at=0 AND revoked_at=0 AND expires>?`, hash, ts(t.now)).Scan(&person)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	r, err := t.tx.Exec(`UPDATE invites SET revoked_at=? WHERE hash=? AND used_at=0 AND revoked_at=0`, ts(t.now), hash)
	if err != nil {
		return "", false, err
	}
	n, _ := r.RowsAffected()
	return person, n == 1, nil
}

// InviteState 는 코드(평문)의 초대 상태를 소모 없이 읽는다. 행이 있으면 사람 id 와 종류를 돌려주고,
// reason 은 대기 중이면 ""(그 밖에는 Invite* 사유)다. 행이 없으면 reason=InviteUnknown 이다.
func (t *Tx) InviteState(code string) (person, kind, reason string, err error) {
	var used, revoked, exp int64
	err = t.tx.QueryRow(`SELECT person, kind, used_at, revoked_at, expires FROM invites WHERE hash=?`, HashToken(code)).
		Scan(&person, &kind, &used, &revoked, &exp)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", "", InviteUnknown, nil
	case err != nil:
		return "", "", "", err
	case used != 0:
		reason = InviteUsed
	case revoked != 0:
		reason = InviteRevoked
	case exp <= ts(t.now):
		reason = InviteExpired
	}
	return person, kind, reason, nil
}

// RedeemInvite 는 kind 종류의 코드를 한 번만 쓸 수 있게 소모한다(조건부 UPDATE). 성공하면 사람 id 를 돌려준다.
// 종류가 다른 코드는 소모하지 않고 InviteUnknown 으로 거절한다. 실패하면 ok=false 와 사유(Invite* 상수)다.
func (t *Tx) RedeemInvite(code, kind, ip string) (person, reason string, ok bool, err error) {
	hash := HashToken(code)
	var owner string
	if e := t.tx.QueryRow(`SELECT person FROM invites WHERE hash=?`, hash).Scan(&owner); e == nil {
		if err := t.checkEnabled(owner); err != nil { // 비활성화된 사람의 초대는 소모하지 않는다
			return "", "", false, err
		}
	}
	r, err := t.tx.Exec(`UPDATE invites SET used_at=?, used_ip=? WHERE hash=? AND kind=? AND used_at=0 AND revoked_at=0 AND expires>?`,
		ts(t.now), ip, hash, kind, ts(t.now))
	if err != nil {
		return "", "", false, err
	}
	if n, _ := r.RowsAffected(); n == 1 {
		err = t.tx.QueryRow(`SELECT person FROM invites WHERE hash=?`, hash).Scan(&person)
		return person, "", err == nil, err
	}
	var used, revoked, exp int64
	var gotKind string
	err = t.tx.QueryRow(`SELECT used_at, revoked_at, expires, kind FROM invites WHERE hash=?`, hash).Scan(&used, &revoked, &exp, &gotKind)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", InviteUnknown, false, nil
	case err != nil:
		return "", "", false, err
	case gotKind != kind:
		return "", InviteUnknown, false, nil
	case used != 0:
		return "", InviteUsed, false, nil
	case revoked != 0:
		return "", InviteRevoked, false, nil
	}
	return "", InviteExpired, false, nil
}

// ListInvites 는 초대 상태를 최신순으로 돌려준다(코드 없음).
func (t *Tx) ListInvites() ([]Invite, error) {
	rows, err := t.tx.Query(`SELECT hash, person, kind, created, expires, used_at, used_ip, revoked_at FROM invites ORDER BY created DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Invite
	for rows.Next() {
		var i Invite
		var cr, ex, us, rv int64
		if err := rows.Scan(&i.Hash, &i.Person, &i.Kind, &cr, &ex, &us, &i.UsedIP, &rv); err != nil {
			return nil, err
		}
		i.Created, i.Expires, i.UsedAt, i.RevokedAt = fromTS(cr), fromTS(ex), fromTS(us), fromTS(rv)
		out = append(out, i)
	}
	return out, rows.Err()
}

// RevokeAllTokens 는 사람의 활성 토큰을 전부 회수하고(그 토큰의 Claude 세션도 종료) 회수한 토큰 수와 종료한 세션 수를 돌려준다.
func (t *Tx) RevokeAllTokens(person string) (revoked, ended int, err error) {
	rows, err := t.tx.Query(`SELECT hash FROM tokens WHERE person=? AND revoked=0 AND expires>?`, person, ts(t.now))
	if err != nil {
		return 0, 0, err
	}
	var hashes []string
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			rows.Close()
			return 0, 0, err
		}
		hashes = append(hashes, h)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, 0, err
	}
	for _, h := range hashes {
		tk, did, err := t.RevokeHash(h)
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

// EnsureConsoleSession 은 사람의 콘솔 발신 세션 `<사람>.console`(kind=console)을 돌려준다.
// 없으면 만들고, 있으면 active 로 되살린다. 이 세션은 Claude 세션 집계·정리에서 제외된다.
func (t *Tx) EnsureConsoleSession(person string) (Session, error) {
	name := person + ".console"
	s, ok, err := t.oneSession(`name=? AND kind='console' ORDER BY id DESC`, name)
	if err != nil {
		return Session{}, err
	}
	if ok {
		_, err = t.tx.Exec(`UPDATE sessions SET state='active', last_seen=? WHERE id=?`, ts(t.now), s.ID)
		if err != nil {
			return Session{}, err
		}
		s, _, err = t.oneSession(`id=?`, s.ID)
		return s, err
	}
	key, err := newSessionKey() // 아무에게도 주지 않는다
	if err != nil {
		return Session{}, err
	}
	res, err := t.tx.Exec(`INSERT INTO sessions(name, person, host, project, n, project_key, claude_session_id, key_hash, token_hash, state, created, last_seen, kind)
		VALUES(?,?,'','console',0,'','',?,'console','active',?,?,'console')`, name, person, HashKey(key), ts(t.now), ts(t.now))
	if err != nil {
		return Session{}, err
	}
	id, _ := res.LastInsertId()
	s, _, err = t.oneSession(`id=?`, id)
	return s, err
}

// ---- 읽음·ack·당사자 ----

// MarkReadByPerson 은 사람이 수신자인 행 중 아직 읽지 않은 행에 read_at, read_via 를 기록하고 건수를 돌려준다.
// `<사람>.console` 행이면 delivered_at 도 함께 기록한다(그 행은 세션 inbox 로 배달되지 않는다).
// Claude 세션 행까지 읽음으로 찍는 것은 의도다: 콘솔에서 읽은 메시지는 그 세션을 깨우지 않고 반송 알림도 없다(wake 억제).
func (t *Tx) MarkReadByPerson(id, person, via string) (int, error) {
	r, err := t.tx.Exec(`UPDATE recipients SET read_at=?, read_via=?,
			delivered_at=CASE WHEN session_name=? AND delivered_at=0 THEN ? ELSE delivered_at END
		WHERE message_id=? AND person=? AND read_at=0`, ts(t.now), via, person+".console", ts(t.now), id, person)
	if err != nil {
		return 0, err
	}
	n, _ := r.RowsAffected()
	return int(n), nil
}

// AckByPerson 은 사람의 수신 행 전부(DLQ 행 제외)에 ack 를 기록한다. found=메시지 존재, recipient=사람이 수신자인지.
func (t *Tx) AckByPerson(id, person string) (found, recipient, updated bool, err error) {
	var n int
	if err = t.tx.QueryRow(`SELECT COUNT(*) FROM messages WHERE id=?`, id).Scan(&n); err != nil || n == 0 {
		return false, false, false, err
	}
	var rn int
	if err = t.tx.QueryRow(`SELECT COUNT(*) FROM recipients WHERE message_id=? AND person=?`, id, person).Scan(&rn); err != nil {
		return true, false, false, err
	}
	if rn == 0 {
		return true, false, false, nil
	}
	// delivered_at 은 `<사람>.console` 행에만 찍는다(그 행은 inbox 로 배달되지 않는다). Claude 세션 행은 acked_at 만 기록한다:
	// delivered_at 까지 찍으면 그 세션이 ack 된 메시지의 본문을 inbox 로 받지 못한다. DLQ 로 옮겨진 행은 건드리지 않는다.
	r, err := t.tx.Exec(`UPDATE recipients SET acked_at=?,
			delivered_at=CASE WHEN session_name=? AND delivered_at=0 THEN ? ELSE delivered_at END
		WHERE message_id=? AND person=? AND acked_at=0 AND dlq_reason=''`, ts(t.now), person+".console", ts(t.now), id, person)
	if err != nil {
		return true, true, false, err
	}
	m, _ := r.RowsAffected()
	return true, true, m > 0, nil
}

// PersonIsParty 는 사람이 그 메시지의 발신자이거나 수신자인지 알려 준다(쓰기·상태 변경 판정용. 읽기 가시성은 PersonCanView).
// 방 글이면 수신 행이 아니라 현재 방 참여 여부로 판정한다(나간 사람·퇴사자는 당사자가 아니다).
func (t *Tx) PersonIsParty(id, person string) (bool, error) {
	if room, err := t.MessageRoom(id); err != nil {
		return false, err
	} else if room != 0 {
		return t.IsRoomMember(room, person)
	}
	var n int
	err := t.tx.QueryRow(`SELECT
		(SELECT COUNT(*) FROM messages WHERE id=? AND from_person=? AND from_sid>0) +
		(SELECT COUNT(*) FROM recipients WHERE message_id=? AND person=?)`, id, person, id, person).Scan(&n)
	return n > 0, err
}

// PersonCanView 는 사람이 그 메시지를 읽을 수 있는지 알려 준다(콘솔 첨부 내려받기용 읽기 가시성, 부작용 없음).
// CanView 와 같은 규칙이다: 방 글은 공개 방이거나 현재 참여자, room_id=0 system 글은 수신자만, 그 밖은 전원. 없는 메시지는 false 다.
func (t *Tx) PersonCanView(id, person string) (bool, error) {
	var room int64
	var kind string
	err := t.tx.QueryRow(`SELECT room_id, kind FROM messages WHERE id=?`, id).Scan(&room, &kind)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	switch {
	case err != nil:
		return false, err
	case room != 0:
		return t.RoomReadable(room, person)
	case kind == KindSystem:
		return t.PersonIsParty(id, person)
	}
	return true, nil
}

// PersonParticipates 는 사람이 스레드에 사람 단위로 참여했는지(발신했거나 수신자였는지) 알려 준다. system 발신은 제외한다.
// 방 스레드면 현재 방 참여 여부로 판정한다.
func (t *Tx) PersonParticipates(threadID, person string) (bool, error) {
	if room, err := t.threadRoom(threadID); err != nil {
		return false, err
	} else if room != 0 {
		return t.IsRoomMember(room, person)
	}
	var n int
	err := t.tx.QueryRow(`SELECT
		(SELECT COUNT(*) FROM messages WHERE thread_id=? AND from_person=? AND from_sid>0) +
		(SELECT COUNT(*) FROM recipients r JOIN messages m ON m.id=r.message_id WHERE m.thread_id=? AND r.person=?)`,
		threadID, person, threadID, person).Scan(&n)
	return n > 0, err
}

// ---- 봉투 조회(콘솔 목록) ----

// Envelope 는 메시지 봉투 + 수신자별 상태다. Text 는 본문 조회(EnvelopeByID·ThreadEnvelopes)에서만 채워진다(목록 조회는 본문을 읽지 않는다).
type Envelope struct {
	Message
	Recipients   []RecipientState
	Party        bool // 조회한 사람이 당사자인가(발신·수신 사람, 방 글은 현재 참여자). 본문 공개 여부와는 무관하다
	ThreadHop    int
	ThreadFrozen bool
}

const envCols = `m.seq, m.id, m.thread_id, m.reply_to, m.from_person, m.from_session, m.from_sid, m.kind, m.subject, '',
	m.ack_required, m.ttl_seconds, m.expires_at, m.dedup_key, m.origin, m.ai_hop, m.auto, m.created_at,
	COALESCE(th.ai_hop,0), COALESCE(th.frozen,0), m.room_id, COALESCE(ro.slug,'')`

const envFrom = ` FROM messages m LEFT JOIN threads th ON th.thread_id=m.thread_id LEFT JOIN rooms ro ON ro.id=m.room_id `

// envelopes 는 where 절(m 별칭)로 봉투를 읽는다. text 가 true 면 본문과 첨부 메타를 채운다.
func (t *Tx) envelopes(person string, text bool, where, order string, args ...any) ([]Envelope, error) {
	cols := envCols
	if text {
		cols = strings.Replace(cols, "m.subject, '',", "m.subject, m.body,", 1)
	}
	rows, err := t.tx.Query(`SELECT `+cols+envFrom+where+` `+order, args...)
	if err != nil {
		return nil, err
	}
	var out []Envelope
	for rows.Next() {
		var e Envelope
		var ack, auto, frozen int
		var exp, cr int64
		if err := rows.Scan(&e.Seq, &e.ID, &e.ThreadID, &e.ReplyTo, &e.FromPerson, &e.FromSession, &e.FromSID, &e.Kind,
			&e.Subject, &e.Text, &ack, &e.TTLSeconds, &exp, &e.DedupKey, &e.Origin, &e.AIHop, &auto, &cr,
			&e.ThreadHop, &frozen, &e.RoomID, &e.RoomSlug); err != nil {
			rows.Close()
			return nil, err
		}
		e.AckRequired, e.Auto, e.ThreadFrozen = ack != 0, auto != 0, frozen != 0
		e.ExpiresAt, e.CreatedAt = fromTS(exp), fromTS(cr)
		out = append(out, e)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// 읽기 가시성의 한 지점(CanView 와 같은 규칙): 방 글은 공개 방이거나 현재 참여자만, room_id=0 system 글은 수신자만.
	// 볼 수 없는 봉투는 없는 것으로 친다(비공개 방은 존재도 모른다). 본문은 당사자가 아니어도 나간다.
	readable := map[int64]bool{}
	member := map[int64]bool{}
	kept := out[:0]
	for _, e := range out {
		if e.RoomID != 0 {
			ok, seen := readable[e.RoomID]
			if !seen {
				if ok, err = t.RoomReadable(e.RoomID, person); err != nil {
					return nil, err
				}
				readable[e.RoomID] = ok
				if member[e.RoomID], err = t.IsRoomMember(e.RoomID, person); err != nil {
					return nil, err
				}
			}
			if !ok {
				continue
			}
		}
		kept = append(kept, e)
	}
	out = kept
	kept = out[:0]
	for i := range out {
		e := &out[i]
		if e.Recipients, err = t.Recipients(e.ID); err != nil {
			return nil, err
		}
		for _, r := range e.Recipients {
			e.To = append(e.To, r.Session)
		}
		if e.RoomID != 0 {
			e.Party = member[e.RoomID] // 당사자 여부는 현재 방 참여 여부다(공개 방 비참여자는 읽기만 한다)
		} else {
			e.Party = e.FromPerson == person && e.FromSID > 0
			for _, r := range e.Recipients {
				if r.Person == person {
					e.Party = true
				}
			}
			if e.Kind == KindSystem && !e.Party {
				continue // 남의 system 글은 수신자만 본다(토큰 앞부분·IP 등이 들어 있다)
			}
		}
		kept = append(kept, *e)
	}
	out = kept
	if text { // 첨부 메타는 볼 수 있는 봉투 전부에 채운다
		ptrs := make([]*Message, len(out))
		for i := range out {
			ptrs[i] = &out[i].Message
		}
		if err := t.FillAttachments(ptrs); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// TeamEnvelopes 는 팀 전체 봉투를 seq 내림차순으로 돌려준다(system 제외). before>0 이면 seq<before.
// filter 가 비어 있지 않으면 그 사람이 발신 또는 수신인 것만. person 은 당사자 판정용(본문은 읽지 않는다).
// q 가 비어 있지 않으면 보낸 세션 이름 또는 받는 세션 이름에 q 가 (ASCII 대소문자 무시로) 들어 있는 것만.
func (t *Tx) TeamEnvelopes(person string, before int64, limit int, filter, q string) ([]Envelope, error) {
	where, args := `WHERE m.kind<>'system' AND m.room_id=0`, []any{}
	if before > 0 {
		where += ` AND m.seq<?`
		args = append(args, before)
	}
	if filter != "" {
		where += ` AND (m.from_person=? OR EXISTS(SELECT 1 FROM recipients r WHERE r.message_id=m.id AND r.person=?))`
		args = append(args, filter, filter)
	}
	if q != "" {
		where += ` AND (instr(lower(m.from_session), lower(?))>0 OR EXISTS(SELECT 1 FROM recipients r WHERE r.message_id=m.id AND instr(lower(r.session_name), lower(?))>0))`
		args = append(args, q, q)
	}
	args = append(args, limit)
	return t.envelopes(person, false, where, `ORDER BY m.seq DESC LIMIT ?`, args...)
}

// MyEnvelopes 는 사람의 받은(in, system 포함)·보낸(out) 봉투를 seq 내림차순으로 돌려준다.
func (t *Tx) MyEnvelopes(person string, out bool, before int64, limit int) ([]Envelope, error) {
	where, args := `WHERE `, []any{}
	if out {
		where += `m.from_person=? AND m.from_sid>0 AND m.room_id=0` // 방 글은 보낸 목록에 넣지 않는다
	} else {
		// 방 글은 현재 참여자의 것만 SQL 에서 거른다(LIMIT 뒤에 Go 에서 버리면 다음 쪽 판정이 틀린다).
		where += `EXISTS(SELECT 1 FROM recipients r WHERE r.message_id=m.id AND r.person=?)
			AND (m.room_id=0 OR EXISTS(SELECT 1 FROM room_members x WHERE x.room_id=m.room_id AND x.person=?))`
		args = append(args, person)
	}
	args = append(args, person)
	if before > 0 {
		where += ` AND m.seq<?`
		args = append(args, before)
	}
	args = append(args, limit)
	return t.envelopes(person, false, where, `ORDER BY m.seq DESC LIMIT ?`, args...)
}

// EnvelopeByID 는 한 메시지를 본문 포함으로 읽는다. 볼 수 없는 메시지(남의 system 글·비공개 방 비참여)는 ok=false 다.
func (t *Tx) EnvelopeByID(id, person string) (Envelope, bool, error) {
	es, err := t.envelopes(person, true, `WHERE m.id=?`, ``, id)
	if err != nil || len(es) == 0 {
		return Envelope{}, false, err
	}
	return es[0], true, nil
}

// ThreadEnvelopes 는 스레드의 봉투를 seq 오름차순으로 돌려준다. 볼 수 없는 글(남의 system 글·비공개 방 비참여)은 빠진다.
func (t *Tx) ThreadEnvelopes(threadID, person string) ([]Envelope, error) {
	return t.envelopes(person, true, `WHERE m.thread_id=?`, `ORDER BY m.seq`, threadID)
}

// ---- 팀 현황 ----

// RecvRow 는 현황 집계용 수신 행 하나다.
type RecvRow struct {
	Person      string
	DeliveredAt time.Time
	ReadAt      time.Time
	AckedAt     time.Time
	DLQReason   string
	ExpiresAt   time.Time
	AckRequired bool
}

// SummaryData 는 since 이후 만들어진 non-system 메시지의 발신 수와 수신 행이다.
type SummaryData struct {
	People []string
	Sent   map[string]int
	Recv   []RecvRow
}

// SummaryRows 는 팀 현황의 원자료를 돌려준다(상태 분류는 호출자가 한다).
func (t *Tx) SummaryRows(since time.Time) (SummaryData, error) {
	var d SummaryData
	var err error
	if d.People, err = t.Persons(); err != nil {
		return d, err
	}
	d.Sent = map[string]int{}
	rows, err := t.tx.Query(`SELECT from_person, COUNT(*) FROM messages WHERE kind<>'system' AND from_sid>0 AND room_id=0 AND created_at>? GROUP BY from_person`, ts(since))
	if err != nil {
		return d, err
	}
	for rows.Next() {
		var p string
		var n int
		if err := rows.Scan(&p, &n); err != nil {
			rows.Close()
			return d, err
		}
		d.Sent[p] = n
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return d, err
	}
	rows, err = t.tx.Query(`SELECT r.person, r.delivered_at, r.read_at, r.acked_at, r.dlq_reason, m.expires_at, m.ack_required
		FROM recipients r JOIN messages m ON m.id=r.message_id WHERE m.kind<>'system' AND m.room_id=0 AND m.created_at>? AND r.person<>''`, ts(since))
	if err != nil {
		return d, err
	}
	defer rows.Close()
	for rows.Next() {
		var r RecvRow
		var dl, rd, ak, ex int64
		var ack int
		if err := rows.Scan(&r.Person, &dl, &rd, &ak, &r.DLQReason, &ex, &ack); err != nil {
			return d, err
		}
		r.AckRequired = ack != 0
		r.DeliveredAt, r.ReadAt, r.AckedAt, r.ExpiresAt = fromTS(dl), fromTS(rd), fromTS(ak), fromTS(ex)
		d.Recv = append(d.Recv, r)
	}
	return d, rows.Err()
}

// MsgRecv 는 KPI 집계용 메시지 한 건과 수신 행 하나다. 수신 행이 없는 메시지는 HasRecipient=false 인 한 행으로 나온다.
type MsgRecv struct {
	ID           string
	AckRequired  bool
	ExpiresAt    time.Time
	FromSID      int64
	HasRecipient bool
	Recv         RecvRow
}

// MessageRecvRows 는 since 이후 만들어진 non-system 메시지와 그 수신 행을 돌려준다(KPI 상태 분류는 호출자가 한다).
// 전체 스캔을 피하려고 messages_created 인덱스(v7)를 강제한다.
func (t *Tx) MessageRecvRows(since time.Time) ([]MsgRecv, error) {
	rows, err := t.tx.Query(`SELECT m.id, m.ack_required, m.expires_at, m.from_sid, r.message_id IS NOT NULL,
			COALESCE(r.person,''), COALESCE(r.delivered_at,0), COALESCE(r.read_at,0), COALESCE(r.acked_at,0), COALESCE(r.dlq_reason,'')
		FROM messages m INDEXED BY messages_created LEFT JOIN recipients r ON r.message_id=m.id
		WHERE m.kind<>'system' AND m.room_id=0 AND m.created_at>? ORDER BY m.seq`, ts(since))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MsgRecv
	for rows.Next() {
		var x MsgRecv
		var ack, has int
		var ex, dl, rd, ak int64
		if err := rows.Scan(&x.ID, &ack, &ex, &x.FromSID, &has, &x.Recv.Person, &dl, &rd, &ak, &x.Recv.DLQReason); err != nil {
			return nil, err
		}
		x.AckRequired, x.HasRecipient = ack != 0, has != 0
		x.ExpiresAt = fromTS(ex)
		x.Recv.AckRequired, x.Recv.ExpiresAt = x.AckRequired, x.ExpiresAt
		x.Recv.DeliveredAt, x.Recv.ReadAt, x.Recv.AckedAt = fromTS(dl), fromTS(rd), fromTS(ak)
		out = append(out, x)
	}
	return out, rows.Err()
}

// changeWindow 는 변경 커서가 살피는 최근 seq 폭이다(콘솔 첫 쪽 크기와 같다).
const changeWindow = 200

// ChangeCursor 는 person 에게 보이는 최근 메시지·수신 상태·세션 수를 한 문자열로 요약한다(5초 폴링용).
// 값이 같으면 콘솔이 다시 그릴 내용이 없다. 본문은 읽지 않으며 해시라서 내용을 드러내지 않는다.
// 보이는 메시지는 system 이 아닌 것 전부와, 내가 수신자인 system 메시지가다.
// 최근 창(non-system 최신 seq 기준 changeWindow 개) 안의 변화는 물론, 창 밖이라도 내가 받은 메시지의 전달·읽음·확인 시각은
// 인덱스 MAX 로, 내가 보낸 최근 changeWindow 통의 수신 상태는 따로 요약한다.
// 한계: 창 밖 메시지가 만료로 거부(dlq)되는 변화는 내가 보낸 최근 changeWindow 통 밖이면 반영하지 않는다(다음 목록 갱신 때 보인다).
// 타임스탬프는 나노초라 SUM 하면 int64 가 넘치므로(SQLite integer overflow) 건수(x<>0)와 MAX 로만 요약한다.
func (t *Tx) ChangeCursor(person string) (string, error) {
	var msgs, maxSeq, rows, del, delMax, rd, rdMax, ak, akMax, dlq, exp, hop, live, maxSID int64
	err := t.tx.QueryRow(`SELECT COUNT(DISTINCT m.id), COALESCE(MAX(m.seq),0), COUNT(r.message_id),
			COALESCE(SUM(r.delivered_at<>0),0), COALESCE(MAX(r.delivered_at),0),
			COALESCE(SUM(r.read_at<>0),0), COALESCE(MAX(r.read_at),0),
			COALESCE(SUM(r.acked_at<>0),0), COALESCE(MAX(r.acked_at),0),
			COALESCE(SUM(r.dlq_reason<>''),0), COALESCE(SUM(m.expires_at<=?),0), COALESCE(SUM(COALESCE(th.ai_hop,0)+COALESCE(th.frozen,0)),0),
			(SELECT COUNT(*) FROM sessions WHERE state<>'ended' AND kind='claude'),
			(SELECT COALESCE(MAX(id),0) FROM sessions WHERE state<>'ended' AND kind='claude')
		FROM messages m LEFT JOIN recipients r ON r.message_id=m.id LEFT JOIN threads th ON th.thread_id=m.thread_id
		WHERE m.seq>=COALESCE((SELECT seq FROM messages WHERE kind<>'system' AND room_id=0 ORDER BY seq DESC LIMIT 1 OFFSET ?),0) AND m.room_id=0
		AND (m.kind<>'system' OR EXISTS(SELECT 1 FROM recipients v WHERE v.message_id=m.id AND v.person=?))`,
		ts(t.now), changeWindow-1, person).Scan(&msgs, &maxSeq, &rows, &del, &delMax, &rd, &rdMax, &ak, &akMax, &dlq, &exp, &hop, &live, &maxSID)
	if err != nil {
		return "", err
	}
	// 내가 받은 메시지 전체의 수신 상태 변화: 시각은 늘기만 하므로 MAX 만 본다(recipients_person_* 인덱스로 O(log N)).
	var inDel, inRd, inAk int64
	if err := t.tx.QueryRow(`SELECT
		COALESCE((SELECT MAX(delivered_at) FROM recipients WHERE person=?),0),
		COALESCE((SELECT MAX(read_at) FROM recipients WHERE person=?),0),
		COALESCE((SELECT MAX(acked_at) FROM recipients WHERE person=?),0)`, person, person, person).Scan(&inDel, &inRd, &inAk); err != nil {
		return "", err
	}
	// 내 수신 행(방 언급 포함)의 DLQ 전이(만료·반송 등): 창을 DM 으로 좁혀서 방 행의 변화가 빠지지 않게 따로 센다.
	var inDlq int64
	if err := t.tx.QueryRow(`SELECT COUNT(*) FROM recipients WHERE person=? AND dlq_reason<>''`, person).Scan(&inDlq); err != nil {
		return "", err
	}
	// 내가 보낸 최근 changeWindow 통의 수신 상태(상대의 읽음·확인·거부). 더 오래된 보낸 메시지의 변화는 한계로 둔다.
	var outDel, outRd, outAk, outDlq int64
	if err := t.tx.QueryRow(`SELECT COALESCE(MAX(r.delivered_at),0), COALESCE(MAX(r.read_at),0), COALESCE(MAX(r.acked_at),0), COALESCE(SUM(r.dlq_reason<>''),0)
		FROM (SELECT id FROM messages INDEXED BY messages_from_person WHERE from_person=? AND kind<>'system' AND room_id=0 ORDER BY seq DESC LIMIT ?) m JOIN recipients r ON r.message_id=m.id`,
		person, changeWindow).Scan(&outDel, &outRd, &outAk, &outDlq); err != nil {
		return "", err
	}
	// 방: 내가 참여한 방의 마지막 글 seq·읽음 커서 합·참여 방 수와 전체 방 수(내용은 읽지 않는다). 내가 참여하지 않은 방의 글은 영향이 없다.
	var roomSeq, roomMem, roomRead, roomAll, roomArch int64
	if err := t.tx.QueryRow(`SELECT
		COALESCE((SELECT MAX(seq) FROM messages WHERE room_id<>0 AND room_id IN (SELECT room_id FROM room_members WHERE person=?)),0),
		(SELECT COUNT(*) FROM room_members WHERE person=?),
		COALESCE((SELECT SUM(last_read_seq) FROM room_members WHERE person=?),0),
		(SELECT COUNT(*) FROM rooms WHERE visibility='public' OR id IN (SELECT room_id FROM room_members WHERE person=?)),
		(SELECT COUNT(*) FROM rooms WHERE archived_at<>0 AND (visibility='public' OR id IN (SELECT room_id FROM room_members WHERE person=?)))`,
		person, person, person, person, person).Scan(&roomSeq, &roomMem, &roomRead, &roomAll, &roomArch); err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(fmt.Sprint(msgs, maxSeq, rows, del, delMax, rd, rdMax, ak, akMax, dlq, exp, hop, live, maxSID,
		inDel, inRd, inAk, inDlq, outDel, outRd, outAk, outDlq, roomSeq, roomMem, roomRead, roomAll, roomArch)))
	return hex.EncodeToString(sum[:8]), nil
}
