package server

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"baton/internal/store"
)

func TestHTTPServerTimeouts(t *testing.T) {
	hs := New(Config{}).HTTPServer("127.0.0.1:0")
	if hs.IdleTimeout != 120*time.Second || hs.ReadHeaderTimeout != 10*time.Second ||
		hs.MaxHeaderBytes != 64<<10 || hs.WriteTimeout != 0 {
		t.Fatalf("%+v", hs)
	}
}

func internalEnv(t *testing.T) (*Server, *store.DB, *httptest.Server, [2]string, [2]string) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	s := New(Config{DB: db})
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	var toks [2]string
	var keys [2]string
	for i, p := range []string{"frank", "grace"} {
		db.Update(func(tx *store.Tx) error {
			tx.AddPerson(p)
			toks[i], _ = tx.IssueToken(p)
			return nil
		})
		keys[i] = func() string {
			var k string
			db.Update(func(tx *store.Tx) error {
				_, k, _ = tx.RegisterSession(store.RegisterInput{Person: p, ClaudeSessionID: "c" + p, Host: "h", Project: "p"})
				return nil
			})
			return k
		}()
	}
	return s, db, ts, toks, keys
}

func post(t *testing.T, ts *httptest.Server, tok, key, body string) int {
	t.Helper()
	req, _ := http.NewRequest("POST", ts.URL+"/v1/messages", bytes.NewBufferString(body))
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("X-Baton-Session", key)
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	r.Body.Close()
	return r.StatusCode
}

// 저장 직후 5xx 가 나면 전부 롤백되어 재시도해도 중복 배달되지 않는다.
func TestSendServerErrorRollsBack(t *testing.T) {
	s, db, ts, toks, keys := internalEnv(t)
	body := `{"to":["grace"],"kind":"info","subject":"s","text":"t","dedup_key":"k"}`
	s.afterInsertHook = func() error { return errors.New("주입된 오류") }
	if c := post(t, ts, toks[0], keys[0], body); c != 500 {
		t.Fatalf("status = %d", c)
	}
	var n int
	db.Update(func(tx *store.Tx) error {
		ms, _ := tx.Inbox("grace.h.p#1", 10)
		n = len(ms)
		return nil
	})
	if n != 0 {
		t.Fatalf("롤백 안 됨: 수신함 %d건", n)
	}
	s.afterInsertHook = nil
	if c := post(t, ts, toks[0], keys[0], body); c != 201 { // dedup 도 남지 않아 새로 저장된다
		t.Fatalf("재시도 = %d", c)
	}
	db.Update(func(tx *store.Tx) error {
		ms, _ := tx.Inbox("grace.h.p#1", 10)
		n = len(ms)
		return nil
	})
	if n != 1 {
		t.Fatalf("재시도 후 %d건", n)
	}
}

// 거부된 요청은 대기자를 깨우지 않고, 저장된 요청은 깨운다.
func TestBroadcastOnlyWhenStored(t *testing.T) {
	s, _, ts, toks, keys := internalEnv(t)
	ch := s.notify.Chan()
	if c := post(t, ts, toks[0], keys[0], `{"to":["grace"],"kind":"bogus","text":"t"}`); c != 400 {
		t.Fatalf("status = %d", c)
	}
	select {
	case <-ch:
		t.Fatal("거부된 요청이 대기자를 깨움")
	default:
	}
	if c := post(t, ts, toks[0], keys[0], `{"to":["grace"],"kind":"info","subject":"s","text":"t"}`); c != 201 {
		t.Fatalf("status = %d", c)
	}
	select {
	case <-ch:
	default:
		t.Fatal("저장 후 깨움이 없음")
	}
}

func TestNeutralizeFolds(t *testing.T) {
	for _, in := range []string{
		"BATON\u00adDATA", "BATONDATA", "BATON\u2011DATA", "TEAMMAIL", "TEAM\u0301MAIL",
		"\uFE64\uFE64\uFE64", "\u226A<", "<\u0308<<", "<\uFE0F<<", "＜＜＜", "<\u200b<<",
	} {
		out := neutralize(in)
		if !strings.Contains(out, "‹‹‹") || strings.ContainsAny(out, "<＜\uFE64\u226A\u0308\uFE0F\u200b") {
			t.Errorf("%q → %q", in, out)
		}
	}
	// 본문 전체의 꺾쇠 계열은 ‹ › 로 바뀐다.
	if out := neutralize("글 a<b 와 -> <tag> ＜x＞"); out != "글 a‹b 와 -› ‹tag› ‹x›" {
		t.Errorf("꺾쇠 치환: %q", out)
	}
	// 겹친 일치(≪ 는 접으면 `<<` 두 개)를 건너뛰지 않는다.
	for _, in := range []string{"≪≪≪≪", "≪<≪", "≫≫≫≫", "≪≪≪≪≪≪≪"} {
		out := neutralize(in)
		if strings.ContainsAny(out, "≪≫<>") {
			t.Errorf("%q → %q", in, out)
		}
	}
}

func TestFailTrackerOverflowAndCommit(t *testing.T) {
	f := newFailTracker()
	now := time.Now()
	for i := 0; i <= failMaxIPs; i++ {
		f.note("ip"+strconv.Itoa(i), now)
	}
	f.note("ip0", now) // 같은 창 안 재실패는 묶인다
	if f.overflow != 1 {
		t.Fatalf("overflow = %d", f.overflow)
	}
	later := now.Add(2 * time.Minute)
	snap := f.flush(later)
	if snap.overflow != 1 || len(snap.items) != 1 || snap.items[0].suppressed != 1 {
		t.Fatalf("snap = %+v", snap)
	}
	// 커밋 전에는 지우지 않는다: 다시 flush 해도 같다.
	if again := f.flush(later); again.overflow != 1 || len(again.items) != 1 {
		t.Fatalf("flush 가 상태를 지움: %+v", again)
	}
	f.commit(snap)
	if f.overflow != 0 || len(f.m) != 0 {
		t.Fatalf("commit 후 overflow=%d, ip=%d", f.overflow, len(f.m))
	}
}

func TestSweepWritesOverflowRowOnce(t *testing.T) {
	s, db, _, _, _ := internalEnv(t)
	s.fails.overflow = 3
	if err := s.Sweep(); err != nil {
		t.Fatal(err)
	}
	if err := s.Sweep(); err != nil {
		t.Fatal(err)
	}
	n := 0
	db.Update(func(tx *store.Tx) error {
		rows, _ := tx.ListAudit(50)
		for _, r := range rows {
			if r.Action == "auth.fail.overflow" && strings.Contains(r.Detail, `"count":3`) {
				n++
			}
		}
		return nil
	})
	if n != 1 {
		t.Fatalf("overflow 행 %d개", n)
	}
}

func getWait(t *testing.T, ts *httptest.Server, tok, key string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest("GET", ts.URL+"/v1/wait", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("X-Baton-Session", key)
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Error(err)
		return 0, ""
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(r.Body)
	return r.StatusCode, string(b)
}

// SetWake 직전에 밀려난 대기자는 wake 를 기록하지 않고, 새 대기자가 그 메시지로 깨어난다.
func TestWaitSupersededBeforeSetWake(t *testing.T) {
	s, db, ts, toks, keys := internalEnv(t)
	if c := post(t, ts, toks[0], keys[0], `{"to":["grace"],"kind":"info","subject":"s","text":"t"}`); c != 201 {
		t.Fatalf("send = %d", c)
	}
	var calls atomic.Int32
	entered, release := make(chan struct{}), make(chan struct{})
	s.beforeSetWakeHook = func() {
		if calls.Add(1) == 1 {
			close(entered)
			<-release
		}
	}
	var wg sync.WaitGroup
	var aStatus, bStatus int
	var aBody, bBody string
	wg.Add(1)
	go func() { defer wg.Done(); aStatus, aBody = getWait(t, ts, toks[1], keys[1]) }()
	<-entered
	bStatus, bBody = getWait(t, ts, toks[1], keys[1])
	close(release)
	wg.Wait()
	if bStatus != 200 || !strings.Contains(bBody, `"wake":true`) || !strings.Contains(bBody, `"count":1`) {
		t.Fatalf("새 대기자: %d %s", bStatus, bBody)
	}
	if aStatus != 200 || !strings.Contains(aBody, `"wake":false`) {
		t.Fatalf("밀려난 대기자: %d %s", aStatus, aBody)
	}
	var cursor int64
	db.Update(func(tx *store.Tx) error {
		sess, _, _ := tx.SessionByKey(keys[1])
		cursor = sess.WakeCursor
		return nil
	})
	if cursor != 1 {
		t.Fatalf("wake_cursor = %d", cursor)
	}
}

func TestSendInflightGate(t *testing.T) {
	s := New(Config{})
	if !s.acquireSend(7, "frank") || !s.acquireSend(7, "frank") || s.acquireSend(7, "frank") {
		t.Fatal("세션당 동시 send 는 2개까지여야 한다")
	}
	if !s.acquireSend(8, "frank") || !s.acquireSend(9, "frank") || s.acquireSend(10, "frank") {
		t.Fatal("사람당 동시 send 는 4개까지여야 한다")
	}
	s.releaseSend(7, "frank")
	if !s.acquireSend(7, "frank") {
		t.Fatal("해제 후 다시 받아야 한다")
	}
	// 서버 전체 32개.
	s2 := New(Config{})
	for i := 0; i < maxSendTotal; i++ {
		if !s2.acquireSend(int64(100+i), "p"+strconv.Itoa(i)) {
			t.Fatalf("%d번째가 막힘", i)
		}
	}
	if s2.acquireSend(999, "other") {
		t.Fatal("서버 전체 상한을 넘어 받음")
	}
}

// 한도를 넘은 일반 요청은 DB 를 거치지 않고 429 를 받는다(발송 트랜잭션에 진입하지 않는다).
func TestOverRateGateSkipsDB(t *testing.T) {
	_, db, ts, toks, keys := internalEnv(t)
	for i := 0; i < rateLimit; i++ {
		if c := post(t, ts, toks[0], keys[0], `{"to":["grace"],"kind":"info","subject":"s","text":"t"}`); c != 201 {
			t.Fatalf("%d번째 = %d", i+1, c)
		}
	}
	count := func() (n int) {
		db.Update(func(tx *store.Tx) error { r, _ := tx.ListAudit(1000); n = len(r); return nil })
		return
	}
	// 첫 게이트 429 는 감사를 1행 남기고, 같은 창의 반복은 DB 에 쓰지 않는다.
	// 인증·세션 조회는 DB 를 쓰므로 감사 행 수로 "발송 트랜잭션 미진입"을 확인한다.
	before := count()
	for i := 0; i < 5; i++ {
		if c := post(t, ts, toks[0], keys[0], `{"to":["grace"],"kind":"info","subject":"s","text":"t"}`); c != 429 {
			t.Fatalf("한도 초과 %d번째 = %d", i+1, c)
		}
	}
	// 인증은 읽기 위주라 행이 늘지 않는다. 늘어난 것은 거부 감사 1행뿐이어야 한다.
	if got := count(); got != before+1 {
		t.Fatalf("감사 행 %d → %d (1행 증가여야 함)", before, got)
	}
}

// 동시 요청 상한 초과는 429 + 거부 감사 1행(반복은 묶인다).
func TestInflightOverflowRejectedAndAudited(t *testing.T) {
	s, db, ts, toks, keys := internalEnv(t)
	var sid int64
	db.Update(func(tx *store.Tx) error { ss, _, _ := tx.SessionByKey(keys[0]); sid = ss.ID; return nil })
	s.acquireSend(sid, "frank")
	s.acquireSend(sid, "frank")
	for i := 0; i < 3; i++ {
		if c := post(t, ts, toks[0], keys[0], `{"to":["grace"],"kind":"info","subject":"s","text":"t"}`); c != 429 {
			t.Fatalf("동시 상한 초과 %d = %d", i, c)
		}
	}
	n := 0
	db.Update(func(tx *store.Tx) error {
		rows, _ := tx.ListAudit(100)
		for _, r := range rows {
			if r.Action == "send.rate_limited" && strings.Contains(r.Detail, "inflight") {
				n++
			}
		}
		return nil
	})
	if n != 1 {
		t.Fatalf("감사 %d행", n)
	}
	s.releaseSend(sid, "frank")
	s.releaseSend(sid, "frank")
	if c := post(t, ts, toks[0], keys[0], `{"to":["grace"],"kind":"info","subject":"s","text":"t"}`); c != 201 {
		t.Fatalf("해제 후 = %d", c)
	}
}
