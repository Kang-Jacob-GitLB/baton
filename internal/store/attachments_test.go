package store

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

// v8 DB(첨부가 없던 스키마)가 v9 로 올라가도 기존 데이터는 그대로이고, 되돌림 절차(v9 행 삭제)로 v8 코드의 INSERT 가 계속 돈다.
func TestMigrateV8ToV9Attachments(t *testing.T) {
	p := filepath.Join(t.TempDir(), "mail.db")
	raw, err := sql.Open("sqlite", p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`CREATE TABLE schema_version(version INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	for v := 0; v < 8; v++ {
		if _, err := raw.Exec(migrations[v]); err != nil {
			t.Fatalf("v%d: %v", v+1, err)
		}
		raw.Exec(`INSERT INTO schema_version(version) VALUES(?)`, v+1)
	}
	for _, q := range []string{
		`INSERT INTO persons(id, created) VALUES('frank', 1)`,
		`INSERT INTO messages(id, thread_id, from_person, from_session, kind, subject, body, ttl_seconds, expires_at, origin, created_at)
			VALUES('M1','M1','frank','frank.h.p#1','info','s','b',60,4102444800000000000,'human',1)`,
	} {
		if _, err := raw.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	raw.Close()

	d, err := Open(p)
	if err != nil {
		t.Fatalf("v9 마이그레이션: %v", err)
	}
	defer d.Close()
	var v int
	d.sql.QueryRow(`SELECT MAX(version) FROM schema_version`).Scan(&v)
	if v != 9 || SchemaVersion() != 9 {
		t.Fatalf("버전 = %d / %d", v, SchemaVersion())
	}
	var n int
	d.sql.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name IN ('attachments','attachments_message','attachments_person','attachments_expiry')`).Scan(&n)
	if n != 4 {
		t.Errorf("첨부 표·인덱스 = %d", n)
	}
	d.sql.QueryRow(`SELECT COUNT(*) FROM messages WHERE id='M1'`).Scan(&n)
	if n != 1 {
		t.Error("기존 메시지가 사라졌다")
	}
	// 되돌림: v9 행만 지우면 v8 코드로 읽힌다. 새 표는 그대로 남지만 옛 코드는 쓰지 않는다.
	if _, err := d.sql.Exec(`DELETE FROM schema_version WHERE version=9`); err != nil {
		t.Fatal(err)
	}
	d.sql.QueryRow(`SELECT MAX(version) FROM schema_version`).Scan(&v)
	if v != 8 {
		t.Fatalf("되돌린 버전 = %d", v)
	}
	if _, err := d.sql.Exec(`INSERT INTO messages(id, thread_id, from_person, from_session, kind, subject, body, ttl_seconds, expires_at, origin, created_at)
		VALUES('M2','M2','frank','frank.h.p#1','info','s','b',60,4102444800000000000,'human',1)`); err != nil {
		t.Fatalf("v8 INSERT 실패: %v", err)
	}
}

func TestAttachmentLifecycle(t *testing.T) {
	d, _ := openTemp(t)
	err := d.Update(func(tx *Tx) error {
		tx.AddPerson("frank")
		tx.AddPerson("grace")
		fs, _, _ := tx.RegisterSession(RegisterInput{Person: "frank", ClaudeSessionID: "f", Host: "h", Project: "p"})
		fs2, _, _ := tx.RegisterSession(RegisterInput{Person: "frank", ClaudeSessionID: "f2", Host: "h2", Project: "p"})
		now := tx.Now()
		mk := func(id string, sess Session, size int64) Attachment {
			return Attachment{ID: id, Person: sess.Person, SessionID: sess.ID, SessionName: sess.Name, Name: id + ".txt", Size: size,
				SHA256: "x", Type: "text/plain", Kind: "text", Created: now, ExpiresAt: now.Add(AttachmentUnlinkedTTL)}
		}
		if err := tx.InsertAttachment(mk("A1", fs, 100), 1000, 5000); err != nil {
			return err
		}
		// 사람 한도·서버 한도
		if err := tx.InsertAttachment(mk("A2", fs, 901), 1000, 5000); err != ErrAttachmentQuota {
			t.Errorf("사람 한도 = %v", err)
		}
		g, _, _ := tx.RegisterSession(RegisterInput{Person: "grace", ClaudeSessionID: "g", Host: "h", Project: "p"})
		if err := tx.InsertAttachment(mk("A3", g, 4901), 6000, 5000); err != ErrAttachmentQuota {
			t.Errorf("서버 한도 = %v", err)
		}
		// 연결 규칙: 같은 세션만, 한 번만.
		if _, ok, _ := tx.LinkableAttachments([]string{"A1"}, "frank", fs2.ID, now); ok {
			t.Error("다른 세션이 연결할 수 있다")
		}
		if _, ok, _ := tx.LinkableAttachments([]string{"A1"}, "grace", fs.ID, now); ok {
			t.Error("다른 사람이 연결할 수 있다")
		}
		if _, ok, _ := tx.LinkableAttachments([]string{"A1", "A1"}, "frank", fs.ID, now); ok {
			t.Error("같은 id 중복을 받았다")
		}
		if _, ok, _ := tx.LinkableAttachments([]string{"A1"}, "frank", fs.ID, now.Add(2*time.Hour)); ok {
			t.Error("기한이 지난 미연결 첨부를 받았다")
		}
		if as, ok, err := tx.LinkableAttachments([]string{"A1"}, "frank", fs.ID, now); err != nil || !ok || len(as) != 1 {
			t.Fatalf("연결 가능 = %v %v %v", as, ok, err)
		}
		m := roomMsg(tx, 0, fs, []string{g.Name}, "첨부")
		if err := tx.LinkAttachments([]string{"A1"}, m.ID, "frank", fs.ID, now.Add(30*24*time.Hour), now); err != nil {
			return err
		}
		if err := tx.LinkAttachments([]string{"A1"}, m.ID, "frank", fs.ID, now.Add(time.Hour), now); err != ErrAttachmentLink {
			t.Errorf("두 번 연결 = %v", err)
		}
		by, _ := tx.AttachmentsOfMessages([]string{m.ID, "none"})
		if len(by[m.ID]) != 1 || by[m.ID][0].ID != "A1" || len(by["none"]) != 0 {
			t.Errorf("메시지 첨부 = %v", by)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// 스윕: 미연결 만료는 행째, 연결된 첨부는 보존 기간이 지나면 내용만(purged_at) 지운다.
func TestSweepAttachments(t *testing.T) {
	d, _ := openTemp(t)
	cur := time.Now()
	d.Clock = func() time.Time { return cur }
	var linkedID string
	err := d.Update(func(tx *Tx) error {
		tx.AddPerson("frank")
		fs, _, _ := tx.RegisterSession(RegisterInput{Person: "frank", ClaudeSessionID: "f", Host: "h", Project: "p"})
		now := tx.Now()
		for _, id := range []string{"U1", "L1"} {
			if err := tx.InsertAttachment(Attachment{ID: id, Person: "frank", SessionID: fs.ID, SessionName: fs.Name, Name: id, Size: 10,
				SHA256: "x", Type: "text/plain", Kind: "text", Created: now, ExpiresAt: now.Add(AttachmentUnlinkedTTL)}, 0, 0); err != nil {
				return err
			}
		}
		m := roomMsg(tx, 0, fs, []string{fs.Name}, "x")
		linkedID = m.ID
		return tx.LinkAttachments([]string{"L1"}, m.ID, "frank", fs.ID, now.Add(24*time.Hour), now)
	})
	if err != nil {
		t.Fatal(err)
	}
	cur = cur.Add(2 * time.Hour) // 미연결 기한(1시간)만 지났다
	err = d.Update(func(tx *Tx) error {
		files, err := tx.SweepAttachments()
		if err != nil || len(files) != 1 || files[0] != "U1" {
			t.Fatalf("1차 스윕 = %v %v", files, err)
		}
		if _, ok, _ := tx.AttachmentByID("U1"); ok {
			t.Error("미연결 만료 행이 남았다")
		}
		if a, ok, _ := tx.AttachmentByID("L1"); !ok || !a.PurgedAt.IsZero() {
			t.Error("연결된 첨부를 일찍 지웠다")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	cur = cur.Add(48 * time.Hour)
	err = d.Update(func(tx *Tx) error {
		files, err := tx.SweepAttachments()
		if err != nil || len(files) != 1 || files[0] != "L1" {
			t.Fatalf("2차 스윕 = %v %v", files, err)
		}
		a, ok, _ := tx.AttachmentByID("L1")
		if !ok || a.PurgedAt.IsZero() || !a.Expired(tx.Now()) || a.MessageID != linkedID {
			t.Errorf("내용 삭제 표시 = %+v", a)
		}
		if live, _ := tx.LiveAttachmentIDs(); len(live) != 0 {
			t.Errorf("살아 있는 첨부 = %v", live)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
