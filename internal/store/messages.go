package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	KindSystem = "system"

	// DefaultTTL, MaxTTL 은 미배달 TTL(PLAN 5.4)이다.
	DefaultTTL = 7 * 24 * time.Hour
	MaxTTL     = 30 * 24 * time.Hour
	// DedupRetention 은 dedup_key 보존 기간이다.
	DedupRetention = 7 * 24 * time.Hour
)

// Message 는 봉투 + 본문이다. To 는 정식 세션 이름이다.
type Message struct {
	Seq         int64
	ID          string
	ThreadID    string
	ReplyTo     string
	FromPerson  string
	FromSession string
	FromSID     int64
	To          []string
	Kind        string
	Subject     string
	Text        string
	AckRequired bool
	TTLSeconds  int
	ExpiresAt   time.Time
	DedupKey    string
	Origin      string
	AIHop       int
	Auto        bool
	CreatedAt   time.Time
	RoomID      int64           // 0 이 아니면 방 글이다(수신 행은 언급·답장 대상에만 있다)
	RoomSlug    string          // 방 글이면 슬러그(조회가 채운다)
	WakeOff     map[string]bool // InsertMessage 입력 전용: 이 수신자 행은 wake=0 으로 저장한다(깨우기 예산 초과 등)
	Attachments []Attachment    // 첨부 메타(읽을 수 있는 경로에서만 채운다. FillAttachments)
	ReadVia     string          // 수신 세션 기준 읽음 경로(Inbox 가 채운다). 빈 값이면 읽힌 적 없음
}

// RecipientState 는 수신자별 배달·ack 상태다.
type RecipientState struct {
	Session     string
	Person      string
	DeliveredAt time.Time
	ReadAt      time.Time // 사람이 콘솔에서 읽은 시각
	ReadVia     string
	AckedAt     time.Time
	DLQReason   string
}

// personOf 는 정식 세션 이름(`person.host.project#n`, `person.console`)에서 사람 id 를 뽑는다.
func personOf(name string) string {
	p, _, _ := strings.Cut(name, ".")
	return p
}

const msgCols = `m.seq, m.id, m.thread_id, m.reply_to, m.from_person, m.from_session, m.from_sid, m.kind, m.subject, m.body,
	m.ack_required, m.ttl_seconds, m.expires_at, m.dedup_key, m.origin, m.ai_hop, m.auto, m.created_at, m.room_id,
	COALESCE((SELECT slug FROM rooms WHERE id=m.room_id),'')`

func scanMessage(r rowScanner) (Message, error) {
	var m Message
	var ack, auto int
	var exp, cr int64
	err := r.Scan(&m.Seq, &m.ID, &m.ThreadID, &m.ReplyTo, &m.FromPerson, &m.FromSession, &m.FromSID, &m.Kind,
		&m.Subject, &m.Text, &ack, &m.TTLSeconds, &exp, &m.DedupKey, &m.Origin, &m.AIHop, &auto, &cr, &m.RoomID, &m.RoomSlug)
	if err != nil {
		return Message{}, err
	}
	m.AckRequired, m.Auto = ack != 0, auto != 0
	m.ExpiresAt, m.CreatedAt = fromTS(exp), fromTS(cr)
	return m, nil
}

// viaScanner 는 마지막 열 하나를 따로 받는 rowScanner 다.
type viaScanner struct {
	r   rowScanner
	via *string
}

func (v *viaScanner) Scan(dest ...any) error { return v.r.Scan(append(dest, v.via)...) }

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// InsertMessage 는 메시지와 수신자 행을 저장하고 seq 를 채워 돌려준다.
func (t *Tx) InsertMessage(m Message) (Message, error) {
	res, err := t.tx.Exec(`INSERT INTO messages(id, thread_id, reply_to, from_person, from_session, from_sid, kind, subject, body,
		ack_required, ttl_seconds, expires_at, dedup_key, origin, ai_hop, auto, created_at, room_id)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		m.ID, m.ThreadID, m.ReplyTo, m.FromPerson, m.FromSession, m.FromSID, m.Kind, m.Subject, m.Text,
		b2i(m.AckRequired), m.TTLSeconds, ts(m.ExpiresAt), m.DedupKey, m.Origin, m.AIHop, b2i(m.Auto), ts(m.CreatedAt), m.RoomID)
	if err != nil {
		return Message{}, err
	}
	m.Seq, _ = res.LastInsertId()
	for _, to := range m.To {
		if _, err := t.tx.Exec(`INSERT INTO recipients(message_id, session_name, person, wake) VALUES(?,?,?,?)`, m.ID, to, personOf(to), b2i(!m.WakeOff[to])); err != nil {
			return Message{}, err
		}
	}
	return m, nil
}

func (t *Tx) recipientNames(id string) ([]string, error) {
	rows, err := t.tx.Query(`SELECT session_name FROM recipients WHERE message_id=? ORDER BY rowid`, id)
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

// Recipients 는 수신자별 상태를 돌려준다.
func (t *Tx) Recipients(id string) ([]RecipientState, error) {
	rows, err := t.tx.Query(`SELECT session_name, person, delivered_at, read_at, read_via, acked_at, dlq_reason FROM recipients WHERE message_id=? ORDER BY rowid`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RecipientState
	for rows.Next() {
		var r RecipientState
		var d, rd, a int64
		if err := rows.Scan(&r.Session, &r.Person, &d, &rd, &r.ReadVia, &a, &r.DLQReason); err != nil {
			return nil, err
		}
		r.DeliveredAt, r.ReadAt, r.AckedAt = fromTS(d), fromTS(rd), fromTS(a)
		out = append(out, r)
	}
	return out, rows.Err()
}

// MessageByID 는 id 로 메시지(수신자 포함)를 찾는다.
func (t *Tx) MessageByID(id string) (Message, bool, error) {
	m, err := scanMessage(t.tx.QueryRow(`SELECT `+msgCols+` FROM messages m WHERE m.id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Message{}, false, nil
	}
	if err != nil {
		return Message{}, false, err
	}
	m.To, err = t.recipientNames(m.ID)
	return m, err == nil, err
}

func (t *Tx) queryMessages(q string, args ...any) ([]Message, error) {
	return t.queryMessagesVia(false, q, args...)
}

// queryMessagesVia 는 withVia 이면 쿼리의 마지막 열(r.read_via)을 Message.ReadVia 로 읽는다.
func (t *Tx) queryMessagesVia(withVia bool, q string, args ...any) ([]Message, error) {
	rows, err := t.tx.Query(q, args...)
	if err != nil {
		return nil, err
	}
	var out []Message
	for rows.Next() {
		var m Message
		var err error
		if withVia {
			var via string
			m, err = scanMessage(&viaScanner{rows, &via})
			m.ReadVia = via
		} else {
			m, err = scanMessage(rows)
		}
		if err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, m)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		if out[i].To, err = t.recipientNames(out[i].ID); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// ThreadMessages 는 스레드의 모든 메시지를 seq 순으로 돌려준다.
func (t *Tx) ThreadMessages(threadID string) ([]Message, error) {
	return t.queryMessages(`SELECT `+msgCols+` FROM messages m WHERE m.thread_id=? ORDER BY m.seq`, threadID)
}

// ThreadParticipants 는 스레드의 발신·수신 세션 이름(중복 제거)이다. system 발신자는 제외한다.
func (t *Tx) ThreadParticipants(threadID string) ([]string, error) {
	rows, err := t.tx.Query(`SELECT name FROM (
			SELECT from_session AS name FROM messages WHERE thread_id=? AND from_sid>0
			UNION
			SELECT r.session_name FROM recipients r JOIN messages m ON m.id=r.message_id WHERE m.thread_id=?
		) ORDER BY name`, threadID, threadID)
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

// ThreadWriters 는 스레드에 글을 쓴 세션 이름(중복 제거, system 제외)이다. 방 스레드의 hop_cap 알림 대상이다.
func (t *Tx) ThreadWriters(threadID string) ([]string, error) {
	rows, err := t.tx.Query(`SELECT DISTINCT from_session FROM messages WHERE thread_id=? AND from_sid>0 ORDER BY from_session`, threadID)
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

// IsParticipant 는 세션 name 이 스레드의 참여자인지 알려 준다. 방 스레드는 세션의 사람이 현재 방 참여자인지로 판정한다(접근 판정 헬퍼).
func (t *Tx) IsParticipant(threadID, name string) (bool, error) {
	if room, err := t.threadRoom(threadID); err != nil {
		return false, err
	} else if room != 0 {
		return t.IsRoomMember(room, personOf(name))
	}
	ps, err := t.ThreadParticipants(threadID)
	if err != nil {
		return false, err
	}
	for _, p := range ps {
		if p == name {
			return true, nil
		}
	}
	return false, nil
}

// Thread 는 스레드 카운터를 돌려준다. 없으면 ok=false.
func (t *Tx) Thread(id string) (hop int, frozen bool, ok bool, err error) {
	var f int
	err = t.tx.QueryRow(`SELECT ai_hop, frozen FROM threads WHERE thread_id=?`, id).Scan(&hop, &f)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, false, nil
	}
	return hop, f != 0, err == nil, err
}

func (t *Tx) SetThread(id string, hop int, frozen bool) error {
	_, err := t.tx.Exec(`INSERT INTO threads(thread_id, ai_hop, frozen) VALUES(?,?,?)
		ON CONFLICT(thread_id) DO UPDATE SET ai_hop=excluded.ai_hop, frozen=excluded.frozen`, id, hop, b2i(frozen))
	return err
}

// DedupGet 은 (person, key) 로 7일 안의 기존 메시지 id 를 찾는다.
func (t *Tx) DedupGet(person, key string) (string, bool, error) {
	var id string
	err := t.tx.QueryRow(`SELECT message_id FROM dedup WHERE person=? AND key=? AND created>?`,
		person, key, ts(t.now.Add(-DedupRetention))).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return id, err == nil, err
}

func (t *Tx) DedupPut(person, key, msgID string) error {
	_, err := t.tx.Exec(`INSERT OR REPLACE INTO dedup(person, key, message_id, created) VALUES(?,?,?,?)`,
		person, key, msgID, ts(t.now))
	return err
}

// CountSent 는 세션이 since 이후 보낸 메시지 수다(system 제외).
func (t *Tx) CountSent(sid int64, since time.Time) (int, error) {
	var n int
	err := t.tx.QueryRow(`SELECT COUNT(*) FROM messages WHERE from_sid=? AND created_at>?`, sid, ts(since)).Scan(&n)
	return n, err
}

// CountSentOrigin 은 세션이 since 이후 origin(human|mail)으로 보낸 메시지 수다.
func (t *Tx) CountSentOrigin(sid int64, since time.Time, origin string) (int, error) {
	var n int
	err := t.tx.QueryRow(`SELECT COUNT(*) FROM messages WHERE from_sid=? AND created_at>? AND origin=?`,
		sid, ts(since), origin).Scan(&n)
	return n, err
}

// CountSentByPerson 은 사람이 since 이후 보낸 메시지 수다(system 제외).
func (t *Tx) CountSentByPerson(person string, since time.Time) (int, error) {
	var n int
	err := t.tx.QueryRow(`SELECT COUNT(*) FROM messages WHERE from_person=? AND created_at>?`, person, ts(since)).Scan(&n)
	return n, err
}

// InsertSystem 은 서버가 만드는 kind=system 메시지를 한 세션 앞으로 넣는다(wake 대상 아님).
func (t *Tx) InsertSystem(threadID, to, subject, text string, hop int) (Message, error) {
	return t.InsertMessage(Message{
		ID: NewULID(t.now), ThreadID: threadID, FromPerson: "system", FromSession: "system",
		To: []string{to}, Kind: KindSystem, Subject: subject, Text: text,
		TTLSeconds: int(DefaultTTL / time.Second), ExpiresAt: t.now.Add(DefaultTTL),
		Origin: "system", AIHop: hop, CreatedAt: t.now,
	})
}

// InsertRoomSystemTo 는 방 스레드의 서버 알림이다: room_id 를 단 kind=system 글 한 건을 넣고 to 세션들에 수신 행을 만든다
// (방 접근 규칙이 적용되고 깨우지 않는다). to 가 비어도 방 타임라인에는 글이 남는다.
func (t *Tx) InsertRoomSystemTo(roomID int64, threadID string, to []string, subject, text string, hop int) (Message, error) {
	off := map[string]bool{}
	for _, n := range to {
		off[n] = true
	}
	return t.InsertMessage(Message{
		ID: NewULID(t.now), ThreadID: threadID, FromPerson: "system", FromSession: "system",
		To: to, Kind: KindSystem, Subject: subject, Text: text,
		TTLSeconds: int(DefaultTTL / time.Second), ExpiresAt: t.now.Add(DefaultTTL),
		Origin: "system", AIHop: hop, CreatedAt: t.now, RoomID: roomID, WakeOff: off,
	})
}

// UnreadCount 는 heartbeat 의 unread 수다(아직 배달 안 된 건).
func (t *Tx) UnreadCount(name string) (int, error) {
	var n int
	err := t.tx.QueryRow(`SELECT COUNT(*) FROM recipients r JOIN messages m ON m.id=r.message_id
		WHERE r.session_name=? AND r.dlq_reason='' AND r.delivered_at=0 AND r.read_at=0 AND m.expires_at>?`,
		name, ts(t.now)).Scan(&n)
	return n, err
}

// MaxInboxBytes 는 inbox 한 번에 돌려주는 본문 바이트 상한이다(최소 1건은 항상 돌려준다).
const MaxInboxBytes = 4<<20 - 8<<10 // 응답 래퍼 여유 8KiB

// Inbox 는 세션 앞 미읽음 메시지를 돌려주고 delivered_at 을 기록한다.
// 아직 배달되지 않은 메시지를 먼저(seq 순), 남는 자리에 배달됐지만 ack 대기 중인 메시지를 채운다.
// 전체 바이트 상한 안에 든 건만 돌려주고 그 건만 배달 처리한다.
func (t *Tx) Inbox(name string, limit int) ([]Message, error) {
	return t.InboxSized(name, limit, nil)
}

// InboxSized 는 Inbox 와 같되 항목별 크기(size)를 호출자가 정한다(실제 응답 인코딩 크기).
// size 가 nil 이면 본문 길이로 어림한다. 누적이 MaxInboxBytes 를 넘기 전까지의 건만 돌려주고 배달 처리한다.
func (t *Tx) InboxSized(name string, limit int, size func(Message) int) ([]Message, error) {
	msgs, err := t.queryMessagesVia(true, `SELECT `+msgCols+`, r.read_via FROM messages m JOIN recipients r ON r.message_id=m.id
		WHERE r.session_name=? AND r.dlq_reason='' AND r.delivered_at=0 AND m.expires_at>? ORDER BY m.seq LIMIT ?`,
		name, ts(t.now), limit)
	if err != nil {
		return nil, err
	}
	unread := len(msgs)
	if rest := limit - len(msgs); rest > 0 {
		pending, err := t.queryMessagesVia(true, `SELECT `+msgCols+`, r.read_via FROM messages m JOIN recipients r ON r.message_id=m.id
			WHERE r.session_name=? AND r.dlq_reason='' AND r.delivered_at<>0 AND m.ack_required=1 AND r.acked_at=0
			ORDER BY m.seq LIMIT ?`, name, rest)
		if err != nil {
			return nil, err
		}
		msgs = append(msgs, pending...)
	}
	total := 0
	for i, m := range msgs {
		if size != nil {
			total += size(m)
		} else {
			total += len(m.Subject) + len(m.Text) + 512
		}
		if total > MaxInboxBytes && i > 0 {
			msgs = msgs[:i]
			break
		}
	}
	// 배달 기록은 조회가 끝난 뒤에 한다(방금 배달 처리한 건이 ack 대기로 다시 잡히지 않게).
	return msgs, t.markDelivered(msgs[:min(unread, len(msgs))], name)
}

func (t *Tx) markDelivered(ms []Message, name string) error {
	for _, m := range ms {
		if _, err := t.tx.Exec(`UPDATE recipients SET delivered_at=? WHERE message_id=? AND session_name=? AND delivered_at=0`,
			ts(t.now), m.ID, name); err != nil {
			return err
		}
	}
	return nil
}

// CanRead 는 세션 name 이 그 메시지의 발신 세션이거나 수신자인지 알려 준다. 부작용이 없다.
// 방 글은 수신 행이 아니라 세션의 사람이 현재 방 참여자인지로 판정한다(나간 사람·퇴사자는 읽지 못한다).
func (t *Tx) CanRead(m Message, name string) bool {
	if m.RoomID != 0 {
		ok, err := t.IsRoomMember(m.RoomID, personOf(name))
		return err == nil && ok
	}
	if m.FromSession == name && m.FromSID > 0 {
		return true
	}
	for _, to := range m.To {
		if to == name {
			return true
		}
	}
	return false
}

// Ack 는 수신자의 ack 를 기록한다. found=메시지 존재, recipient=name 이 수신자인지.
func (t *Tx) Ack(id, name string) (found, recipient, updated bool, err error) {
	var n int
	if err = t.tx.QueryRow(`SELECT COUNT(*) FROM messages WHERE id=?`, id).Scan(&n); err != nil || n == 0 {
		return false, false, false, err
	}
	var rn int
	if err = t.tx.QueryRow(`SELECT COUNT(*) FROM recipients WHERE message_id=? AND session_name=?`, id, name).Scan(&rn); err != nil {
		return true, false, false, err
	}
	if rn == 0 {
		return true, false, false, nil
	}
	r, err := t.tx.Exec(`UPDATE recipients SET acked_at=?, delivered_at=CASE WHEN delivered_at=0 THEN ? ELSE delivered_at END
		WHERE message_id=? AND session_name=? AND acked_at=0`, ts(t.now), ts(t.now), id, name)
	if err != nil {
		return true, true, false, err
	}
	m, _ := r.RowsAffected()
	return true, true, m > 0, nil
}

// PendingWake 는 afterSeq 보다 새롭고 아직 배달되지 않은 wake 대상 메시지의 수와 최대 seq 다. system 은 제외한다.
func (t *Tx) PendingWake(name string, afterSeq int64) (count int, maxSeq int64, err error) {
	err = t.tx.QueryRow(`SELECT COUNT(*), COALESCE(MAX(m.seq),0) FROM messages m JOIN recipients r ON r.message_id=m.id
		WHERE r.session_name=? AND r.wake=1 AND m.seq>? AND m.kind<>'system' AND r.delivered_at=0 AND r.read_at=0 AND r.dlq_reason='' AND m.expires_at>?`,
		name, afterSeq, ts(t.now)).Scan(&count, &maxSeq)
	return
}

// SetWake 는 wake 를 기록한다(커서 전진, last_notified_at=now). 메시지 턴 판정용 last_wake_at 은 건드리지 않는다
// (클라이언트가 heartbeat mail_turn 으로 보고한다). 커서가 expect 일 때만 반영하고 반영 여부를 돌려준다.
func (t *Tx) SetWake(sid, expectCursor, newCursor int64) (bool, error) {
	r, err := t.tx.Exec(`UPDATE sessions SET wake_cursor=?, last_notified_at=? WHERE id=? AND wake_cursor=?`,
		newCursor, ts(t.now), sid, expectCursor)
	if err != nil {
		return false, err
	}
	n, _ := r.RowsAffected()
	return n > 0, nil
}

// MaxSeq 는 현재 최대 seq 다.
func (t *Tx) MaxSeq() (int64, error) {
	var n int64
	err := t.tx.QueryRow(`SELECT COALESCE(MAX(seq),0) FROM messages`).Scan(&n)
	return n, err
}

// ExpireSweep 은 TTL 이 지난 미배달 수신분을 dlq(expired)로 옮기고, 발신 세션에 system 메시지를 넣는다.
// 만료 처리한 메시지 수를 돌려준다.
func (t *Tx) ExpireSweep() (int, error) {
	rows, err := t.tx.Query(`SELECT DISTINCT m.id FROM messages m JOIN recipients r ON r.message_id=m.id
		WHERE m.kind<>'system' AND m.expires_at<=? AND r.delivered_at=0 AND r.read_at=0 AND r.dlq_reason=''`, ts(t.now))
	if err != nil {
		return 0, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	for _, id := range ids {
		m, ok, err := t.MessageByID(id)
		if err != nil || !ok {
			return 0, err
		}
		var dead []string
		recs, err := t.Recipients(id)
		if err != nil {
			return 0, err
		}
		for _, r := range recs {
			if r.DeliveredAt.IsZero() && r.ReadAt.IsZero() && r.DLQReason == "" {
				dead = append(dead, r.Session)
			}
		}
		if _, err := t.tx.Exec(`UPDATE recipients SET dlq_reason='expired' WHERE message_id=? AND delivered_at=0 AND read_at=0 AND dlq_reason=''`, id); err != nil {
			return 0, err
		}
		if _, err := t.tx.Exec(`INSERT OR IGNORE INTO dlq(message_id, reason, at) VALUES(?, 'expired', ?)`, id, ts(t.now)); err != nil {
			return 0, err
		}
		if m.FromSID > 0 && m.RoomID == 0 { // 방 행은 반송 없이 감사만 남긴다
			text := fmt.Sprintf("메시지 %s(제목: %s)가 TTL 안에 배달되지 않아 만료됐다. 미배달 수신자: %v", m.ID, m.Subject, dead)
			if _, err := t.InsertSystem(m.ThreadID, m.FromSession, "메시지 만료", text, m.AIHop); err != nil {
				return 0, err
			}
		}
		if err := t.Audit("system", "message.expired", m.ID, "", map[string]any{"to": dead}); err != nil {
			return 0, err
		}
	}
	return len(ids), nil
}

// DeadLetterFor 는 name 앞으로 온 미배달 수신분과 ack 대기 수신분(system 포함)을 DLQ(reason)로 옮기고
// 발신 세션에 system 메시지를 보낸다. why 는 미배달 문구에, cause 는 ack 대기 문구의 사유에 들어간다.
// 옮긴 메시지 수를 돌려준다.
func (t *Tx) DeadLetterFor(name, reason, why, cause string) (int, error) {
	rows, err := t.tx.Query(`SELECT m.id FROM messages m JOIN recipients r ON r.message_id=m.id
		WHERE r.session_name=? AND r.dlq_reason='' AND r.acked_at=0 AND (r.delivered_at=0 OR m.ack_required=1)`, name)
	if err != nil {
		return 0, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	for _, id := range ids {
		m, ok, err := t.MessageByID(id)
		if err != nil || !ok {
			return 0, err
		}
		recs, err := t.Recipients(id) // 배달 여부는 DLQ 로 옮기기 전 상태로 판단한다
		if err != nil {
			return 0, err
		}
		if _, err := t.tx.Exec(`UPDATE recipients SET dlq_reason=? WHERE message_id=? AND session_name=?`, reason, id, name); err != nil {
			return 0, err
		}
		if _, err := t.tx.Exec(`INSERT OR IGNORE INTO dlq(message_id, reason, at) VALUES(?,?,?)`, id, reason, ts(t.now)); err != nil {
			return 0, err
		}
		if m.FromSID > 0 && m.RoomID == 0 { // 방 행은 반송 없이 감사만 남긴다
			delivered, readByHuman := false, false
			for _, rc := range recs {
				if rc.Session == name && (!rc.DeliveredAt.IsZero() || !rc.ReadAt.IsZero()) {
					delivered = true
				}
				if rc.Session == name && !rc.ReadAt.IsZero() {
					readByHuman = true
				}
			}
			// 사람이 콘솔에서 이미 읽은 ack 불요 메시지는 반송 알림을 보내지 않는다. 행은 위에서 DLQ 로 옮겼으니
			// 같은 이름의 새 세션이 이어받지 않고, 콘솔 상태는 read 로 남는다(consoleState).
			if readByHuman && !m.AckRequired {
				continue
			}
			text := fmt.Sprintf("메시지 %s(제목: %s)를 %s 배달하지 못했다. 수신 세션: %s", m.ID, m.Subject, why, name)
			if delivered {
				text = fmt.Sprintf("메시지 %s(제목: %s)는 확인(ack)받지 못한 채 수신 세션 %s 이(가) 정리됐다. 사유: %s", m.ID, m.Subject, name, cause)
			}
			if _, err := t.InsertSystem(m.ThreadID, m.FromSession, "메시지 반송", text, m.AIHop); err != nil {
				return 0, err
			}
		}
	}
	return len(ids), nil
}

// CanView 는 세션 name 이 그 메시지를 읽을 수 있는지 알려 준다(읽기 가시성, 부작용 없음). 쓰기 판정에는 CanRead 를 쓴다.
// 방 글(방 system 글 포함)은 공개 방이면 누구나, 비공개 방이면 현재 참여자만 읽는다. room_id=0 인 system 글은 수신자만,
// 그 밖의 메시지는 로그인한 팀원 전원이 읽는다.
func (t *Tx) CanView(m Message, name string) bool {
	switch {
	case m.RoomID != 0:
		ok, err := t.RoomReadable(m.RoomID, personOf(name))
		return err == nil && ok
	case m.Kind == KindSystem:
		return t.CanRead(m, name)
	}
	return true
}
