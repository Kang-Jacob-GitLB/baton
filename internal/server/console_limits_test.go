package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"baton/internal/store"
)

func TestIPKey(t *testing.T) {
	for in, want := range map[string]string{
		"192.0.2.1":                 "192.0.2.1",
		"::ffff:192.0.2.1":          "192.0.2.1",
		"2001:db8:1:2:3:4:5:6":      "2001:db8:1:2::/64",
		"2001:db8:1:2:ffff::1":      "2001:db8:1:2::/64",
		"2001:db8:1:3::1":           "2001:db8:1:3::/64",
		"fe80::1%eth0":              "fe80::/64",
		"not-an-ip":                 "not-an-ip",
		"2001:db8:1:2:aaaa:bbbb::9": "2001:db8:1:2::/64",
	} {
		if got := ipKey(in); got != want {
			t.Errorf("ipKey(%q) = %q, want %q", in, got, want)
		}
	}
}

func limitEnv(t *testing.T) (*Server, *store.DB) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := db.Update(func(tx *store.Tx) error { return tx.AddPerson("frank") }); err != nil {
		t.Fatal(err)
	}
	return New(Config{DB: db, HashConcurrency: 64}), db
}

func consolePost(s *Server, path, body, remote string) int {
	req := httptest.NewRequest("POST", path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = remote
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec.Code
}

func countAudit(t *testing.T, db *store.DB, action string) int {
	t.Helper()
	n := 0
	db.View(func(tx *store.Tx) error {
		rows, _ := tx.ListAudit(1000)
		for _, r := range rows {
			if r.Action == action {
				n++
			}
		}
		return nil
	})
	return n
}

// S2: 초대 사용 실패는 IP 단위로만 막는다. 여러 IP 의 실패 합이 50 을 넘어도 다른 IP 는 막히지 않는다.
func TestRedeemHasNoGlobalBlock(t *testing.T) {
	s, db := limitEnv(t)
	bad := `{"code":"bti_` + strings.Repeat("0", 43) + `","id":"frank","password":"` + limitPW + `"}`
	for i := 1; i <= 12; i++ { // 12 IP x 5회 = 60 > 50
		for j := 0; j < 5; j++ {
			if c := consolePost(s, "/console/api/invite/redeem", bad, fmt.Sprintf("203.0.113.%d:1", i)); c != 400 && c != 429 {
				t.Fatalf("코드 %d", c)
			}
		}
	}
	var code string
	db.Update(func(tx *store.Tx) (err error) { code, err = tx.CreateInvite("frank", "cli"); return })
	if c := consolePost(s, "/console/api/invite/redeem", `{"code":"`+code+`","id":"frank","password":"`+limitPW+`"}`, "192.0.2.77:5"); c != 200 {
		t.Fatalf("다른 IP 의 유효 코드 = %d", c)
	}
}

const limitPW = "correct-horse-battery"

func loginBad(id string) string { return `{"id":"` + id + `","password":"wrong-password-x"}` }

// S3: IPv6 는 /64 단위로 한도를 센다. 같은 /64 의 다른 주소는 한 몫이고 다른 /64 는 영향이 없다.
// 아이디 한도(10)가 먼저 걸리지 않게 시도마다 다른 아이디를 쓴다.
func TestLoginLimitGroupsIPv6By64(t *testing.T) {
	s, _ := limitEnv(t)
	for i := 0; i < loginFailLimit; i++ {
		remote := "[2001:db8:1:2::" + string(rune('1'+i%9)) + "]:1"
		if c := consolePost(s, "/console/api/login", loginBad(fmt.Sprintf("user%d", i)), remote); c != 401 {
			t.Fatalf("%d번째 = %d", i, c)
		}
	}
	if c := consolePost(s, "/console/api/login", loginBad("fresh"), "[2001:db8:1:2:9::1]:1"); c != 429 {
		t.Fatalf("같은 /64 의 새 주소 = %d", c)
	}
	if c := consolePost(s, "/console/api/login", loginBad("fresh"), "[2001:db8:1:3::1]:1"); c != 401 {
		t.Fatalf("다른 /64 = %d", c)
	}
}

// S3: 실패 감사는 (사람, 동작) 별 1분 1행으로 묶고 한도 판정은 동시 요청에도 정확하다.
func TestLoginFailAuditGroupedAndLimitAtomic(t *testing.T) {
	s, db := limitEnv(t)
	bad := loginBad("frank")
	const n = 40
	codes := make([]int, n)
	var wg sync.WaitGroup
	for i := range codes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes[i] = consolePost(s, "/console/api/login", bad, "198.51.100.9:1")
		}()
	}
	wg.Wait()
	got401, got429 := 0, 0
	for _, c := range codes {
		switch c {
		case http.StatusUnauthorized:
			got401++
		case http.StatusTooManyRequests:
			got429++
		default:
			t.Fatalf("코드 %d", c)
		}
	}
	if got401 != idFailLimit || got429 != n-idFailLimit {
		t.Fatalf("401=%d 429=%d (한도 %d 를 동시 요청이 넘었다)", got401, got429, idFailLimit)
	}
	if c := countAudit(t, db, "console.login_fail"); c != 1 {
		t.Fatalf("console.login_fail 감사 %d행(1분 1행으로 묶여야 한다)", c)
	}
	if c := countAudit(t, db, "console.rate_limited"); c != 1 {
		t.Fatalf("console.rate_limited 감사 %d행", c)
	}
}

// S3: 초대 사용 실패 감사도 1분 1행이다.
func TestRedeemFailAuditGrouped(t *testing.T) {
	s, db := limitEnv(t)
	bad := `{"code":"bti_` + strings.Repeat("1", 43) + `","id":"frank","password":"` + limitPW + `"}`
	for i := 0; i < 5; i++ {
		consolePost(s, "/console/api/invite/redeem", bad, "198.51.100.20:1")
	}
	if c := countAudit(t, db, "invite.redeem_fail"); c != 1 {
		t.Fatalf("invite.redeem_fail 감사 %d행", c)
	}
}
