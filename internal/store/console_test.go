package store

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// v3 스키마까지만 적용한 DB 를 만들어 데이터를 넣은 뒤 Open 으로 최신(v5)까지 올린다.
func TestMigrateV3ToV4(t *testing.T) {
	p := filepath.Join(t.TempDir(), "mail.db")
	raw, err := sql.Open("sqlite", p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`CREATE TABLE schema_version(version INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	for v := 0; v < 3; v++ {
		if _, err := raw.Exec(migrations[v]); err != nil {
			t.Fatalf("v%d: %v", v+1, err)
		}
		raw.Exec(`INSERT INTO schema_version(version) VALUES(?)`, v+1)
	}
	for _, q := range []string{
		`INSERT INTO persons(id, created) VALUES('frank', 1), ('grace', 1)`,
		`INSERT INTO sessions(name, person, host, project, n, claude_session_id, key_hash, state, created, last_seen)
			VALUES('grace.ws01.web#1','grace','ws01','web',1,'c1','k1','active',1,1)`,
		`INSERT INTO messages(id, thread_id, from_person, from_session, from_sid, kind, subject, body, ttl_seconds, expires_at, origin, created_at)
			VALUES('M1','M1','frank','frank.mbp.api#1',1,'info','s','b',60,99,'human',1)`,
		`INSERT INTO recipients(message_id, session_name, delivered_at) VALUES('M1','grace.ws01.web#1',5)`,
	} {
		if _, err := raw.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	raw.Close()

	d, err := Open(p)
	if err != nil {
		t.Fatalf("v4 마이그레이션: %v", err)
	}
	defer d.Close()
	if SchemaVersion() != 10 {
		t.Fatalf("SchemaVersion = %d", SchemaVersion())
	}
	var person, via string
	var readAt, delivered int64
	err = d.sql.QueryRow(`SELECT person, read_at, read_via, delivered_at FROM recipients WHERE message_id='M1'`).Scan(&person, &readAt, &via, &delivered)
	if err != nil || person != "grace" || readAt != 0 || via != "" || delivered != 5 {
		t.Fatalf("backfill: %q %d %q %d %v", person, readAt, via, delivered, err)
	}
	var kind string
	if err := d.sql.QueryRow(`SELECT kind FROM sessions WHERE name='grace.ws01.web#1'`).Scan(&kind); err != nil || kind != "claude" {
		t.Fatalf("sessions.kind = %q %v", kind, err)
	}
	for _, tbl := range []string{"console_sessions", "invites"} {
		if _, err := d.sql.Exec(`SELECT 1 FROM ` + tbl); err != nil {
			t.Fatalf("%s 없음: %v", tbl, err)
		}
	}
	// 새 수신 행은 사람 id 를 채운다.
	err = d.Update(func(tx *Tx) error {
		_, err := tx.InsertMessage(Message{ID: "M2", ThreadID: "M2", FromPerson: "frank", FromSession: "frank.mbp.api#1", FromSID: 1,
			To: []string{"grace.ws01.web#1", "frank.console"}, Kind: "info", Subject: "s", Text: "b", TTLSeconds: 60,
			ExpiresAt: tx.Now().Add(time.Hour), Origin: "human", CreatedAt: tx.Now()})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	var n int
	d.sql.QueryRow(`SELECT COUNT(*) FROM recipients WHERE message_id='M2' AND person IN ('grace','frank')`).Scan(&n)
	if n != 2 {
		t.Fatalf("새 수신 행 person = %d", n)
	}
}

func TestInviteLifecycle(t *testing.T) {
	d, _ := openTemp(t)
	var code string
	mustUpdate := func(fn func(*Tx) error) {
		t.Helper()
		if err := d.Update(fn); err != nil {
			t.Fatal(err)
		}
	}
	mustUpdate(func(tx *Tx) error { return tx.AddPerson("grace") })
	mustUpdate(func(tx *Tx) (err error) { code, err = tx.CreateInvite("grace", "cli"); return })
	if !strings.HasPrefix(code, "bti_") || len(code) != 4+43 {
		t.Fatalf("코드 형식 %q", code)
	}
	// 평문이 저장되지 않고 hash == sha256(code).
	var hash string
	var cnt int
	d.sql.QueryRow(`SELECT hash FROM invites`).Scan(&hash)
	d.sql.QueryRow(`SELECT COUNT(*) FROM invites WHERE hash=?`, code).Scan(&cnt)
	if hash != HashToken(code) || cnt != 0 {
		t.Fatalf("해시 저장 아님: %q", hash)
	}
	// 재발행하면 이전 코드는 폐기된다.
	var code2 string
	mustUpdate(func(tx *Tx) (err error) { code2, err = tx.CreateInvite("grace", "cli"); return })
	var p, reason string
	var ok bool
	mustUpdate(func(tx *Tx) (err error) { p, reason, ok, err = tx.RedeemInvite(code, InviteJoin, "1.1.1.1"); return })
	if ok || reason != InviteRevoked {
		t.Fatalf("폐기된 코드: ok=%v reason=%q", ok, reason)
	}
	mustUpdate(func(tx *Tx) (err error) { p, reason, ok, err = tx.RedeemInvite(code2, InviteJoin, "1.1.1.1"); return })
	if !ok || p != "grace" {
		t.Fatalf("정상 사용: %v %q", ok, p)
	}
	mustUpdate(func(tx *Tx) (err error) { _, reason, ok, err = tx.RedeemInvite(code2, InviteJoin, "1.1.1.1"); return })
	if ok || reason != InviteUsed {
		t.Fatalf("재사용: ok=%v reason=%q", ok, reason)
	}
	mustUpdate(func(tx *Tx) (err error) {
		_, reason, ok, err = tx.RedeemInvite("bti_nope", InviteJoin, "1.1.1.1")
		return
	})
	if ok || reason != InviteUnknown {
		t.Fatalf("없는 코드: %q", reason)
	}
	// 만료
	var code3 string
	mustUpdate(func(tx *Tx) (err error) { code3, err = tx.CreateInvite("grace", "cli"); return })
	d.Clock = func() time.Time { return time.Now().UTC().Add(InviteTTL + time.Second) }
	mustUpdate(func(tx *Tx) (err error) { _, reason, ok, err = tx.RedeemInvite(code3, InviteJoin, "1.1.1.1"); return })
	if ok || reason != InviteExpired {
		t.Fatalf("만료: ok=%v reason=%q", ok, reason)
	}
	// 없는 사람
	if err := d.Update(func(tx *Tx) error { _, err := tx.CreateInvite("ghost", "cli"); return err }); err == nil {
		t.Fatal("없는 사람에게 초대가 만들어짐")
	}
}

func TestConsoleKindFilter(t *testing.T) {
	d, _ := openTemp(t)
	err := d.Update(func(tx *Tx) error {
		if err := tx.AddPerson("frank"); err != nil {
			return err
		}
		cs, err := tx.EnsureConsoleSession("frank")
		if err != nil || cs.Kind != KindConsole || cs.Name != "frank.console" {
			t.Fatalf("console session: %+v %v", cs, err)
		}
		again, err := tx.EnsureConsoleSession("frank")
		if err != nil || again.ID != cs.ID {
			t.Fatalf("재호출이 새 행을 만들었다: %+v %v", again, err)
		}
		live, err := tx.LiveSessions("frank", "", "")
		if err != nil || len(live) != 0 {
			t.Fatalf("LiveSessions 에 콘솔 세션이 섞였다: %v %v", live, err)
		}
		if n, err := tx.liveCount("frank"); err != nil || n != 0 {
			t.Fatalf("liveCount = %d %v", n, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// 오래 신호가 없어도 콘솔 세션은 sweep 이 건드리지 않는다.
	d.Clock = func() time.Time { return time.Now().UTC().Add(30 * 24 * time.Hour) }
	err = d.Update(func(tx *Tx) error {
		if _, _, err := tx.SweepSessions(); err != nil {
			return err
		}
		s, ok, err := tx.SessionByName("frank.console")
		if err != nil || !ok || s.State != StateActive {
			t.Fatalf("sweep 이 콘솔 세션을 바꿨다: %+v %v", s, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestReadAtExcludesWakeUnreadExpire(t *testing.T) {
	d, _ := openTemp(t)
	err := d.Update(func(tx *Tx) error {
		for i, id := range []string{"M1", "M2"} {
			if _, err := tx.InsertMessage(Message{ID: id, ThreadID: id, FromPerson: "frank", FromSession: "frank.mbp.api#1", FromSID: 1,
				To: []string{"grace.ws01.web#1"}, Kind: "info", Subject: "s", Text: "b", TTLSeconds: 60,
				ExpiresAt: tx.Now().Add(time.Hour), Origin: "human", CreatedAt: tx.Now().Add(time.Duration(i))}); err != nil {
				return err
			}
		}
		n, err := tx.MarkReadByPerson("M2", "grace", "console")
		if err != nil || n != 1 {
			t.Fatalf("mark = %d %v", n, err)
		}
		if n, _ := tx.MarkReadByPerson("M2", "grace", "console"); n != 0 {
			t.Fatalf("두 번째 읽음 기록 = %d", n)
		}
		cnt, _, err := tx.PendingWake("grace.ws01.web#1", 0)
		if err != nil || cnt != 1 {
			t.Fatalf("PendingWake = %d %v (M2 만 읽었으니 1)", cnt, err)
		}
		if u, _ := tx.UnreadCount("grace.ws01.web#1"); u != 1 {
			t.Fatalf("UnreadCount = %d", u)
		}
		// 세션 inbox 는 둘 다 돌려주고 읽힌 것에 read_via 가 붙는다.
		ms, err := tx.Inbox("grace.ws01.web#1", 10)
		if err != nil || len(ms) != 2 || ms[0].ReadVia != "" || ms[1].ReadVia != "console" {
			t.Fatalf("inbox = %+v %v", ms, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// C2: 사람 ack 는 `<사람>.console` 행에만 delivered_at 을 찍고 Claude 세션 행은 acked_at 만 찍는다. DLQ 행은 건드리지 않는다.
func TestAckByPersonDeliveredOnlyOnConsoleRow(t *testing.T) {
	d, _ := openTemp(t)
	err := d.Update(func(tx *Tx) error {
		if _, err := tx.InsertMessage(Message{ID: "M1", ThreadID: "M1", FromPerson: "frank", FromSession: "frank.mbp.api#1", FromSID: 1,
			To: []string{"grace.ws01.web#1", "grace.ws02.web#1", "grace.console"}, Kind: "info", Subject: "s", Text: "본문", TTLSeconds: 60,
			AckRequired: true, ExpiresAt: tx.Now().Add(time.Hour), Origin: "human", CreatedAt: tx.Now()}); err != nil {
			return err
		}
		if _, err := tx.tx.Exec(`UPDATE recipients SET dlq_reason='evicted' WHERE message_id='M1' AND session_name='grace.ws02.web#1'`); err != nil {
			return err
		}
		if _, _, updated, err := tx.AckByPerson("M1", "grace"); err != nil || !updated {
			t.Fatalf("ack = %v %v", updated, err)
		}
		rs, _ := tx.Recipients("M1")
		for _, r := range rs {
			switch r.Session {
			case "grace.ws01.web#1":
				if r.AckedAt.IsZero() || !r.DeliveredAt.IsZero() {
					t.Errorf("세션 행: acked=%v delivered=%v", r.AckedAt, r.DeliveredAt)
				}
			case "grace.console":
				if r.AckedAt.IsZero() || r.DeliveredAt.IsZero() {
					t.Errorf("콘솔 행: acked=%v delivered=%v", r.AckedAt, r.DeliveredAt)
				}
			default:
				if !r.AckedAt.IsZero() || !r.DeliveredAt.IsZero() {
					t.Errorf("DLQ 행이 ack 됨: %+v", r)
				}
			}
		}
		// 세션은 ack 된 메시지의 본문을 inbox 로 받는다.
		if ms, _ := tx.Inbox("grace.ws01.web#1", 10); len(ms) != 1 || ms[0].Text != "본문" {
			t.Errorf("inbox = %+v", ms)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// C3: 콘솔에서 이미 읽은 ack 불요 메시지는 DLQ 로 옮기되 반송 알림은 없다. 안 읽었거나 ack 가 필요한 메시지는 알린다.
func TestDeadLetterNoNoticeForConsoleReadNoAck(t *testing.T) {
	d, _ := openTemp(t)
	var sender Session
	err := d.Update(func(tx *Tx) (err error) {
		sender, _, err = tx.RegisterSession(RegisterInput{Person: "frank", ClaudeSessionID: "j", Host: "h", Project: "p"})
		return
	})
	if err != nil {
		t.Fatal(err)
	}
	err = d.Update(func(tx *Tx) error {
		to := []string{"grace.ws01.web#1"}
		read := newMsg(tx, sender, to, "읽음", "x")
		newMsg(tx, sender, to, "안읽음", "x")
		ackRead, err := tx.InsertMessage(Message{ID: NewULID(tx.Now()), ThreadID: NewULID(tx.Now()), FromPerson: "frank", FromSession: sender.Name,
			FromSID: sender.ID, To: to, Kind: "info", Subject: "ack읽음", Text: "x", AckRequired: true, TTLSeconds: 600,
			ExpiresAt: tx.Now().Add(time.Hour), Origin: "human", CreatedAt: tx.Now()})
		if err != nil {
			return err
		}
		for _, id := range []string{read.ID, ackRead.ID} {
			if n, err := tx.MarkReadByPerson(id, "grace", "console"); err != nil || n != 1 {
				t.Fatalf("read = %d %v", n, err)
			}
		}
		if n, err := tx.DeadLetterFor("grace.ws01.web#1", "evicted", "정리돼", "축출"); err != nil || n != 3 {
			t.Fatalf("DeadLetterFor = %d %v", n, err)
		}
		notes, _ := tx.Inbox(sender.Name, 10)
		var text string
		for _, m := range notes {
			text += m.Text + "\n"
		}
		if strings.Contains(text, "제목: 읽음)") {
			t.Errorf("읽은 ack 불요 메시지에 반송 알림: %s", text)
		}
		if !strings.Contains(text, "제목: 안읽음)") || !strings.Contains(text, "제목: ack읽음)") {
			t.Errorf("알림 누락: %s", text)
		}
		// 읽은 메시지 행도 DLQ 로 옮겨져 같은 이름의 새 세션이 이어받지 않고, 읽음 기록은 남는다.
		rs, _ := tx.Recipients(read.ID)
		if rs[0].DLQReason != "evicted" || rs[0].ReadAt.IsZero() {
			t.Errorf("행 = %+v", rs[0])
		}
		if ms, _ := tx.Inbox("grace.ws01.web#1", 10); len(ms) != 0 {
			t.Errorf("이름 재사용 세션이 이어받음: %d건", len(ms))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// 메시지 여러 통에 전달·읽음·확인이 찍혀도(나노초 타임스탬프) 커서 계산이 int64 오버플로로 실패하지 않는다.
// 창(200) 밖의 오래된 내 메시지의 확인도 커서를 바꾼다.
func TestChangeCursorNoOverflowAndOldMine(t *testing.T) {
	d, _ := openTemp(t)
	cursor := func() string {
		var c string
		if err := d.View(func(tx *Tx) error {
			var err error
			c, err = tx.ChangeCursor("frank")
			return err
		}); err != nil {
			t.Fatalf("ChangeCursor: %v", err)
		}
		return c
	}
	err := d.Update(func(tx *Tx) error {
		for i := 0; i < 8; i++ {
			id := string(rune('A'+i)) + "1"
			if _, err := tx.InsertMessage(Message{ID: id, ThreadID: id, FromPerson: "frank", FromSession: "frank.mbp.api#1", FromSID: 1,
				To: []string{"grace.ws01.web#1"}, Kind: "info", Subject: "s", Text: "b", TTLSeconds: 60,
				ExpiresAt: tx.Now().Add(time.Hour), Origin: "human", CreatedAt: tx.Now().Add(time.Duration(i))}); err != nil {
				return err
			}
		}
		_, err := tx.tx.Exec(`UPDATE recipients SET delivered_at=?, read_at=?, acked_at=?`, ts(tx.Now()), ts(tx.Now()), ts(tx.Now()))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	c0 := cursor()
	// 창 밖으로 밀어낸 뒤(다른 사람 메시지 210통) 가장 오래된 내 메시지의 확인 시각이 바뀐다.
	err = d.Update(func(tx *Tx) error {
		for i := 0; i < 210; i++ {
			id := "Z" + string(rune('a'+i%26)) + string(rune('a'+i/26))
			if _, err := tx.InsertMessage(Message{ID: id, ThreadID: id, FromPerson: "heidi", FromSession: "heidi.mbp.api#2", FromSID: 2,
				To: []string{"ivan.ws01.web#1"}, Kind: "info", Subject: "s", Text: "b", TTLSeconds: 60,
				ExpiresAt: tx.Now().Add(time.Hour), Origin: "human", CreatedAt: tx.Now().Add(time.Hour)}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	c1 := cursor()
	if c1 == c0 {
		t.Fatal("새 메시지에도 커서가 그대로")
	}
	if err := d.Update(func(tx *Tx) error {
		_, err := tx.tx.Exec(`UPDATE recipients SET acked_at=acked_at+1 WHERE message_id='A1'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if cursor() == c1 {
		t.Fatal("창 밖 내 메시지의 확인이 커서에 반영되지 않음")
	}
}

func cursorOf(t *testing.T, d *DB, person string) string {
	t.Helper()
	var c string
	if err := d.View(func(tx *Tx) error {
		var err error
		c, err = tx.ChangeCursor(person)
		return err
	}); err != nil {
		t.Fatalf("ChangeCursor: %v", err)
	}
	return c
}

func insertMany(t *testing.T, d *DB, n int, from, fromSess, kind, to string) {
	t.Helper()
	err := d.Update(func(tx *Tx) error {
		for i := 0; i < n; i++ {
			id := fmt.Sprintf("%s-%s-%d-%d", kind, from, i, time.Now().UnixNano())
			if _, err := tx.InsertMessage(Message{ID: id, ThreadID: id, FromPerson: from, FromSession: fromSess, FromSID: 2,
				To: []string{to}, Kind: kind, Subject: "s", Text: "b", TTLSeconds: 60,
				ExpiresAt: tx.Now().Add(time.Hour), Origin: "human", CreatedAt: tx.Now()}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func ackM0(t *testing.T, d *DB) {
	t.Helper()
	if err := d.Update(func(tx *Tx) error {
		_, err := tx.tx.Exec(`UPDATE recipients SET acked_at=? WHERE message_id='M0'`, ts(tx.Now()))
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func insertM0(t *testing.T, d *DB) {
	t.Helper()
	if err := d.Update(func(tx *Tx) error {
		_, err := tx.InsertMessage(Message{ID: "M0", ThreadID: "M0", FromPerson: "frank", FromSession: "frank.mbp.api#1", FromSID: 1,
			To: []string{"grace.ws01.web#1"}, Kind: "info", Subject: "s", Text: "b", TTLSeconds: 60,
			ExpiresAt: tx.Now().Add(time.Hour), Origin: "human", CreatedAt: tx.Now()})
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// system 메시지는 창 경계(최신 seq)를 밀어내지 않는다: 남의 system 메시지가 200통 넘게 쌓여도 최근 일반 메시지의 상태 변화가 창 안에서 보인다.
func TestChangeCursorWindowIgnoresSystemMail(t *testing.T) {
	d, _ := openTemp(t)
	insertM0(t, d)
	insertMany(t, d, changeWindow+10, "system", "system", "system", "ivan.ws01.web#1")
	c0 := cursorOf(t, d, "heidi") // M0 의 당사자가 아닌 사람
	ackM0(t, d)
	if cursorOf(t, d, "heidi") == c0 {
		t.Fatal("system 메시지가 창을 밀어내 일반 메시지의 확인이 보이지 않음")
	}
}

// 창 밖으로 밀려난 내가 받은 메시지의 확인도 내 커서를 바꾼다(수신 요약 경로). 당사자가 아닌 사람은 창 밖이라 못 본다.
func TestChangeCursorOldReceivedMail(t *testing.T) {
	d, _ := openTemp(t)
	insertM0(t, d)
	insertMany(t, d, changeWindow+10, "heidi", "heidi.mbp.api#2", "info", "ivan.ws01.web#1")
	g0, h0 := cursorOf(t, d, "grace"), cursorOf(t, d, "judy")
	ackM0(t, d)
	if cursorOf(t, d, "grace") == g0 {
		t.Fatal("창 밖 받은 메시지의 확인이 수신자 커서에 반영되지 않음")
	}
	if cursorOf(t, d, "judy") != h0 {
		t.Fatal("당사자가 아닌 사람의 커서가 창 밖 변화로 바뀜")
	}
}

// 보조 인덱스는 스키마 버전을 올리지 않고 v6 옛 DB 를 열 때도 만들어진다.
func TestAuxIndexesCreatedOnV6(t *testing.T) {
	p := filepath.Join(t.TempDir(), "mail.db")
	raw, err := sql.Open("sqlite", p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`CREATE TABLE schema_version(version INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	for v := 0; v < len(migrations); v++ {
		if _, err := raw.Exec(migrations[v]); err != nil {
			t.Fatalf("v%d: %v", v+1, err)
		}
		raw.Exec(`INSERT INTO schema_version(version) VALUES(?)`, v+1)
	}
	raw.Close()
	d, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	for _, ix := range []string{"messages_created", "recipients_person_delivered", "recipients_person_read", "recipients_person_acked"} {
		var n int
		d.sql.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name=?`, ix).Scan(&n)
		if n != 1 {
			t.Errorf("인덱스 %s 없음", ix)
		}
	}
	var v int
	d.sql.QueryRow(`SELECT MAX(version) FROM schema_version`).Scan(&v)
	if v != SchemaVersion() {
		t.Fatalf("버전 = %d", v)
	}
}
