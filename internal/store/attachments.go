package store

import (
	"database/sql"
	"errors"
	"strings"
	"time"
)

// 첨부 파일 메타(docs/FILES-PLAN.md). 내용은 서버 디스크에 있고 이 표는 메타만 갖는다.

const (
	// AttachmentUnlinkedTTL 은 메시지에 달지 않은 업로드를 보관하는 시간이다.
	AttachmentUnlinkedTTL = time.Hour
	// LargeUnlinkedTTL 은 완료했지만 아직 메시지에 달지 않은 대용량 첨부를 보관하는 시간이다.
	LargeUnlinkedTTL = 24 * time.Hour
	// MaxMessageAttachments 는 메시지당 첨부 상한이다.
	MaxMessageAttachments = 4
)

var (
	// ErrAttachmentQuota 는 사람당 또는 서버 전체 보관 용량을 넘겼을 때다.
	ErrAttachmentQuota = errors.New("첨부 보관 용량을 넘었다")
	// ErrAttachmentLink 는 첨부를 메시지에 다는 갱신 행 수가 기대와 다를 때다(같은 트랜잭션에서 검사한 뒤라 정상이면 나지 않는다).
	ErrAttachmentLink = errors.New("첨부를 메시지에 달지 못했다")
)

// Attachment 는 첨부 한 건의 메타다.
type Attachment struct {
	ID          string
	Person      string
	SessionID   int64
	SessionName string
	Name        string
	Size        int64
	SHA256      string
	Type        string // 판정한 MIME(text/plain, image/png, application/zip 등)
	Kind        string // text|image|pdf|archive (감사용 큰 분류)
	MessageID   string // 비면 미연결
	Created     time.Time
	ExpiresAt   time.Time // 미연결이면 올린 뒤 1시간, 연결되면 보존 기간 끝
	PurgedAt    time.Time // 0 이 아니면 내용을 지운 행이다
	Class       string    // normal|large (빈 값은 normal 로 넣는다)
}

// 첨부 등급.
const (
	ClassNormal = "normal"
	ClassLarge  = "large"
)

// Expired 는 내용을 더 받을 수 없는 첨부인지 알려 준다(내용을 지웠거나 기한이 지났다).
func (a Attachment) Expired(now time.Time) bool {
	return !a.PurgedAt.IsZero() || !a.ExpiresAt.After(now)
}

const attachCols = `id, person, session_id, session_name, name, size, sha256, type, kind, message_id, created, expires_at, purged_at, class`

func scanAttachment(r rowScanner) (Attachment, error) {
	var a Attachment
	var cr, ex, pg int64
	if err := r.Scan(&a.ID, &a.Person, &a.SessionID, &a.SessionName, &a.Name, &a.Size, &a.SHA256, &a.Type, &a.Kind, &a.MessageID, &cr, &ex, &pg, &a.Class); err != nil {
		return Attachment{}, err
	}
	a.Created, a.ExpiresAt, a.PurgedAt = fromTS(cr), fromTS(ex), fromTS(pg)
	return a, nil
}

// AttachmentUsage 는 사람과 서버 전체가 쓰는 일반 첨부 바이트다(내용을 지우지 않은 행, 미연결 포함). 대용량은 LargeUsage 가 따로 센다.
func (t *Tx) AttachmentUsage(person string) (personBytes, totalBytes int64, err error) {
	err = t.tx.QueryRow(`SELECT COALESCE(SUM(CASE WHEN person=? THEN size ELSE 0 END),0), COALESCE(SUM(size),0)
		FROM attachments WHERE purged_at=0 AND class='normal'`, person).Scan(&personBytes, &totalBytes)
	return
}

// InsertAttachment 는 업로드한 일반 첨부의 메타를 넣는다. 사람 한도·서버 한도를 같은 트랜잭션에서 다시 확인한다(0 이면 한도 없음).
// 대용량(Class=large)은 업로드 생성 때 쿼터를 예약했으므로 FinishUpload 가 넣는다.
func (t *Tx) InsertAttachment(a Attachment, personMax, totalMax int64) error {
	pb, tb, err := t.AttachmentUsage(a.Person)
	if err != nil {
		return err
	}
	if (personMax > 0 && pb+a.Size > personMax) || (totalMax > 0 && tb+a.Size > totalMax) {
		return ErrAttachmentQuota
	}
	return t.insertAttachmentRow(a)
}

func (t *Tx) insertAttachmentRow(a Attachment) error {
	if a.Class == "" {
		a.Class = ClassNormal
	}
	_, err := t.tx.Exec(`INSERT INTO attachments(`+attachCols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,0,?)`,
		a.ID, a.Person, a.SessionID, a.SessionName, a.Name, a.Size, a.SHA256, a.Type, a.Kind, a.MessageID, ts(a.Created), ts(a.ExpiresAt), a.Class)
	return err
}

// AttachmentByID 는 첨부 한 건을 읽는다.
func (t *Tx) AttachmentByID(id string) (Attachment, bool, error) {
	a, err := scanAttachment(t.tx.QueryRow(`SELECT `+attachCols+` FROM attachments WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Attachment{}, false, nil
	}
	return a, err == nil, err
}

// LinkableAttachments 는 ids 중 이 세션이 올렸고 아직 어느 메시지에도 달지 않았으며 기한이 지나지 않은 첨부를 돌려준다.
// 하나라도 빠지면(없는 id·남의 것·다른 세션·이미 연결·만료) ok=false 다(호출자는 이유를 구분하지 않고 같은 오류로 답한다).
func (t *Tx) LinkableAttachments(ids []string, person string, sessionID int64, now time.Time) (out []Attachment, ok bool, err error) {
	seen := map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			return nil, false, nil
		}
		seen[id] = true
		a, found, err := t.AttachmentByID(id)
		if err != nil {
			return nil, false, err
		}
		if !found || a.MessageID != "" || a.Person != person || a.SessionID != sessionID || !a.PurgedAt.IsZero() || !a.ExpiresAt.After(now) {
			return nil, false, nil
		}
		out = append(out, a)
	}
	return out, true, nil
}

// LinkAttachments 는 첨부를 메시지에 달고 보존 기한을 새로 정한다(일반은 expNormal, 대용량은 expLarge).
// 갱신된 행 수가 ids 와 다르면 ErrAttachmentLink 다(호출자가 롤백한다).
func (t *Tx) LinkAttachments(ids []string, messageID, person string, sessionID int64, expNormal, expLarge time.Time, now time.Time) error {
	for _, id := range ids {
		r, err := t.tx.Exec(`UPDATE attachments SET message_id=?, expires_at=CASE class WHEN 'large' THEN ? ELSE ? END WHERE id=? AND message_id='' AND person=? AND session_id=? AND purged_at=0 AND expires_at>?`,
			messageID, ts(expLarge), ts(expNormal), id, person, sessionID, ts(now))
		if err != nil {
			return err
		}
		if n, _ := r.RowsAffected(); n != 1 {
			return ErrAttachmentLink
		}
	}
	return nil
}

// AttachmentsOfMessages 는 메시지 id 들에 달린 첨부를 모아 돌려준다(첨부가 없는 메시지는 키가 없다).
func (t *Tx) AttachmentsOfMessages(ids []string) (map[string][]Attachment, error) {
	out := map[string][]Attachment{}
	for len(ids) > 0 {
		n := min(len(ids), 200)
		chunk := ids[:n]
		ids = ids[n:]
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		rows, err := t.tx.Query(`SELECT `+attachCols+` FROM attachments WHERE message_id IN (`+strings.TrimSuffix(strings.Repeat("?,", len(chunk)), ",")+`) ORDER BY created, id`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			a, err := scanAttachment(rows)
			if err != nil {
				rows.Close()
				return nil, err
			}
			out[a.MessageID] = append(out[a.MessageID], a)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// FillAttachments 는 메시지들에 첨부 메타를 채운다(읽을 수 있는 메시지에만 호출한다).
func (t *Tx) FillAttachments(ms []*Message) error {
	if len(ms) == 0 {
		return nil
	}
	ids := make([]string, len(ms))
	for i, m := range ms {
		ids[i] = m.ID
	}
	by, err := t.AttachmentsOfMessages(ids)
	if err != nil {
		return err
	}
	for _, m := range ms {
		m.Attachments = by[m.ID]
	}
	return nil
}

// SweepAttachments 는 기한이 지난 첨부를 정리한다. 미연결 업로드는 행째 지우고, 메시지에 단 첨부는 내용만 지우는 표시(purged_at)를 한다.
// 디스크에서 지울 첨부 id 들을 돌려준다(파일 삭제는 호출자가 커밋 뒤에 한다).
func (t *Tx) SweepAttachments() (files []string, err error) {
	now := ts(t.now)
	rows, err := t.tx.Query(`SELECT id, message_id FROM attachments WHERE purged_at=0 AND expires_at<=? ORDER BY expires_at LIMIT ?`, now, SweepAttachmentBatch)
	if err != nil {
		return nil, err
	}
	var unlinked, linked []any
	for rows.Next() {
		var id, msg string
		if err := rows.Scan(&id, &msg); err != nil {
			rows.Close()
			return nil, err
		}
		files = append(files, id)
		if msg == "" {
			unlinked = append(unlinked, id)
		} else {
			linked = append(linked, id)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(unlinked) > 0 {
		if _, err := t.tx.Exec(`DELETE FROM attachments WHERE id IN (`+placeholders(len(unlinked))+`)`, unlinked...); err != nil {
			return nil, err
		}
	}
	if len(linked) > 0 {
		if _, err := t.tx.Exec(`UPDATE attachments SET purged_at=? WHERE id IN (`+placeholders(len(linked))+`)`, append([]any{now}, linked...)...); err != nil {
			return nil, err
		}
	}
	return files, nil
}

// SweepAttachmentBatch 는 스윕 한 번이 처리하는 첨부 행 수 상한이다(남은 것은 다음 스윕이 처리한다).
const SweepAttachmentBatch = 500

func placeholders(n int) string { return strings.TrimSuffix(strings.Repeat("?,", n), ",") }

// DiscardUnlinked 는 사람·세션이 올린 미연결 첨부 행을 지우고 디스크에서 지울 id 를 돌려준다(dedup 재시도로 버려지는 새 업로드 정리).
func (t *Tx) DiscardUnlinked(ids []string, person string, sessionID int64) ([]string, error) {
	var out []string
	for _, id := range ids {
		r, err := t.tx.Exec(`DELETE FROM attachments WHERE id=? AND person=? AND session_id=? AND message_id=''`, id, person, sessionID)
		if err != nil {
			return nil, err
		}
		if n, _ := r.RowsAffected(); n > 0 {
			out = append(out, id)
		}
	}
	return out, nil
}

// LiveAttachmentIDs 는 내용이 디스크에 있어야 하는 첨부 id 집합이다(고아 파일 정리용).
func (t *Tx) LiveAttachmentIDs() (map[string]bool, error) {
	rows, err := t.tx.Query(`SELECT id FROM attachments WHERE purged_at=0`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}
