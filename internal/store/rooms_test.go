package store

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

// v7 DB(방이 없던 스키마)에 사람·메시지·세션이 있는 상태에서 v8 로 올려도 기존 데이터는 그대로이고 새 열의 기본값이 맞다.
func TestMigrateV7ToV8Rooms(t *testing.T) {
	p := filepath.Join(t.TempDir(), "mail.db")
	raw, err := sql.Open("sqlite", p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`CREATE TABLE schema_version(version INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	for v := 0; v < 7; v++ {
		if _, err := raw.Exec(migrations[v]); err != nil {
			t.Fatalf("v%d: %v", v+1, err)
		}
		raw.Exec(`INSERT INTO schema_version(version) VALUES(?)`, v+1)
	}
	for _, q := range []string{
		`INSERT INTO persons(id, created) VALUES('frank', 1), ('grace', 1)`,
		`INSERT INTO sessions(name, person, host, project, n, claude_session_id, key_hash, state, created, last_seen)
			VALUES('grace.ws01.web#1','grace','ws01','web',1,'c','k','active',1,1)`,
		`INSERT INTO messages(id, thread_id, from_person, from_session, kind, subject, body, ttl_seconds, expires_at, origin, created_at)
			VALUES('M1','M1','frank','frank.h.p#1','info','s','b',60,4102444800000000000,'human',1)`,
		`INSERT INTO recipients(message_id, session_name, person) VALUES('M1','grace.ws01.web#1','grace')`,
	} {
		if _, err := raw.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	raw.Close()

	d, err := Open(p)
	if err != nil {
		t.Fatalf("v8 마이그레이션: %v", err)
	}
	defer d.Close()
	var v int
	d.sql.QueryRow(`SELECT MAX(version) FROM schema_version`).Scan(&v)
	if v != 11 || SchemaVersion() != 11 {
		t.Fatalf("버전 = %d / %d", v, SchemaVersion())
	}
	var room, wake int
	var feat string
	if err := d.sql.QueryRow(`SELECT room_id FROM messages WHERE id='M1'`).Scan(&room); err != nil || room != 0 {
		t.Fatalf("messages.room_id = %d %v", room, err)
	}
	if err := d.sql.QueryRow(`SELECT wake FROM recipients WHERE message_id='M1'`).Scan(&wake); err != nil || wake != 1 {
		t.Fatalf("recipients.wake = %d %v", wake, err)
	}
	if err := d.sql.QueryRow(`SELECT features FROM sessions WHERE name='grace.ws01.web#1'`).Scan(&feat); err != nil || feat != "" {
		t.Fatalf("sessions.features = %q %v", feat, err)
	}
	for _, name := range []string{"rooms", "room_members", "messages_room", "room_members_person"} {
		var n int
		d.sql.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name=?`, name).Scan(&n)
		if n != 1 {
			t.Errorf("%s 없음", name)
		}
	}
	// 기존 메시지는 방 글이 아니라 옛 규칙대로 PendingWake 에 잡힌다.
	err = d.View(func(tx *Tx) error {
		n, _, err := tx.PendingWake("grace.ws01.web#1", 0)
		if err != nil || n != 1 {
			t.Fatalf("PendingWake = %d %v", n, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// 방 글을 하나 만들어 두고 docs/SERVER.md 의 되돌림 절차를 그대로 돌린다.
	err = d.Update(func(tx *Tx) error {
		fs, _, err := tx.RegisterSession(RegisterInput{Person: "frank", ClaudeSessionID: "f", Host: "h", Project: "p"})
		if err != nil {
			return err
		}
		room, err := tx.CreateRoom("web", "", RoomPublic, "frank")
		if err != nil {
			return err
		}
		roomMsg(tx, room.ID, fs, nil, "비밀 제목")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.sql.Exec(`UPDATE messages SET subject='', body='' WHERE room_id<>0`); err != nil {
		t.Fatal(err)
	}
	var leaked int
	d.sql.QueryRow(`SELECT COUNT(*) FROM messages WHERE room_id<>0 AND (subject<>'' OR body<>'')`).Scan(&leaked)
	if leaked != 0 {
		t.Fatalf("본문이 남았다: %d", leaked)
	}
	if _, err := d.sql.Exec(`DELETE FROM schema_version WHERE version IN (8,9,10,11)`); err != nil {
		t.Fatal(err)
	}
	d.sql.QueryRow(`SELECT MAX(version) FROM schema_version`).Scan(&v)
	if v != 7 {
		t.Fatalf("되돌린 버전 = %d", v)
	}
	// 옛(v7) 코드의 INSERT 문(새 열을 모르는 열 목록)이 새 열의 기본값으로 그대로 들어간다.
	for _, q := range []string{
		`INSERT INTO sessions(name, person, host, project, n, claude_session_id, key_hash, state, created, last_seen)
			VALUES('frank.h.p#9','frank','h','p',9,'c9','k9','active',1,1)`,
		`INSERT INTO messages(id, thread_id, from_person, from_session, kind, subject, body, ttl_seconds, expires_at, origin, created_at)
			VALUES('M2','M2','frank','frank.h.p#9','info','s','b',60,4102444800000000000,'human',1)`,
		`INSERT INTO recipients(message_id, session_name, person) VALUES('M2','grace.ws01.web#1','grace')`,
	} {
		if _, err := d.sql.Exec(q); err != nil {
			t.Fatalf("v7 INSERT 실패: %v\n%s", err, q)
		}
	}
}

func roomMsg(tx *Tx, room int64, from Session, to []string, subject string) Message {
	m, err := tx.InsertMessage(Message{ID: NewULID(tx.Now()), ThreadID: NewULID(tx.Now()), FromPerson: from.Person, FromSession: from.Name,
		FromSID: from.ID, To: to, Kind: "info", Subject: subject, Text: "본문 " + subject, TTLSeconds: 60,
		ExpiresAt: tx.Now().Add(time.Hour), Origin: "human", CreatedAt: tx.Now(), RoomID: room})
	if err != nil {
		panic(err)
	}
	return m
}

// 나가기·퇴사 처리는 그 사람의 미배달 방 행만 반송 없이 DLQ(left_room)로 옮기고, 접근 판정은 현재 참여 여부를 따른다.
func TestRoomLeaveDLQAndAccess(t *testing.T) {
	d, _ := openTemp(t)
	err := d.Update(func(tx *Tx) error {
		for _, p := range []string{"frank", "grace", "carol"} {
			if err := tx.AddPerson(p); err != nil {
				return err
			}
		}
		fs, _, err := tx.RegisterSession(RegisterInput{Person: "frank", ClaudeSessionID: "f", Host: "h", Project: "p"})
		if err != nil {
			return err
		}
		gs, _, err := tx.RegisterSession(RegisterInput{Person: "grace", ClaudeSessionID: "g", Host: "h2", Project: "p"})
		if err != nil {
			return err
		}
		room, err := tx.CreateRoom("web", "t", RoomPublic, "frank")
		if err != nil {
			return err
		}
		if err := tx.AddRoomMember(room.ID, "grace", RoleMember); err != nil {
			return err
		}
		m := roomMsg(tx, room.ID, fs, []string{gs.Name}, "언급") // 언급 수신 행(미배달)
		if ok := tx.CanRead(m, gs.Name); !ok {
			t.Error("참여자의 세션이 못 읽는다")
		}
		if ok, _ := tx.PersonIsParty(m.ID, "grace"); !ok {
			t.Error("참여자가 당사자가 아니다")
		}
		if ok, _ := tx.PersonIsParty(m.ID, "carol"); ok {
			t.Error("비참여자가 당사자다")
		}
		// 팀 봉투에는 방 글이 없다. 참여자의 받은 봉투에는 언급 행이 본문과 함께 있다.
		team, _ := tx.TeamEnvelopes("grace", 0, 10, "", "")
		if len(team) != 0 {
			t.Errorf("팀 봉투에 방 글: %v", team)
		}
		in, _ := tx.MyEnvelopes("grace", false, 0, 10)
		if len(in) != 1 || in[0].RoomSlug != "web" || !in[0].Party {
			t.Errorf("참여자 받은 봉투 = %+v", in)
		}
		removed, n, err := tx.RemoveRoomMember(room.ID, "grace")
		if err != nil || !removed || n != 1 {
			t.Fatalf("RemoveRoomMember = %v %d %v", removed, n, err)
		}
		recs, _ := tx.Recipients(m.ID)
		if len(recs) != 1 || recs[0].DLQReason != "left_room" {
			t.Errorf("수신 행 = %+v", recs)
		}
		var dlq int
		tx.tx.QueryRow(`SELECT COUNT(*) FROM dlq WHERE message_id=? AND reason='left_room'`, m.ID).Scan(&dlq)
		if dlq != 1 {
			t.Errorf("dlq 행 = %d", dlq)
		}
		// 반송 system 메시지 없음.
		if notes, _ := tx.Inbox(fs.Name, 10); len(notes) != 0 {
			t.Errorf("반송 알림: %v", notes)
		}
		// 나간 뒤에는 읽지 못한다(수신 행이 남아 있어도).
		if tx.CanRead(m, gs.Name) {
			t.Error("나간 사람의 세션이 읽는다")
		}
		if ok, _ := tx.PersonIsParty(m.ID, "grace"); ok {
			t.Error("나간 사람이 당사자다")
		}
		if es, _ := tx.MyEnvelopes("grace", false, 0, 10); len(es) != 0 {
			t.Errorf("나간 사람의 받은 봉투 = %v", es)
		}
		// 공개 방이므로 나간 뒤에도 읽을 수는 있지만 당사자는 아니다(Party=false).
		if es, _ := tx.ThreadEnvelopes(m.ThreadID, "grace"); len(es) != 1 || es[0].Party || es[0].Text == "" {
			t.Errorf("나간 사람의 공개 방 스레드 = %v", es)
		}
		if ok, _ := tx.PersonParticipates(m.ThreadID, "grace"); ok {
			t.Error("나간 사람이 스레드 참여자다")
		}
		if ok, _ := tx.IsParticipant(m.ThreadID, gs.Name); ok {
			t.Error("나간 사람의 세션이 스레드 참여자다")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// 방 행은 만료·축출돼도 발신자에게 반송 알림을 보내지 않는다(감사만).
func TestRoomRowExpiryNoNotice(t *testing.T) {
	d, _ := openTemp(t)
	err := d.Update(func(tx *Tx) error {
		tx.AddPerson("frank")
		tx.AddPerson("grace")
		fs, _, _ := tx.RegisterSession(RegisterInput{Person: "frank", ClaudeSessionID: "f", Host: "h", Project: "p"})
		gs, _, _ := tx.RegisterSession(RegisterInput{Person: "grace", ClaudeSessionID: "g", Host: "h2", Project: "p"})
		room, err := tx.CreateRoom("web", "", RoomPublic, "frank")
		if err != nil {
			return err
		}
		tx.AddRoomMember(room.ID, "grace", RoleMember)
		m := roomMsg(tx, room.ID, fs, []string{gs.Name}, "x")
		tx.tx.Exec(`UPDATE messages SET expires_at=1 WHERE id=?`, m.ID)
		if n, err := tx.ExpireSweep(); err != nil || n != 1 {
			t.Fatalf("ExpireSweep = %d %v", n, err)
		}
		roomMsg(tx, room.ID, fs, []string{gs.Name}, "y")
		if n, err := tx.DeadLetterFor(gs.Name, "evicted", "정리돼", "축출"); err != nil || n != 1 {
			t.Fatalf("DeadLetterFor = %d %v", n, err)
		}
		if notes, _ := tx.Inbox(fs.Name, 10); len(notes) != 0 {
			t.Errorf("방 행 반송 알림이 갔다: %v", notes)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestRoomLimitsAndNames(t *testing.T) {
	d, _ := openTemp(t)
	err := d.Update(func(tx *Tx) error {
		tx.AddPerson("owner")
		for i := 0; i < 70; i++ {
			if err := tx.AddPerson(fmt.Sprintf("user%02d", i)); err != nil {
				return err
			}
		}
		room, err := tx.CreateRoom("big", "", RoomPublic, "owner")
		if err != nil {
			return err
		}
		ps, _ := tx.Persons()
		added := 1
		var lastErr error
		for _, p := range ps {
			if p == "owner" {
				continue
			}
			if lastErr = tx.AddRoomMember(room.ID, p, RoleMember); lastErr != nil {
				break
			}
			added++
		}
		if added != MaxRoomMembers || lastErr != ErrRoomFull {
			t.Errorf("참여자 상한: added=%d err=%v", added, lastErr)
		}
		for _, bad := range []string{"", "a", "a-", "a--b", "-ab", "Ab", "all", "owner"} {
			if _, err := tx.CreateRoom(bad, "", RoomPublic, "owner"); err != ErrRoomName {
				t.Errorf("%q: %v", bad, err)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// 받은 봉투의 방 참여 필터는 SQL 안에서 걸러야 한다: 나간 방의 언급 행이 limit 안에 섞여 쪽이 짧아지면 안 된다.
func TestMyEnvelopesRoomFilterBeforeLimit(t *testing.T) {
	d, _ := openTemp(t)
	err := d.Update(func(tx *Tx) error {
		tx.AddPerson("frank")
		tx.AddPerson("grace")
		fs, _, _ := tx.RegisterSession(RegisterInput{Person: "frank", ClaudeSessionID: "f", Host: "h", Project: "p"})
		gs, _, _ := tx.RegisterSession(RegisterInput{Person: "grace", ClaudeSessionID: "g", Host: "h2", Project: "p"})
		room, err := tx.CreateRoom("web", "", RoomPublic, "frank")
		if err != nil {
			return err
		}
		tx.AddRoomMember(room.ID, "grace", RoleMember)
		roomMsg(tx, 0, fs, []string{gs.Name}, "dm1")
		for i := 0; i < 3; i++ {
			roomMsg(tx, room.ID, fs, []string{gs.Name}, "room")
		}
		roomMsg(tx, 0, fs, []string{gs.Name}, "dm2")
		roomMsg(tx, 0, fs, []string{gs.Name}, "dm3")
		if _, _, err := tx.RemoveRoomMember(room.ID, "grace"); err != nil {
			return err
		}
		es, err := tx.MyEnvelopes("grace", false, 0, 3)
		if err != nil {
			return err
		}
		if len(es) != 3 || es[0].Subject != "dm3" || es[2].Subject != "dm1" {
			t.Errorf("봉투 = %d건 %+v", len(es), es)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// 방 언급 수신 행이 만료돼 DLQ 로 가는 변화도 변경 커서에 잡힌다(창이 DM 으로 좁아도).
func TestChangeCursorSeesRoomRowExpiry(t *testing.T) {
	d, _ := openTemp(t)
	err := d.Update(func(tx *Tx) error {
		tx.AddPerson("frank")
		tx.AddPerson("grace")
		fs, _, _ := tx.RegisterSession(RegisterInput{Person: "frank", ClaudeSessionID: "f", Host: "h", Project: "p"})
		gs, _, _ := tx.RegisterSession(RegisterInput{Person: "grace", ClaudeSessionID: "g", Host: "h2", Project: "p"})
		room, err := tx.CreateRoom("web", "", RoomPublic, "frank")
		if err != nil {
			return err
		}
		tx.AddRoomMember(room.ID, "grace", RoleMember)
		m := roomMsg(tx, room.ID, fs, []string{gs.Name}, "x")
		before, err := tx.ChangeCursor("grace")
		if err != nil {
			return err
		}
		tx.tx.Exec(`UPDATE messages SET expires_at=1 WHERE id=?`, m.ID)
		if n, err := tx.ExpireSweep(); err != nil || n != 1 {
			t.Fatalf("ExpireSweep = %d %v", n, err)
		}
		after, err := tx.ChangeCursor("grace")
		if err != nil {
			return err
		}
		if before == after {
			t.Error("방 행 만료가 변경 커서에 안 잡힌다")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
