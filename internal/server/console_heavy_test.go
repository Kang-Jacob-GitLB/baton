package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"baton/internal/store"
)

// 무거운 조회(team 의 q·state, team/kpi)는 사람당 동시 1건이다. 초과하면 429 rate_limited, 다른 사람과 가벼운 조회는 막히지 않는다.
func TestConsoleHeavyQueryOnePerPerson(t *testing.T) {
	s, db := limitEnv(t)
	pw, _ := store.HashPassword("correct-horse-battery")
	if err := db.Update(func(tx *store.Tx) (err error) {
		if _, err = tx.IssueToken("frank"); err != nil {
			return
		}
		if err = tx.AddPerson("grace"); err != nil {
			return
		}
		if _, err = tx.IssueToken("grace"); err != nil {
			return
		}
		if err = tx.SetPassword("frank", pw); err != nil {
			return
		}
		return tx.SetPassword("grace", pw)
	}); err != nil {
		t.Fatal(err)
	}
	login := func(id string) (cookie, csrf string) {
		req := httptest.NewRequest("POST", "/console/api/login", strings.NewReader(`{"id":"`+id+`","password":"correct-horse-battery"}`))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = "192.0.2.1:1"
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		var body map[string]any
		json.Unmarshal(rec.Body.Bytes(), &body)
		for _, c := range rec.Result().Cookies() {
			cookie = c.Value
		}
		csrf, _ = body["csrf"].(string)
		if rec.Code != 200 || cookie == "" || csrf == "" {
			t.Fatalf("login = %d %s", rec.Code, rec.Body)
		}
		return
	}
	get := func(cookie, csrf, path string) int {
		req := httptest.NewRequest("GET", path, nil)
		req.AddCookie(&http.Cookie{Name: consoleCookie, Value: cookie})
		req.Header.Set("X-CSRF-Token", csrf)
		req.RemoteAddr = "192.0.2.1:1"
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		return rec.Code
	}
	jc, jcsrf := login("frank")
	mc, mcsrf := login("grace")

	entered, release := make(chan struct{}), make(chan struct{})
	first := true
	s.heavyHook = func() { // 첫 무거운 조회만 붙잡아 둔다
		if first {
			first = false
			close(entered)
			<-release
		}
	}
	done := make(chan int)
	go func() { done <- get(jc, jcsrf, "/console/api/team?q=web") }()
	<-entered
	for _, p := range []string{"/console/api/team?q=web", "/console/api/team?state=pending", "/console/api/team/kpi"} {
		if c := get(jc, jcsrf, p); c != 429 {
			t.Errorf("동시 %s = %d", p, c)
		}
	}
	if c := get(jc, jcsrf, "/console/api/team"); c != 200 { // 가벼운 조회는 막지 않는다
		t.Errorf("가벼운 조회 = %d", c)
	}
	if c := get(mc, mcsrf, "/console/api/team/kpi"); c != 200 { // 다른 사람은 막지 않는다
		t.Errorf("다른 사람 = %d", c)
	}
	close(release)
	if c := <-done; c != 200 {
		t.Fatalf("첫 요청 = %d", c)
	}
	if c := get(jc, jcsrf, "/console/api/team?q=web"); c != 200 { // 끝나면 다시 쓸 수 있다
		t.Fatalf("끝난 뒤 = %d", c)
	}
}
