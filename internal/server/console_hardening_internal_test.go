package server

import (
	"fmt"
	"testing"
	"time"

	"baton/internal/store"
)

// 잠금 증폭 방지: IP 한도를 넘은 요청은 아이디 카운터를 올리지 않는다.
func TestIPOverLimitDoesNotCountID(t *testing.T) {
	s, db := limitEnv(t)
	h, _ := store.HashPassword(limitPW)
	db.Update(func(tx *store.Tx) error { return tx.SetPassword("frank", h) })
	for i := 0; i < loginFailLimit; i++ {
		consolePost(s, "/console/api/login", loginBad(fmt.Sprintf("user%d", i)), "192.0.2.1:1")
	}
	for i := 0; i < 3*idFailLimit; i++ {
		if c := consolePost(s, "/console/api/login", loginBad("frank"), "192.0.2.1:1"); c != 429 {
			t.Fatalf("IP 초과 %d번째 = %d", i, c)
		}
	}
	now := s.db.Now()
	if n := s.consoleRL.user.id.get("frank", now); n != 0 {
		t.Fatalf("아이디 전체 카운터 = %d", n)
	}
	if n := s.consoleRL.user.pair.get("frank\x00192.0.2.1", now); n != 0 {
		t.Fatalf("쌍 카운터 = %d", n)
	}
}

// 아이디 잠금은 (아이디, IP) 쌍 10회: 한 호스트의 추측은 자기 IP 에서만 막고 다른 IP 의 주인은 로그인한다.
func TestLoginLimitPairPerIP(t *testing.T) {
	s, db := limitEnv(t)
	h, _ := store.HashPassword(limitPW)
	db.Update(func(tx *store.Tx) error {
		if _, err := tx.IssueToken("frank"); err != nil {
			return err
		}
		return tx.SetPassword("frank", h)
	})
	for i := 0; i < idFailLimit; i++ {
		if c := consolePost(s, "/console/api/login", loginBad("frank"), "192.0.2.101:1"); c != 401 {
			t.Fatalf("%d번째 = %d", i, c)
		}
	}
	good := `{"id":"frank","password":"` + limitPW + `"}`
	if c := consolePost(s, "/console/api/login", good, "192.0.2.101:1"); c != 429 {
		t.Fatalf("같은 IP 올바른 비밀번호 = %d", c)
	}
	if c := consolePost(s, "/console/api/login", good, "192.0.2.109:1"); c != 200 {
		t.Fatalf("다른 IP 주인 = %d", c)
	}
}

// 아이디 전체 100회: 여러 IP 에서 분산해도 한도에 닿으면 모든 IP 가 막힌다.
func TestLoginLimitIDAcrossIPs(t *testing.T) {
	s, db := limitEnv(t)
	h, _ := store.HashPassword(limitPW)
	db.Update(func(tx *store.Tx) error { return tx.SetPassword("frank", h) })
	for i := 0; i < idAllFailLimit; i++ {
		if c := consolePost(s, "/console/api/login", loginBad("frank"), fmt.Sprintf("198.51.100.%d:1", i+1)); c != 401 {
			t.Fatalf("%d번째 = %d", i, c)
		}
	}
	good := `{"id":"frank","password":"` + limitPW + `"}`
	if c := consolePost(s, "/console/api/login", good, "192.0.2.108:1"); c != 429 {
		t.Fatalf("전체 한도 뒤 = %d", c)
	}
}

// 개인 로그인 계열에 관리자 id 는 세지 않고 401 이다. 관리 로그인 카운터는 별도다.
func TestAdminIDNotCountedOnPersonalLogin(t *testing.T) {
	s, db := limitEnv(t)
	db.Update(func(tx *store.Tx) error { return tx.SetPersonAdmin("frank", true) })
	paths := []string{"/console/api/login", "/console/api/login/setup", "/console/api/invite/reset"}
	for i := 0; i < 3*loginFailLimit; i++ {
		p := paths[i%3]
		body := `{"id":"frank","password":"wrong-password-x","token":"btk_frank_x","code":"c"}`
		if c := consolePost(s, p, body, "192.0.2.103:1"); c != 401 {
			t.Fatalf("%s %d번째 = %d", p, i, c)
		}
	}
	now := s.db.Now()
	if s.consoleRL.user.ip.get("192.0.2.103", now) != 0 || s.consoleRL.user.pair.get("frank\x00192.0.2.103", now) != 0 || s.consoleRL.user.id.get("frank", now) != 0 {
		t.Fatal("관리자 id 시도가 개인 로그인 카운터에 셌다")
	}
	// 관리 로그인 실패는 별도 카운터이고 개인 로그인 카운터를 올리지 않는다.
	for i := 0; i < idFailLimit; i++ {
		consolePost(s, "/console/api/admin/login", `{"id":"frank","password":"wrong-password-x"}`, "192.0.2.104:1")
	}
	if c := consolePost(s, "/console/api/admin/login", `{"id":"frank","password":"wrong-password-x"}`, "192.0.2.104:1"); c != 429 {
		t.Fatalf("관리 로그인 한도 = %d", c)
	}
	now = s.db.Now()
	if s.consoleRL.user.ip.get("192.0.2.104", now) != 0 || s.consoleRL.admin.ip.get("192.0.2.104", now) == 0 {
		t.Fatal("관리 로그인 카운터가 분리되지 않았다")
	}
}

// 카운터 맵은 상한을 넘지 않고 가장 오래된 항목부터 버린다.
func TestRateCounterCapped(t *testing.T) {
	r := newRateCounter(time.Hour)
	now := time.Now()
	for i := 0; i < maxRateEntries+500; i++ {
		r.add(fmt.Sprintf("k%d", i), now.Add(time.Duration(i)*time.Millisecond))
	}
	if len(r.m) > maxRateEntries {
		t.Fatalf("항목 수 = %d", len(r.m))
	}
	if _, ok := r.m[fmt.Sprintf("k%d", maxRateEntries+499)]; !ok {
		t.Fatal("최신 항목이 사라졌다")
	}
	if _, ok := r.m["k0"]; ok {
		t.Fatal("가장 오래된 항목이 남았다")
	}
}
