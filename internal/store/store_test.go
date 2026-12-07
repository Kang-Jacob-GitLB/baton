package store

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func openTemp(t *testing.T) (*DB, string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "sub", "mail.db")
	d, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d, p
}

func TestOpenPragmasAndPerm(t *testing.T) {
	d, p := openTemp(t)
	st, err := os.Stat(p)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("DB 파일 권한 = %v, %v", st.Mode().Perm(), err)
	}
	var jm string
	var sync int
	d.sql.QueryRow(`PRAGMA journal_mode`).Scan(&jm)
	d.sql.QueryRow(`PRAGMA synchronous`).Scan(&sync)
	if jm != "wal" || sync != 2 {
		t.Fatalf("journal_mode=%s synchronous=%d (want wal, 2=FULL)", jm, sync)
	}
}

func TestMigrationIdempotent(t *testing.T) {
	d, p := openTemp(t)
	if err := d.Update(func(tx *Tx) error { return tx.AddPerson("frank") }); err != nil {
		t.Fatal(err)
	}
	d.Close()
	d2, err := Open(p) // 재오픈 시 마이그레이션이 다시 돌지 않고 데이터가 남는다
	if err != nil {
		t.Fatal(err)
	}
	defer d2.Close()
	var v int
	d2.sql.QueryRow(`SELECT MAX(version) FROM schema_version`).Scan(&v)
	if v != SchemaVersion() {
		t.Fatalf("version = %d", v)
	}
	var ok bool
	d2.Update(func(tx *Tx) (err error) { ok, err = tx.PersonExists("frank"); return })
	if !ok {
		t.Fatal("재오픈 후 데이터 유실")
	}
}

func TestPersonAndTokens(t *testing.T) {
	d, _ := openTemp(t)
	for _, bad := range []string{"A", "j", "1abc", "has-dash", "waytoolongpersonid1"} {
		if err := d.Update(func(tx *Tx) error { return tx.AddPerson(bad) }); err == nil {
			t.Fatalf("%q 허용됨", bad)
		}
	}
	if err := d.Update(func(tx *Tx) error { return tx.AddPerson("frank") }); err != nil {
		t.Fatal(err)
	}
	if err := d.Update(func(tx *Tx) error { return tx.AddPerson("frank") }); !errors.Is(err, ErrExists) {
		t.Fatalf("중복 = %v", err)
	}

	var t1, t2 string
	re := regexp.MustCompile(`^btk_frank_[A-Za-z0-9_-]{43}$`)
	err := d.Update(func(tx *Tx) (err error) {
		if t1, err = tx.IssueToken("frank"); err != nil {
			return
		}
		t2, err = tx.IssueToken("frank")
		return
	})
	if err != nil || !re.MatchString(t1) || !re.MatchString(t2) || t1 == t2 {
		t.Fatalf("토큰 형식: %q %q %v", t1, t2, err)
	}
	for i := 2; i < MaxActiveTokens; i++ {
		if err := d.Update(func(tx *Tx) error { _, err := tx.IssueToken("frank"); return err }); err != nil {
			t.Fatalf("%d번째 토큰 = %v", i+1, err)
		}
	}
	if err := d.Update(func(tx *Tx) error { _, err := tx.IssueToken("frank"); return err }); !errors.Is(err, ErrTooManyTokens) {
		t.Fatalf("상한 초과 토큰 = %v", err)
	}
	if err := d.Update(func(tx *Tx) error { _, err := tx.IssueToken("nobody"); return err }); !errors.Is(err, ErrNotFound) {
		t.Fatalf("없는 사람 = %v", err)
	}
	// 평문은 DB 어디에도 없다.
	var n int
	d.sql.QueryRow(`SELECT COUNT(*) FROM tokens WHERE hash=? OR prefix=?`, t1, t1).Scan(&n)
	if n != 0 {
		t.Fatal("평문 토큰이 저장됨")
	}
	// prefix 회수
	err = d.Update(func(tx *Tx) error {
		if _, err := tx.RevokePrefix("btk_frank_"); err == nil {
			t.Error("너무 짧은/모호한 prefix 허용")
		}
		tk, err := tx.RevokePrefix(t1[:len("btk_frank_")+6])
		if err != nil || tk.Person != "frank" {
			t.Errorf("revoke = %v %v", tk, err)
		}
		if _, ok, _ := tx.LookupToken(HashToken(t1)); ok {
			t.Error("회수된 토큰이 유효")
		}
		if _, ok, _ := tx.LookupToken(HashToken(t2)); !ok {
			t.Error("다른 토큰까지 회수됨")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// 회수 후엔 새 토큰 발급 가능
	if err := d.Update(func(tx *Tx) error { _, err := tx.IssueToken("frank"); return err }); err != nil {
		t.Fatalf("회수 후 발급 = %v", err)
	}
}

func TestRegisterNaming(t *testing.T) {
	d, _ := openTemp(t)
	reg := func(claude string) (Session, string) {
		var s Session
		var k string
		if err := d.Update(func(tx *Tx) (err error) {
			s, k, err = tx.RegisterSession(RegisterInput{Person: "frank", ClaudeSessionID: claude, Host: "mbp", Project: "api"})
			return
		}); err != nil {
			t.Fatal(err)
		}
		return s, k
	}
	a, ak := reg("a")
	b, _ := reg("b")
	if a.N != 1 || b.N != 2 || !ValidSessionKey(ak) {
		t.Fatalf("n = %d, %d, key=%q", a.N, b.N, ak)
	}
	// 살아 있는 세션은 claude_session_id 만으로 재키하지 않는다: 새 #n 을 받고 옛 키는 그대로 유효하다.
	a2, ak2 := reg("a")
	if a2.ID == a.ID || a2.N != 3 || ak2 == ak {
		t.Fatalf("살아 있는 세션 재등록: %+v", a2)
	}
	d.Update(func(tx *Tx) error {
		if _, ok, _ := tx.SessionByKey(ak); !ok {
			t.Error("옛 키가 무효화됨")
		}
		return nil
	})
	// prev_session_key 가 맞으면 같은 세션을 이어받고 키도 유지한다.
	var a3 Session
	var ak3 string
	d.Update(func(tx *Tx) (err error) {
		a3, ak3, err = tx.RegisterSession(RegisterInput{Person: "frank", ClaudeSessionID: "a", Host: "mbp", Project: "api", PrevKey: ak})
		return
	})
	if a3.ID != a.ID || ak3 != ak {
		t.Fatalf("prev_key 이어받기: %+v key 유지=%v", a3, ak3 == ak)
	}
	// 종료된 세션의 resume 은 같은 행을 되살리고 키를 회전한다.
	d.Update(func(tx *Tx) error { return tx.EndSession(b.ID) })
	var b2 Session
	var bk2 string
	d.Update(func(tx *Tx) (err error) {
		b2, bk2, err = tx.RegisterSession(RegisterInput{Person: "frank", ClaudeSessionID: "b", Host: "mbp", Project: "api"})
		return
	})
	if b2.ID != b.ID || b2.State != StateActive || bk2 == "" {
		t.Fatalf("resume 되살리기: %+v", b2)
	}
	// 평문 키는 저장되지 않는다.
	var n int
	d.sql.QueryRow(`SELECT COUNT(*) FROM sessions WHERE key_hash=?`, ak2).Scan(&n)
	if n != 0 {
		t.Fatal("session_key 평문 저장")
	}
}

func TestSweepSessionsAndExpire(t *testing.T) {
	d, _ := openTemp(t)
	now := time.Now().UTC()
	d.Clock = func() time.Time { return now }
	var s Session
	d.Update(func(tx *Tx) (err error) {
		s, _, err = tx.RegisterSession(RegisterInput{Person: "frank", ClaudeSessionID: "a", Host: "h", Project: "p"})
		return
	})
	now = now.Add(25 * time.Hour)
	d.Update(func(tx *Tx) error {
		idled, ended, err := tx.SweepSessions()
		if err != nil || idled != 1 || ended != 0 {
			t.Errorf("idle 전이 = %d %d %v", idled, ended, err)
		}
		return nil
	})
	now = now.Add(7 * 24 * time.Hour)
	d.Update(func(tx *Tx) error {
		if _, ended, _ := tx.SweepSessions(); ended != 1 {
			t.Errorf("ended 전이 = %d", ended)
		}
		cur, _, _ := tx.SessionByID(s.ID)
		if cur.State != StateEnded {
			t.Errorf("state = %s", cur.State)
		}
		return nil
	})
}

func TestULID(t *testing.T) {
	re := regexp.MustCompile(`^[0-9A-HJKMNP-TV-Z]{26}$`)
	t1 := time.Now()
	a, b := NewULID(t1), NewULID(t1.Add(5*time.Millisecond))
	if !re.MatchString(a) || !re.MatchString(b) || strings.Compare(a, b) >= 0 || a == NewULID(t1) {
		t.Fatalf("ULID: %s %s", a, b)
	}
}

func TestViewIsReadOnly(t *testing.T) {
	d, _ := openTemp(t)
	err := d.View(func(tx *Tx) error { return tx.AddPerson("frank") })
	if err == nil {
		t.Fatal("View 에서 쓰기가 성공함")
	}
	// View 가 끝난 뒤에는 query_only 가 꺼져 Update 가 정상 동작한다.
	if err := d.Update(func(tx *Tx) error { return tx.AddPerson("frank") }); err != nil {
		t.Fatalf("View 뒤 Update: %v", err)
	}
	var ok bool
	if err := d.View(func(tx *Tx) (err error) { ok, err = tx.PersonExists("frank"); return }); err != nil || !ok {
		t.Fatalf("View 읽기: %v %v", ok, err)
	}
	// 오류로 끝나도 되돌린다.
	d.View(func(tx *Tx) error { return errors.New("x") })
	if err := d.Update(func(tx *Tx) error { return tx.AddPerson("grace") }); err != nil {
		t.Fatalf("오류 View 뒤 Update: %v", err)
	}
}

func TestMaxLiveSessions(t *testing.T) {
	d, _ := openTemp(t)
	reg := func(id string) (Session, error) {
		var s Session
		err := d.Update(func(tx *Tx) (err error) {
			s, _, err = tx.RegisterSession(RegisterInput{Person: "frank", ClaudeSessionID: id, Host: "h", Project: "p"})
			return
		})
		return s, err
	}
	var first Session
	for i := 0; i < MaxLiveSessions; i++ {
		s, err := reg("c" + string(rune('a'+i)))
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = s
		}
	}
	if _, err := reg("extra"); !errors.Is(err, ErrTooManySessions) {
		t.Fatalf("17번째 = %v", err)
	}
	// ended 세션이 있으면 자리가 난다. 단 그 세션을 되살리는 resume 도 상한을 따른다.
	d.Update(func(tx *Tx) error { return tx.EndSession(first.ID) })
	if _, err := reg("extra"); err != nil {
		t.Fatalf("자리가 났는데 실패: %v", err)
	}
	if _, err := reg("ca"); !errors.Is(err, ErrTooManySessions) {
		t.Fatalf("종료 세션 resume 이 상한을 우회함: %v", err)
	}
}

func TestEvictOldestIdleAtLimit(t *testing.T) {
	d, _ := openTemp(t)
	now := time.Now().UTC()
	d.Clock = func() time.Time { return now }
	reg := func(id string) error {
		return d.Update(func(tx *Tx) error {
			_, _, err := tx.RegisterSession(RegisterInput{Person: "frank", ClaudeSessionID: id, Host: "h", Project: "p"})
			return err
		})
	}
	var names []string
	for i := 0; i < MaxLiveSessions; i++ {
		if err := reg("c" + string(rune('a'+i))); err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Minute)
	}
	if err := reg("x"); !errors.Is(err, ErrTooManySessions) { // 전부 active 면 거부
		t.Fatalf("active 로 찬 상태 = %v", err)
	}
	now = now.Add(25 * time.Hour)
	d.Update(func(tx *Tx) error { _, _, err := tx.SweepSessions(); return err })
	if err := reg("x"); err != nil {
		t.Fatalf("idle 이 있는데 실패: %v", err)
	}
	d.Update(func(tx *Tx) error {
		live, _ := tx.LiveSessions("frank", "", "")
		if len(live) != MaxLiveSessions {
			t.Errorf("live = %d", len(live))
		}
		for _, l := range live {
			names = append(names, l.Name)
		}
		// 가장 오래된 #1 이 종료됐다(새 세션이 #1 을 이어받으므로 claude id 로 확인).
		first, _, _ := tx.SessionByID(1)
		if first.State != StateEnded {
			t.Errorf("가장 오래된 idle 이 회수되지 않음: %s", first.State)
		}
		rows, _ := tx.ListAudit(10)
		found := false
		for _, r := range rows {
			found = found || r.Action == "session.evicted"
		}
		if !found {
			t.Error("session.evicted 감사 없음")
		}
		return nil
	})
}

func TestEndSessionsAdminHelpers(t *testing.T) {
	d, _ := openTemp(t)
	d.Update(func(tx *Tx) error {
		a, _, _ := tx.RegisterSession(RegisterInput{Person: "frank", ClaudeSessionID: "a", Host: "h", Project: "p", TokenHash: "t1"})
		tx.RegisterSession(RegisterInput{Person: "frank", ClaudeSessionID: "b", Host: "h", Project: "p", TokenHash: "t2"})
		tx.RegisterSession(RegisterInput{Person: "frank", ClaudeSessionID: "c", Host: "h", Project: "p", TokenHash: "t2"})
		if err := tx.EndSessionByName(a.Name); err != nil {
			t.Errorf("EndSessionByName: %v", err)
		}
		if err := tx.EndSessionByName(a.Name); !errors.Is(err, ErrNotFound) {
			t.Errorf("종료된 이름 = %v", err)
		}
		if n, _ := tx.EndSessionsByToken("t2"); n != 2 {
			t.Errorf("EndSessionsByToken = %d", n)
		}
		tx.RegisterSession(RegisterInput{Person: "frank", ClaudeSessionID: "d", Host: "h", Project: "p"})
		names, _ := tx.EndSessionsByPerson("frank")
		if len(names) != 1 {
			t.Errorf("EndSessionsByPerson = %v", names)
		}
		return nil
	})
}

func newMsg(t *Tx, from Session, to []string, subject, text string) Message {
	m, err := t.InsertMessage(Message{
		ID: NewULID(t.Now()), ThreadID: NewULID(t.Now()), FromPerson: from.Person, FromSession: from.Name, FromSID: from.ID,
		To: to, Kind: "info", Subject: subject, Text: text, TTLSeconds: 600, ExpiresAt: t.Now().Add(time.Hour),
		Origin: "human", CreatedAt: t.Now(),
	})
	if err != nil {
		panic(err)
	}
	return m
}

func TestEvictionDeadLettersAndNotifies(t *testing.T) {
	d, _ := openTemp(t)
	now := time.Now().UTC()
	d.Clock = func() time.Time { return now }
	var sender Session
	d.Update(func(tx *Tx) (err error) {
		sender, _, err = tx.RegisterSession(RegisterInput{Person: "grace", ClaudeSessionID: "m", Host: "h", Project: "p"})
		return
	})
	var victim string
	for i := 0; i < MaxLiveSessions; i++ {
		d.Update(func(tx *Tx) error {
			s, _, err := tx.RegisterSession(RegisterInput{Person: "frank", ClaudeSessionID: "c" + string(rune('a'+i)), Host: "h", Project: "p"})
			if i == 0 {
				victim = s.Name
			}
			return err
		})
		now = now.Add(time.Minute)
	}
	d.Update(func(tx *Tx) error {
		// ack 대기(배달됨), 미배달, system 메시지가 모두 DLQ 로 가야 한다.
		m, err := tx.InsertMessage(Message{ID: NewULID(tx.Now()), ThreadID: NewULID(tx.Now()), FromPerson: "grace", FromSession: sender.Name,
			FromSID: sender.ID, To: []string{victim}, Kind: "info", Subject: "ack 대기", Text: "x", AckRequired: true,
			TTLSeconds: 600, ExpiresAt: tx.Now().Add(time.Hour), Origin: "human", CreatedAt: tx.Now()})
		if err != nil {
			t.Fatal(err)
		}
		if got, _ := tx.Inbox(victim, 10); len(got) != 1 || got[0].ID != m.ID {
			t.Fatalf("사전 배달 = %+v", got)
		}
		newMsg(tx, sender, []string{victim}, "옛 메시지", "x")
		if _, err := tx.InsertSystem(NewULID(tx.Now()), victim, "옛 system", "x", 0); err != nil {
			t.Fatal(err)
		}
		return nil
	})
	now = now.Add(25 * time.Hour)
	d.Update(func(tx *Tx) error { _, _, err := tx.SweepSessions(); return err })
	var fresh Session
	if err := d.Update(func(tx *Tx) (err error) {
		fresh, _, err = tx.RegisterSession(RegisterInput{Person: "frank", ClaudeSessionID: "new", Host: "h", Project: "p"})
		return
	}); err != nil {
		t.Fatal(err)
	}
	d.Update(func(tx *Tx) error {
		if fresh.Name != victim { // 축출된 이름을 새 세션이 받는다
			t.Errorf("fresh = %s, victim = %s", fresh.Name, victim)
		}
		if ms, _ := tx.Inbox(fresh.Name, 10); len(ms) != 0 {
			t.Errorf("새 세션이 옛 메시지를 이어받음: %d건", len(ms))
		}
		ms, _ := tx.Inbox(sender.Name, 10)
		if len(ms) != 2 || ms[0].Kind != KindSystem || !strings.Contains(ms[0].Text, "ack 대기") || !strings.Contains(ms[0].Text, "확인(ack)받지 못한") ||
			!strings.Contains(ms[1].Text, "옛 메시지") || !strings.Contains(ms[1].Text, "배달하지 못했다") {
			t.Errorf("발신자 system 메시지 = %+v", ms)
		}
		// 같은 사람의 살아 있는 다른 세션에는 정리 알림이 간다.
		other, _, _ := tx.SessionByName("frank.h.p#2")
		ms, _ = tx.Inbox(other.Name, 10)
		if len(ms) == 0 || ms[0].Kind != KindSystem || !strings.Contains(ms[0].Text, victim) {
			t.Errorf("다른 세션 알림 = %+v", ms)
		}
		var n int
		tx.tx.QueryRow(`SELECT COUNT(*) FROM dlq WHERE reason='evicted'`).Scan(&n)
		if n != 3 {
			t.Errorf("dlq evicted = %d", n)
		}
		return nil
	})
}

func TestInboxByteCap(t *testing.T) {
	d, _ := openTemp(t)
	var a, b Session
	d.Update(func(tx *Tx) error {
		a, _, _ = tx.RegisterSession(RegisterInput{Person: "frank", ClaudeSessionID: "a", Host: "h", Project: "p"})
		b, _, _ = tx.RegisterSession(RegisterInput{Person: "grace", ClaudeSessionID: "b", Host: "h", Project: "p"})
		big := strings.Repeat("x", 1900<<10)
		for i := 0; i < 3; i++ {
			newMsg(tx, a, []string{b.Name}, "s", big)
		}
		return nil
	})
	got := func() int {
		var n int
		d.Update(func(tx *Tx) error { ms, _ := tx.Inbox(b.Name, 20); n = len(ms); return nil })
		return n
	}
	if n := got(); n != 2 { // 3 x 1.9MiB 중 4MiB 안에 드는 2건
		t.Fatalf("첫 inbox %d건", n)
	}
	if n := got(); n != 1 { // 못 담은 건은 배달 처리되지 않아 다음에 나온다
		t.Fatalf("둘째 inbox %d건", n)
	}
	if n := got(); n != 0 {
		t.Fatalf("셋째 inbox %d건", n)
	}
}

func TestRevokeLastTokenEndsLegacySessions(t *testing.T) {
	d, _ := openTemp(t)
	var t1, t2 string
	var legacy, tagged Session
	d.Update(func(tx *Tx) (err error) {
		tx.AddPerson("frank")
		t1, _ = tx.IssueToken("frank")
		t2, _ = tx.IssueToken("frank")
		legacy, _, _ = tx.RegisterSession(RegisterInput{Person: "frank", ClaudeSessionID: "old", Host: "h", Project: "p"}) // token_hash 빈 세션
		tagged, _, _ = tx.RegisterSession(RegisterInput{Person: "frank", ClaudeSessionID: "new", Host: "h", Project: "p", TokenHash: HashToken(t2)})
		return nil
	})
	state := func(id int64) string {
		var s Session
		d.Update(func(tx *Tx) error { s, _, _ = tx.SessionByID(id); return nil })
		return s.State
	}
	// 첫 회수: 아직 활성 토큰이 남았으니 빈 세션은 산다.
	d.Update(func(tx *Tx) error { _, err := tx.RevokePrefix(t1[:len("btk_frank_")+6]); return err })
	if state(legacy.ID) == StateEnded {
		t.Fatal("활성 토큰이 남았는데 빈 세션이 종료됨")
	}
	// 마지막 토큰 회수: 빈 세션과 그 토큰의 세션이 모두 종료된다.
	var n int
	d.Update(func(tx *Tx) error {
		tk, err := tx.RevokePrefix(t2[:len("btk_frank_")+6])
		n = tk.EndedSessions
		return err
	})
	if n != 2 || state(legacy.ID) != StateEnded || state(tagged.ID) != StateEnded {
		t.Fatalf("종료 수 %d, legacy=%s tagged=%s", n, state(legacy.ID), state(tagged.ID))
	}
}
