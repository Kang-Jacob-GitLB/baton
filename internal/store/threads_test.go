package store

import (
	"fmt"
	"os"
	"testing"
	"time"
)

// seedThreadData 는 사람 20명이 주고받은 합성 메시지 n 건을 raw SQL 로 넣는다(스레드 하나에 평균 10건).
func seedThreadData(t *testing.T, d *DB, n int) {
	t.Helper()
	tx, err := d.sql.Begin()
	if err != nil {
		t.Fatal(err)
	}
	msg, _ := tx.Prepare(`INSERT INTO messages(id, thread_id, from_person, from_session, from_sid, kind, subject, body, ttl_seconds, expires_at, origin, created_at)
		VALUES(?,?,?,?,1,'info','s','본문 첫 줄',60,4102444800000000000,'human',?)`)
	rec, _ := tx.Prepare(`INSERT INTO recipients(message_id, session_name, person) VALUES(?,?,?)`)
	threads := n / 10
	for i := 0; i < n; i++ {
		tid := fmt.Sprintf("T%07d", i%threads)
		from, to := fmt.Sprintf("p%d", i%20), fmt.Sprintf("p%d", (i+1+i/threads)%20)
		id := fmt.Sprintf("M%08d", i)
		if _, err := msg.Exec(id, tid, from, from+".h.p#1", int64(i+1)); err != nil {
			t.Fatal(err)
		}
		if _, err := rec.Exec(id, to+".h.p#1", to); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

// 목록 한 쪽의 비용이 messages 전체 크기에 비례하지 않아야 한다(합성 30만 건은 BATON_PERF=1 로 잰다).
func TestThreadSummariesCost(t *testing.T) {
	n := 20000
	if os.Getenv("BATON_PERF") != "" {
		n = 300000
	}
	d, _ := openTemp(t)
	seedThreadData(t, d, n)
	for _, who := range []string{"p3", "nobody"} {
		for _, mine := range []bool{false, true} {
			var p1, p2 time.Duration
			var next int64
			err := d.View(func(tx *Tx) error {
				s := time.Now()
				out, err := tx.ThreadSummaries(who, mine, "all", "", "", 0, 51)
				p1 = time.Since(s)
				if err != nil || (who == "p3" && len(out) != 51) {
					t.Fatalf("1쪽 = %d %v", len(out), err)
				}
				if len(out) > 49 {
					next = out[49].Last.Seq
				}
				s = time.Now()
				out, err = tx.ThreadSummaries(who, mine, "all", "", "", next, 51)
				p2 = time.Since(s)
				if err != nil || (who == "p3" && (len(out) == 0 || out[0].Last.Seq >= next)) {
					t.Fatalf("2쪽 = %d %v", len(out), err)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("who=%s n=%d mine=%v 1쪽 %v, 2쪽 %v", who, n, mine, p1, p2)
			if os.Getenv("BATON_PERF") != "" && (p1 > 60*time.Millisecond || p2 > 60*time.Millisecond) {
				t.Errorf("mine=%v 목록이 느리다: %v / %v", mine, p1, p2)
			}
		}
	}
}

// 스레드 참여자여도 마지막 글이 남끼리 주고받은 것이면 team 목록에서 본문(preview 원료)은 공개다(본문 전원 공개). mine 은 당사자 글만 센다.
func TestThreadSummaryLastNotPartyPublic(t *testing.T) {
	d, _ := openTemp(t)
	err := d.Update(func(tx *Tx) error {
		for _, p := range []string{"frank", "grace", "carol"} {
			tx.AddPerson(p)
		}
		fs, _, _ := tx.RegisterSession(RegisterInput{Person: "frank", ClaudeSessionID: "f", Host: "h", Project: "p"})
		gs, _, _ := tx.RegisterSession(RegisterInput{Person: "grace", ClaudeSessionID: "g", Host: "h", Project: "p"})
		cs, _, _ := tx.RegisterSession(RegisterInput{Person: "carol", ClaudeSessionID: "c", Host: "h", Project: "p"})
		m1 := roomMsg(tx, 0, fs, []string{gs.Name}, "첫 글")
		// 같은 스레드에서 grace 가 carol 에게 보낸 글(frank 는 당사자가 아니다).
		if _, err := tx.InsertMessage(Message{ID: "M2", ThreadID: m1.ThreadID, FromPerson: "grace", FromSession: gs.Name, FromSID: gs.ID, Kind: "info",
			Subject: "s", Text: "남끼리 본문", To: []string{cs.Name}, TTLSeconds: 60, ExpiresAt: tx.Now().Add(time.Hour), Origin: "human", CreatedAt: tx.Now()}); err != nil {
			return err
		}
		out, err := tx.ThreadSummaries("frank", true, "all", "", "", 0, 10)
		if err != nil {
			return err
		}
		if len(out) != 1 || out[0].Count != 1 {
			t.Fatalf("mine 은 내가 당사자인 글만 센다: %+v", out)
		}
		out, err = tx.ThreadSummaries("frank", false, "", "", "", 0, 10)
		if err != nil {
			return err
		}
		if len(out) != 1 || out[0].Count != 2 || out[0].Last.ID != "M2" || out[0].Last.Text != "남끼리 본문" {
			t.Fatalf("team 마지막 글 = %+v", out[0])
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// 스레드 읽음은 단건 읽음과 같은 범위다: 내가 받은 모든 행(Claude 세션 행 포함)에 read_at 을 찍고, 내가 보낸 글은 건드리지 않는다.
func TestMarkThreadReadAllRecipientRows(t *testing.T) {
	d, _ := openTemp(t)
	err := d.Update(func(tx *Tx) error {
		tx.AddPerson("frank")
		tx.AddPerson("grace")
		fs, _, _ := tx.RegisterSession(RegisterInput{Person: "frank", ClaudeSessionID: "f", Host: "h", Project: "p"})
		gs, _, _ := tx.RegisterSession(RegisterInput{Person: "grace", ClaudeSessionID: "g", Host: "h", Project: "p"})
		m := roomMsg(tx, 0, fs, []string{gs.Name, "grace.console"}, "둘 다")
		n, err := tx.MarkThreadReadByPerson(m.ThreadID, "grace", "console")
		if err != nil || n != 2 {
			t.Fatalf("읽음 행 수 = %d %v (세션 행과 console 행 2개)", n, err)
		}
		rs, _ := tx.Recipients(m.ID)
		for _, r := range rs {
			if r.ReadAt.IsZero() {
				t.Errorf("행 %s 가 읽음이 아니다", r.Session)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
