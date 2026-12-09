package store

import (
	"testing"
	"time"
)

// publicFixture 는 본문 공개 범위 시험용 데이터다. frank→grace DM(첨부 있음), carol 은 비당사자,
// 공개 방 pub(frank 만 참여)·비공개 방 priv(frank 만 참여)의 글, grace 앞 room_id=0 system 글을 만든다.
type publicFixture struct {
	dm, pubMsg, privMsg, sys, sysThread Message
	fs, gs, cs                          Session
	pubRoom, privRoom                   Room
}

func newPublicFixture(t *testing.T, tx *Tx) publicFixture {
	t.Helper()
	var f publicFixture
	for _, p := range []string{"frank", "grace", "carol"} {
		if err := tx.AddPerson(p); err != nil {
			t.Fatal(err)
		}
	}
	f.fs, _, _ = tx.RegisterSession(RegisterInput{Person: "frank", ClaudeSessionID: "f", Host: "h", Project: "p"})
	f.gs, _, _ = tx.RegisterSession(RegisterInput{Person: "grace", ClaudeSessionID: "g", Host: "h", Project: "p"})
	f.cs, _, _ = tx.RegisterSession(RegisterInput{Person: "carol", ClaudeSessionID: "c", Host: "h", Project: "p"})
	f.dm = roomMsg(tx, 0, f.fs, []string{f.gs.Name}, "dm")
	if err := tx.InsertAttachment(Attachment{ID: "A1", Person: "frank", SessionID: f.fs.ID, SessionName: f.fs.Name, Name: "a.txt", Size: 3,
		Type: "text/plain", Kind: "text", MessageID: f.dm.ID, Created: tx.Now(), ExpiresAt: tx.Now().Add(time.Hour)}, 0, 0); err != nil {
		t.Fatal(err)
	}
	var err error
	if f.pubRoom, err = tx.CreateRoom("pub", "t", RoomPublic, "frank"); err != nil {
		t.Fatal(err)
	}
	if f.privRoom, err = tx.CreateRoom("priv", "t", RoomPrivate, "frank"); err != nil {
		t.Fatal(err)
	}
	f.pubMsg = roomMsg(tx, f.pubRoom.ID, f.fs, nil, "pub")
	f.privMsg = roomMsg(tx, f.privRoom.ID, f.fs, nil, "priv")
	if f.sys, err = tx.InsertSystem(NewULID(tx.Now()), f.gs.Name, "토큰 발급", "토큰 앞부분 1.2.3.4", 0); err != nil {
		t.Fatal(err)
	}
	return f
}

// S1: 비당사자도 봉투 조회에서 본문·첨부를 받고 Party=false 다. 남의 system 글은 없고, 방 글은 공개 방만 보인다.
func TestEnvelopeNonPartyGetsBody(t *testing.T) {
	d, _ := openTemp(t)
	err := d.Update(func(tx *Tx) error {
		f := newPublicFixture(t, tx)
		e, ok, err := tx.EnvelopeByID(f.dm.ID, "carol")
		if err != nil || !ok || e.Party || e.Text != "본문 dm" || len(e.Attachments) != 1 || e.Attachments[0].Name != "a.txt" {
			t.Errorf("비당사자 DM = %+v ok=%v %v", e, ok, err)
		}
		if e, ok, _ := tx.EnvelopeByID(f.dm.ID, "grace"); !ok || !e.Party || e.Text != "본문 dm" {
			t.Errorf("당사자 DM = %+v", e)
		}
		if _, ok, _ := tx.EnvelopeByID(f.sys.ID, "carol"); ok {
			t.Error("남의 system 글이 보인다")
		}
		if es, _ := tx.ThreadEnvelopes(f.sys.ThreadID, "carol"); len(es) != 0 {
			t.Errorf("남의 system 스레드 = %+v", es)
		}
		if e, ok, _ := tx.EnvelopeByID(f.sys.ID, "grace"); !ok || !e.Party || e.Text == "" {
			t.Errorf("수신자 system = %+v ok=%v", e, ok)
		}
		if e, ok, _ := tx.EnvelopeByID(f.pubMsg.ID, "carol"); !ok || e.Party || e.Text != "본문 pub" {
			t.Errorf("공개 방 비참여 = %+v ok=%v", e, ok)
		}
		if e, ok, _ := tx.EnvelopeByID(f.pubMsg.ID, "frank"); !ok || !e.Party {
			t.Errorf("공개 방 참여 = %+v ok=%v", e, ok)
		}
		if _, ok, _ := tx.EnvelopeByID(f.privMsg.ID, "carol"); ok {
			t.Error("비공개 방 글이 비참여자에게 보인다")
		}
		if es, _ := tx.ThreadEnvelopes(f.privMsg.ThreadID, "carol"); len(es) != 0 {
			t.Errorf("비공개 방 스레드 = %+v", es)
		}
		// 같은 스레드에 섞인 남의 system 글은 빠지고 일반 글은 남는다.
		mix, err := tx.InsertMessage(Message{ID: NewULID(tx.Now()), ThreadID: f.dm.ThreadID, FromPerson: "system", FromSession: "system",
			To: []string{f.gs.Name}, Kind: KindSystem, Subject: "s", Text: "ip 1.2.3.4", TTLSeconds: 60, ExpiresAt: tx.Now().Add(time.Hour), Origin: "system", CreatedAt: tx.Now()})
		if err != nil {
			t.Fatal(err)
		}
		es, _ := tx.ThreadEnvelopes(f.dm.ThreadID, "carol")
		if len(es) != 1 || es[0].ID != f.dm.ID || es[0].Party {
			t.Errorf("섞인 스레드 = %+v", es)
		}
		if es, _ := tx.ThreadEnvelopes(f.dm.ThreadID, "grace"); len(es) != 2 || es[1].ID != mix.ID {
			t.Errorf("수신자의 섞인 스레드 = %+v", es)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// S2: CanView·PersonCanView 매트릭스. 쓰기 판정용 CanRead 의 의미는 그대로다.
func TestCanViewMatrix(t *testing.T) {
	d, _ := openTemp(t)
	err := d.Update(func(tx *Tx) error {
		f := newPublicFixture(t, tx)
		cases := []struct {
			name   string
			m      Message
			sess   Session
			person string
			want   bool
		}{
			{"DM 수신자", f.dm, f.gs, "grace", true},
			{"DM 비당사자", f.dm, f.cs, "carol", true},
			{"system 수신자", f.sys, f.gs, "grace", true},
			{"system 비수신자", f.sys, f.cs, "carol", false},
			{"공개 방 참여", f.pubMsg, f.fs, "frank", true},
			{"공개 방 비참여", f.pubMsg, f.cs, "carol", true},
			{"비공개 방 참여", f.privMsg, f.fs, "frank", true},
			{"비공개 방 비참여", f.privMsg, f.cs, "carol", false},
		}
		for _, c := range cases {
			if got := tx.CanView(c.m, c.sess.Name); got != c.want {
				t.Errorf("CanView %s = %v", c.name, got)
			}
			if got, err := tx.PersonCanView(c.m.ID, c.person); err != nil || got != c.want {
				t.Errorf("PersonCanView %s = %v %v", c.name, got, err)
			}
		}
		if ok, err := tx.PersonCanView("없는id", "carol"); err != nil || ok {
			t.Errorf("없는 메시지 = %v %v", ok, err)
		}
		if tx.CanRead(f.dm, f.cs.Name) {
			t.Error("CanRead 가 비당사자에게 true 다(쓰기 판정이 바뀌었다)")
		}
		if ok, _ := tx.PersonIsParty(f.dm.ID, "carol"); ok {
			t.Error("PersonIsParty 가 비당사자에게 true 다")
		}
		// 나간 사람은 공개 방 글을 보되 비공개 방 글은 못 본다.
		if err := tx.AddRoomMember(f.privRoom.ID, "grace", RoleMember); err != nil {
			t.Fatal(err)
		}
		if !tx.CanView(f.privMsg, f.gs.Name) {
			t.Error("비공개 방 참여자가 못 본다")
		}
		if _, _, err := tx.RemoveRoomMember(f.privRoom.ID, "grace"); err != nil {
			t.Fatal(err)
		}
		if tx.CanView(f.privMsg, f.gs.Name) {
			t.Error("나간 사람이 비공개 방 글을 본다")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// S3: 스레드 목록의 마지막 글 본문은 당사자가 아니어도 채워진다.
func TestThreadSummaryLastTextForNonParty(t *testing.T) {
	d, _ := openTemp(t)
	err := d.Update(func(tx *Tx) error {
		f := newPublicFixture(t, tx)
		out, err := tx.ThreadSummaries("carol", false, "", "", "", 0, 10)
		if err != nil {
			return err
		}
		if len(out) != 1 || out[0].Last.ID != f.dm.ID || out[0].Last.Text != "본문 dm" {
			t.Errorf("team 마지막 글 = %+v", out)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
