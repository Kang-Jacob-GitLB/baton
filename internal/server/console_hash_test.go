package server

import (
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"baton/internal/store"
)

func hashEnv(t *testing.T, concurrency int) (*Server, *store.DB) {
	t.Helper()
	_, db := limitEnv(t)
	s := New(Config{DB: db, HashConcurrency: concurrency})
	h, _ := store.HashPassword(limitPW)
	if err := db.Update(func(tx *store.Tx) error {
		if _, err := tx.IssueToken("frank"); err != nil {
			return err
		}
		return tx.SetPassword("frank", h)
	}); err != nil {
		t.Fatal(err)
	}
	return s, db
}

// 해시 계산은 DB 트랜잭션 밖에서 한다: 로그인이 해시 계산에 붙잡혀 있는 동안에도 다른 쓰기 트랜잭션이 끝난다.
func TestHashRunsOutsideTransaction(t *testing.T) {
	s, db := hashEnv(t, 2)
	entered, release := make(chan struct{}), make(chan struct{})
	first := true
	s.hashHook = func() {
		if first {
			first = false
			close(entered)
			<-release
		}
	}
	done := make(chan int)
	go func() {
		done <- consolePost(s, "/console/api/login", `{"id":"frank","password":"`+limitPW+`"}`, "192.0.2.1:1")
	}()
	<-entered
	wrote := make(chan error, 1)
	go func() { wrote <- db.Update(func(tx *store.Tx) error { return tx.Audit("cli", "probe", "", "", nil) }) }()
	select {
	case err := <-wrote:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("해시 계산 중 DB 쓰기가 막혔다(트랜잭션이 열려 있다)")
	}
	// 읽기 전용 View 도 막히지 않는다.
	viewed := make(chan error, 1)
	go func() {
		viewed <- db.View(func(tx *store.Tx) error { _, _, err := tx.PasswordHash("frank"); return err })
	}()
	select {
	case err := <-viewed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("해시 계산 중 View 가 막혔다")
	}
	close(release)
	if c := <-done; c != http.StatusOK {
		t.Fatalf("로그인 = %d", c)
	}
}

// 동시 해시 계산은 세마포어로 제한한다: 초과 요청은 429 rate_limited 이고 실패 한도에 세지 않는다.
func TestHashConcurrencyLimit(t *testing.T) {
	s, _ := hashEnv(t, 1)
	entered, release := make(chan struct{}), make(chan struct{})
	first := true
	s.hashHook = func() {
		if first {
			first = false
			close(entered)
			<-release
		}
	}
	done := make(chan int)
	go func() {
		done <- consolePost(s, "/console/api/login", `{"id":"frank","password":"`+limitPW+`"}`, "192.0.2.1:1")
	}()
	<-entered
	// 첫 요청이 계산 중이다. 같은 아이디로 한도(10)보다 많이 시도해도 429 는 실패로 세지 않는다.
	for i := 0; i < 15; i++ {
		if c := consolePost(s, "/console/api/login", loginBad("frank"), "192.0.2.2:1"); c != http.StatusTooManyRequests {
			t.Fatalf("%d번째 동시 요청 = %d", i, c)
		}
	}
	close(release)
	if c := <-done; c != http.StatusOK {
		t.Fatalf("첫 로그인 = %d", c)
	}
	if c := consolePost(s, "/console/api/login", `{"id":"frank","password":"`+limitPW+`"}`, "192.0.2.2:1"); c != http.StatusOK {
		t.Fatalf("세마포어 해제 뒤 = %d (바쁨 429 가 실패 한도에 세어졌다)", c)
	}
}

// 없는 id·비밀번호 미설정·틀린 비밀번호 모두 같은 비용의 해시 계산을 거친다(타이밍으로 id 존재가 드러나지 않게).
func TestUnknownIDStillHashes(t *testing.T) {
	s, db := hashEnv(t, 4)
	if err := db.Update(func(tx *store.Tx) error { return tx.AddPerson("nopw") }); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	s.hashHook = func() { calls.Add(1) }
	for i, id := range []string{"frank", "ghost", "nopw"} {
		before := calls.Load()
		if c := consolePost(s, "/console/api/login", fmt.Sprintf(`{"id":%q,"password":"wrong-password-x"}`, id), "192.0.2.3:1"); c != http.StatusUnauthorized {
			t.Fatalf("%s = %d", id, c)
		}
		if calls.Load() != before+1 {
			t.Fatalf("%d: %s 에서 해시 계산이 일어나지 않았다", i, id)
		}
	}
}
