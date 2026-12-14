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
	if v != SchemaVersion() || v < 9 {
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
	// 되돌림: v9 이상 행을 지우면 v8 코드로 읽힌다. 새 표는 그대로 남지만 옛 코드는 쓰지 않는다.
	if _, err := d.sql.Exec(`DELETE FROM schema_version WHERE version>=9`); err != nil {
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
		if err := tx.LinkAttachments([]string{"A1"}, m.ID, "frank", fs.ID, now.Add(30*24*time.Hour), now.Add(7*24*time.Hour), now); err != nil {
			return err
		}
		if err := tx.LinkAttachments([]string{"A1"}, m.ID, "frank", fs.ID, now.Add(time.Hour), now.Add(time.Hour), now); err != ErrAttachmentLink {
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
		return tx.LinkAttachments([]string{"L1"}, m.ID, "frank", fs.ID, now.Add(24*time.Hour), now.Add(24*time.Hour), now)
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

// v9 DB 가 v10 으로 올라가도 기존 첨부는 class='normal' 이 되고, 되돌림 SQL 뒤에도 옛 코드의 INSERT 가 돈다.
func TestMigrateV9ToV10Large(t *testing.T) {
	p := filepath.Join(t.TempDir(), "mail.db")
	raw, err := sql.Open("sqlite", p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`CREATE TABLE schema_version(version INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	for v := 0; v < 9; v++ {
		if _, err := raw.Exec(migrations[v]); err != nil {
			t.Fatalf("v%d: %v", v+1, err)
		}
		raw.Exec(`INSERT INTO schema_version(version) VALUES(?)`, v+1)
	}
	if _, err := raw.Exec(`INSERT INTO attachments(id, person, session_id, session_name, name, size, sha256, type, kind, created, expires_at)
		VALUES('A1','frank',1,'s','a.txt',3,'x','text/plain','text',1,2)`); err != nil {
		t.Fatal(err)
	}
	raw.Close()

	d, err := Open(p)
	if err != nil {
		t.Fatalf("v10 마이그레이션: %v", err)
	}
	defer d.Close()
	var v int
	d.sql.QueryRow(`SELECT MAX(version) FROM schema_version`).Scan(&v)
	if v != 10 {
		t.Fatalf("버전 = %d", v)
	}
	var class string
	if err := d.sql.QueryRow(`SELECT class FROM attachments WHERE id='A1'`).Scan(&class); err != nil || class != "normal" {
		t.Errorf("기존 첨부 class = %q %v", class, err)
	}
	var n int
	d.sql.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name IN ('uploads','upload_chunks','uploads_person','uploads_expiry')`).Scan(&n)
	if n != 4 {
		t.Errorf("업로드 표·인덱스 = %d", n)
	}
	if _, err := d.sql.Exec(`INSERT INTO attachments(id, person, session_id, session_name, name, size, sha256, type, kind, class, created, expires_at)
		VALUES('A2','frank',1,'s','b.bin',3,'x','application/octet-stream','binary','bogus',1,2)`); err == nil {
		t.Error("class CHECK 가 없다")
	}
	// 되돌림 SQL(docs/SERVER.md): 옛 코드의 명시적 컬럼 목록 INSERT 는 class 컬럼이 남아도 돈다.
	for _, q := range []string{`DROP TABLE upload_chunks`, `DROP TABLE uploads`, `DELETE FROM schema_version WHERE version=10`} {
		if _, err := d.sql.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if _, err := d.sql.Exec(`INSERT INTO attachments(id, person, session_id, session_name, name, size, sha256, type, kind, message_id, created, expires_at, purged_at)
		VALUES('A3','frank',1,'s','c.txt',3,'x','text/plain','text','',1,2,0)`); err != nil {
		t.Fatalf("v9 INSERT 실패: %v", err)
	}
}

func TestLargeUploadStore(t *testing.T) {
	d, _ := openTemp(t)
	err := d.Update(func(tx *Tx) error {
		tx.AddPerson("frank")
		tx.AddPerson("grace")
		fs, _, _ := tx.RegisterSession(RegisterInput{Person: "frank", ClaudeSessionID: "f", Host: "h", Project: "p"})
		now := tx.Now()
		mk := func(id, person string, size int64) Upload {
			return Upload{ID: id, Person: person, SessionID: fs.ID, SessionName: fs.Name, Name: id + ".bin", Size: size, SHA256: "x", ChunkSize: 10, Created: now, ExpiresAt: now.Add(UploadTTL)}
		}
		if err := tx.InsertUpload(mk("U1", "frank", 100), 250, 400, 2); err != nil {
			return err
		}
		if err := tx.InsertUpload(mk("U2", "frank", 100), 250, 400, 2); err != nil {
			return err
		}
		if err := tx.InsertUpload(mk("U3", "frank", 10), 250, 400, 2); err != ErrTooManyUploads {
			t.Errorf("열린 업로드 상한 = %v", err)
		}
		// 예약 중인 업로드도 사람 한도에 센다.
		if _, ok, _ := tx.UploadByID("U1"); !ok {
			t.Error("U1 없음")
		}
		if ok, err := tx.DeleteUpload("U2", "grace"); err != nil || ok {
			t.Errorf("남의 업로드를 지웠다 = %v %v", ok, err)
		}
		if ok, _ := tx.DeleteUpload("U2", "frank"); !ok {
			t.Error("U2 삭제 실패")
		}
		if err := tx.InsertUpload(mk("U3", "frank", 151), 250, 400, 2); err != ErrAttachmentQuota {
			t.Errorf("사람 한도(예약 포함) = %v", err)
		}
		if err := tx.InsertUpload(mk("U4", "grace", 301), 1000, 400, 2); err != ErrAttachmentQuota {
			t.Errorf("서버 한도 = %v", err)
		}
		// 일반 첨부 풀과 섞이지 않는다.
		if err := tx.InsertAttachment(Attachment{ID: "N1", Person: "frank", SessionID: fs.ID, SessionName: fs.Name, Name: "n", Size: 999, SHA256: "x", Type: "text/plain", Kind: "text", Created: now, ExpiresAt: now.Add(time.Hour)}, 0, 0); err != nil {
			return err
		}
		if pb, tb, _ := tx.LargeUsage("frank"); pb != 100 || tb != 100 {
			t.Errorf("LargeUsage = %d %d", pb, tb)
		}
		if pb, _, _ := tx.AttachmentUsage("frank"); pb != 999 {
			t.Errorf("AttachmentUsage = %d", pb)
		}
		// 조각 기록은 같은 번호를 덮어쓰고 만료를 늘린다.
		if n, err := tx.PutUploadChunk("U1", 0, 10, "a", now.Add(48*time.Hour)); err != nil || n != 1 {
			t.Errorf("조각 = %d %v", n, err)
		}
		if n, _ := tx.PutUploadChunk("U1", 0, 10, "b", now.Add(48*time.Hour)); n != 1 {
			t.Errorf("재기록 = %d", n)
		}
		if ch, _ := tx.UploadChunks("U1"); len(ch) != 1 || ch[0] != "b" {
			t.Errorf("조각 목록 = %v", ch)
		}
		if _, err := tx.PutUploadChunk("none", 0, 10, "a", now); err != ErrUploadGone {
			t.Errorf("없는 업로드 = %v", err)
		}
		// 완료: 행이 class=large 첨부로 옮겨 가고 사용량은 그대로다.
		a := Attachment{ID: "U1", Person: "frank", SessionID: fs.ID, SessionName: fs.Name, Name: "U1.bin", Size: 100, SHA256: "x", Type: "application/octet-stream", Kind: "binary", Created: now, ExpiresAt: now.Add(LargeUnlinkedTTL)}
		if err := tx.FinishUpload("U1", "grace", a); err != ErrUploadGone {
			t.Errorf("남의 업로드 완료 = %v", err)
		}
		if err := tx.FinishUpload("U1", "frank", a); err != nil {
			return err
		}
		if got, ok, _ := tx.AttachmentByID("U1"); !ok || got.Class != ClassLarge {
			t.Errorf("완료 첨부 = %+v", got)
		}
		if pb, _, _ := tx.LargeUsage("frank"); pb != 100 {
			t.Errorf("완료 뒤 LargeUsage = %d", pb)
		}
		if ch, _ := tx.UploadChunks("U1"); len(ch) != 0 {
			t.Error("조각 기록이 남았다")
		}
		// 메시지에 달면 대용량은 대용량 보존 기한을 받는다.
		m := roomMsg(tx, 0, fs, []string{fs.Name}, "x")
		if err := tx.LinkAttachments([]string{"U1"}, m.ID, "frank", fs.ID, now.Add(30*24*time.Hour), now.Add(7*24*time.Hour), now); err != nil {
			return err
		}
		if got, _, _ := tx.AttachmentByID("U1"); !got.ExpiresAt.Equal(now.Add(7 * 24 * time.Hour).UTC()) {
			t.Errorf("대용량 보존 = %v", got.ExpiresAt)
		}
		if ok, _ := tx.DeleteUnlinkedLarge("U1", "frank"); ok {
			t.Error("연결된 대용량을 지웠다")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestSweepUploads(t *testing.T) {
	d, _ := openTemp(t)
	cur := time.Now()
	d.Clock = func() time.Time { return cur }
	d.Update(func(tx *Tx) error {
		tx.AddPerson("frank")
		fs, _, _ := tx.RegisterSession(RegisterInput{Person: "frank", ClaudeSessionID: "f", Host: "h", Project: "p"})
		for _, id := range []string{"U1", "U2"} {
			if err := tx.InsertUpload(Upload{ID: id, Person: "frank", SessionID: fs.ID, SessionName: fs.Name, Name: id, Size: 10, SHA256: "x", ChunkSize: 10, Created: tx.Now(), ExpiresAt: tx.Now().Add(UploadTTL)}, 0, 0, 0); err != nil {
				t.Fatal(err)
			}
		}
		tx.PutUploadChunk("U2", 0, 10, "a", tx.Now().Add(3*UploadTTL))
		return nil
	})
	cur = cur.Add(UploadTTL + time.Minute)
	d.Update(func(tx *Tx) error {
		ids, err := tx.SweepUploads()
		if err != nil || len(ids) != 1 || ids[0] != "U1" {
			t.Errorf("스윕 = %v %v", ids, err)
		}
		if live, _ := tx.LiveUploadIDs(); len(live) != 1 || !live["U2"] {
			t.Errorf("남은 업로드 = %v", live)
		}
		return nil
	})
}
