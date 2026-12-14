package store

import (
	"database/sql"
	"errors"
	"time"
)

// 대용량 첨부의 올리는 중 상태(docs/FILES-PLAN.md 2단계). 조각 내용은 서버 디스크 files/uploads/<id>.part 에 있고
// 이 표는 메타와 받은 조각 목록만 갖는다. 완료하면 같은 id 로 attachments(class='large') 행이 생긴다.

const (
	// UploadTTL 은 마지막 조각을 받은 시각부터 센 업로드 보관 시간이다.
	UploadTTL = 24 * time.Hour
	// SweepUploadBatch 는 스윕 한 번이 지우는 업로드 행 수 상한이다.
	SweepUploadBatch = 100
)

var (
	// ErrTooManyUploads 는 사람당 열린 업로드 수 상한을 넘겼을 때다.
	ErrTooManyUploads = errors.New("열린 업로드가 너무 많다")
	// ErrUploadGone 은 갱신하려는 업로드 행이 없을 때다(만료·삭제·이미 완료).
	ErrUploadGone = errors.New("업로드가 없다")
)

// Upload 는 올리는 중인 대용량 첨부 하나다.
type Upload struct {
	ID          string
	Person      string
	SessionID   int64
	SessionName string
	Name        string
	Size        int64
	SHA256      string
	ChunkSize   int64
	Created     time.Time
	ExpiresAt   time.Time
}

// Chunks 는 조각 수 ceil(Size/ChunkSize)다.
func (u Upload) Chunks() int {
	if u.ChunkSize <= 0 {
		return 0
	}
	return int((u.Size + u.ChunkSize - 1) / u.ChunkSize)
}

const uploadCols = `id, person, session_id, session_name, name, size, sha256, chunk_size, created, expires_at`

func scanUpload(r rowScanner) (Upload, error) {
	var u Upload
	var cr, ex int64
	if err := r.Scan(&u.ID, &u.Person, &u.SessionID, &u.SessionName, &u.Name, &u.Size, &u.SHA256, &u.ChunkSize, &cr, &ex); err != nil {
		return Upload{}, err
	}
	u.Created, u.ExpiresAt = fromTS(cr), fromTS(ex)
	return u, nil
}

// LargeUsage 는 사람과 서버 전체가 쓰는 대용량 바이트다: 내용을 지우지 않은 class='large' 첨부와 예약 중인(올리는 중) 업로드의 선언 크기 합.
func (t *Tx) LargeUsage(person string) (personBytes, totalBytes int64, err error) {
	var pa, ta, pu, tu int64
	if err = t.tx.QueryRow(`SELECT COALESCE(SUM(CASE WHEN person=? THEN size ELSE 0 END),0), COALESCE(SUM(size),0)
		FROM attachments WHERE purged_at=0 AND class='large'`, person).Scan(&pa, &ta); err != nil {
		return
	}
	if err = t.tx.QueryRow(`SELECT COALESCE(SUM(CASE WHEN person=? THEN size ELSE 0 END),0), COALESCE(SUM(size),0) FROM uploads`, person).Scan(&pu, &tu); err != nil {
		return
	}
	return pa + pu, ta + tu, nil
}

// CountOpenUploads 는 사람이 올리는 중인 업로드 수다.
func (t *Tx) CountOpenUploads(person string) (n int, err error) {
	err = t.tx.QueryRow(`SELECT COUNT(*) FROM uploads WHERE person=?`, person).Scan(&n)
	return
}

// InsertUpload 는 업로드를 만들며 쿼터를 예약한다. 열린 업로드 수·사람 한도·서버 한도를 같은 트랜잭션에서 판정한다(0 이면 한도 없음).
func (t *Tx) InsertUpload(u Upload, personMax, totalMax int64, maxOpen int) error {
	if maxOpen > 0 {
		n, err := t.CountOpenUploads(u.Person)
		if err != nil {
			return err
		}
		if n >= maxOpen {
			return ErrTooManyUploads
		}
	}
	pb, tb, err := t.LargeUsage(u.Person)
	if err != nil {
		return err
	}
	if (personMax > 0 && pb+u.Size > personMax) || (totalMax > 0 && tb+u.Size > totalMax) {
		return ErrAttachmentQuota
	}
	_, err = t.tx.Exec(`INSERT INTO uploads(`+uploadCols+`) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		u.ID, u.Person, u.SessionID, u.SessionName, u.Name, u.Size, u.SHA256, u.ChunkSize, ts(u.Created), ts(u.ExpiresAt))
	return err
}

// UploadByID 는 업로드 한 건을 읽는다(만료 여부는 호출자가 본다).
func (t *Tx) UploadByID(id string) (Upload, bool, error) {
	u, err := scanUpload(t.tx.QueryRow(`SELECT `+uploadCols+` FROM uploads WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Upload{}, false, nil
	}
	return u, err == nil, err
}

// UploadChunks 는 받은 조각 번호별 sha256 이다.
func (t *Tx) UploadChunks(id string) (map[int]string, error) {
	rows, err := t.tx.Query(`SELECT idx, sha256 FROM upload_chunks WHERE upload_id=?`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int]string{}
	for rows.Next() {
		var i int
		var sha string
		if err := rows.Scan(&i, &sha); err != nil {
			return nil, err
		}
		out[i] = sha
	}
	return out, rows.Err()
}

// PutUploadChunk 는 받은 조각을 기록하고 업로드 만료를 expires 로 늘린다. 같은 번호가 있으면 덮어쓴다.
// 업로드 행이 없거나 이미 만료됐으면 ErrUploadGone 이다. 기록 뒤 받은 조각 수를 돌려준다.
func (t *Tx) PutUploadChunk(id string, idx int, size int64, sha string, expires time.Time) (received int, err error) {
	r, err := t.tx.Exec(`UPDATE uploads SET expires_at=? WHERE id=? AND expires_at>?`, ts(expires), id, ts(t.now))
	if err != nil {
		return 0, err
	}
	if n, _ := r.RowsAffected(); n != 1 {
		return 0, ErrUploadGone
	}
	if _, err := t.tx.Exec(`INSERT OR REPLACE INTO upload_chunks(upload_id, idx, size, sha256) VALUES(?,?,?,?)`, id, idx, size, sha); err != nil {
		return 0, err
	}
	err = t.tx.QueryRow(`SELECT COUNT(*) FROM upload_chunks WHERE upload_id=?`, id).Scan(&received)
	return
}

// FinishUpload 는 완료한 업로드를 대용량 첨부 행으로 바꾼다. 쿼터 예약이 그대로 옮겨 가므로 쿼터를 다시 판정하지 않는다.
// 업로드 행이 없으면 ErrUploadGone 이다(호출자가 롤백한다).
func (t *Tx) FinishUpload(id, person string, a Attachment) error {
	if _, err := t.tx.Exec(`DELETE FROM upload_chunks WHERE upload_id=?`, id); err != nil {
		return err
	}
	r, err := t.tx.Exec(`DELETE FROM uploads WHERE id=? AND person=?`, id, person)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n != 1 {
		return ErrUploadGone
	}
	a.Class = ClassLarge
	return t.insertAttachmentRow(a)
}

// DeleteUpload 는 올리는 중인 업로드의 행과 조각 기록을 지운다(예약 쿼터도 풀린다). 지웠으면 true.
func (t *Tx) DeleteUpload(id, person string) (bool, error) {
	r, err := t.tx.Exec(`DELETE FROM uploads WHERE id=? AND person=?`, id, person)
	if err != nil {
		return false, err
	}
	n, _ := r.RowsAffected()
	if n == 0 {
		return false, nil
	}
	_, err = t.tx.Exec(`DELETE FROM upload_chunks WHERE upload_id=?`, id)
	return true, err
}

// DeleteUnlinkedLarge 는 완료했지만 메시지에 달지 않은 대용량 첨부 행을 지운다. 지웠으면 true(파일은 호출자가 지운다).
func (t *Tx) DeleteUnlinkedLarge(id, person string) (bool, error) {
	r, err := t.tx.Exec(`DELETE FROM attachments WHERE id=? AND person=? AND class='large' AND message_id='' AND purged_at=0`, id, person)
	if err != nil {
		return false, err
	}
	n, _ := r.RowsAffected()
	return n > 0, nil
}

// SweepUploads 는 만료한 업로드의 행과 조각 기록을 SweepUploadBatch 건까지 지우고 id 를 돌려준다(파일은 호출자가 커밋 뒤에 지운다).
func (t *Tx) SweepUploads() ([]string, error) {
	rows, err := t.tx.Query(`SELECT id FROM uploads WHERE expires_at<=? ORDER BY expires_at LIMIT ?`, ts(t.now), SweepUploadBatch)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, id := range ids {
		if _, err := t.tx.Exec(`DELETE FROM upload_chunks WHERE upload_id=?`, id); err != nil {
			return nil, err
		}
		if _, err := t.tx.Exec(`DELETE FROM uploads WHERE id=?`, id); err != nil {
			return nil, err
		}
	}
	return ids, nil
}

// LiveUploadIDs 는 조각 파일이 디스크에 있어야 하는 업로드 id 집합이다(고아 파일 정리용).
func (t *Tx) LiveUploadIDs() (map[string]bool, error) {
	rows, err := t.tx.Query(`SELECT id FROM uploads`)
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

// ClaimUnlinkedLarge 는 같은 사람의 미연결 대용량 첨부를 돌려주며, 올린 세션이 다르면 요청 세션의 것으로 넘긴다
// (세션이 바뀐 뒤 이어서 완료 응답을 받은 쪽이 메시지에 달 수 있게 한다). 메시지에 달렸거나 만료·내용 삭제됐으면 ok=false 다.
func (t *Tx) ClaimUnlinkedLarge(id, person string, sessionID int64, sessionName string) (Attachment, bool, error) {
	a, ok, err := t.AttachmentByID(id)
	if err != nil || !ok || a.Class != ClassLarge || a.Person != person || a.MessageID != "" || a.Expired(t.now) {
		return Attachment{}, false, err
	}
	if a.SessionID != sessionID {
		if _, err := t.tx.Exec(`UPDATE attachments SET session_id=?, session_name=? WHERE id=? AND message_id=''`, sessionID, sessionName, id); err != nil {
			return Attachment{}, false, err
		}
		a.SessionID, a.SessionName = sessionID, sessionName
	}
	return a, true, nil
}

// PendingUploadBytes 는 올리는 중인 업로드가 아직 쓰지 않은 예약 바이트다(선언 크기 합 - 받은 조각 크기 합).
func (t *Tx) PendingUploadBytes() (n int64, err error) {
	err = t.tx.QueryRow(`SELECT COALESCE((SELECT SUM(size) FROM uploads),0) - COALESCE((SELECT SUM(c.size) FROM upload_chunks c JOIN uploads u ON u.id=c.upload_id),0)`).Scan(&n)
	return
}
