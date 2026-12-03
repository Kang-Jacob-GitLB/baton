package server_test

import (
	"strings"
	"testing"
	"time"

	"baton/internal/store"
)

// 새로고침 복원: GET /admin/me 는 쿠키만으로 200(csrf 를 돌려준다). 다른 admin/* 는 X-Admin-CSRF 가 계속 필수다.
func TestAdminMeCookieOnly(t *testing.T) {
	e, ac, _ := adminEnv(t)
	x := e.c(creq{method: "GET", path: "/console/api/admin/me", acookie: ac.cookie})
	if x.status != 200 || x.body["admin_id"] != "boss" || x.body["csrf"] != ac.csrf {
		t.Fatalf("쿠키만으로 admin/me = %d %s", x.status, x.raw)
	}
	if x := e.c(creq{method: "GET", path: "/console/api/admin/persons", acookie: ac.cookie}); x.status != 403 {
		t.Fatalf("CSRF 없는 admin/persons = %d", x.status)
	}
	if x := e.c(creq{method: "POST", path: "/console/api/admin/logout", acookie: ac.cookie}); x.status != 403 {
		t.Fatalf("CSRF 없는 admin/logout = %d", x.status)
	}
	if x := e.c(creq{method: "GET", path: "/console/api/admin/me"}); x.status != 401 {
		t.Fatalf("쿠키 없는 admin/me = %d", x.status)
	}
}

// 남은 관리자 토큰으로는 /v1 인증이 401 이다.
func TestAdminTokenRejectedOnV1(t *testing.T) {
	e, _, _ := adminEnv(t)
	tok := e.mustToken("frank")
	if r := e.do("GET", "/v1/directory", tok, "", nil); r.status != 200 {
		t.Fatalf("일반 사람 토큰 = %d", r.status)
	}
	e.setAdmin("frank", true)
	if r := e.do("GET", "/v1/directory", tok, "", nil); r.status != 401 {
		t.Fatalf("관리자 토큰 = %d %v", r.status, r.body)
	}
}

// setup 으로 비밀번호를 정한 직후 24시간은 token/reissue 가 403 reissue_cooldown 이다. 지나면 허용되고, 가입 초대로 정한 비밀번호엔 적용하지 않는다.
func TestReissueCooldownAfterSetup(t *testing.T) {
	e, _, _ := adminEnv(t)
	tok := e.mustToken("frank")
	x := e.c(creq{method: "POST", path: "/console/api/login/setup", body: map[string]any{"id": "frank", "token": tok, "password": newPW}})
	if x.status != 200 || x.cookie == nil {
		t.Fatalf("setup = %d %s", x.status, x.raw)
	}
	cs := csess{"frank", x.cookie.Value, x.body["csrf"].(string)}
	r := e.post(cs, "/console/api/token/reissue", map[string]any{"password": newPW})
	if r.status != 403 || r.body["error"] != "reissue_cooldown" {
		t.Fatalf("setup 직후 reissue = %d %s", r.status, r.raw)
	}
	// 비밀번호를 바꿔도 지연은 풀리지 않는다.
	if c := e.post(cs, "/console/api/password/change", map[string]any{"current": newPW, "new": "yet-another-pass"}); c.status != 204 {
		t.Fatalf("change = %d %s", c.status, c.raw)
	}
	if r := e.post(cs, "/console/api/token/reissue", map[string]any{"password": "yet-another-pass"}); r.status != 403 || r.body["error"] != "reissue_cooldown" {
		t.Fatalf("change 뒤 reissue = %d %s", r.status, r.raw)
	}
	e.clock.Advance(store.SetupCooldown + time.Hour)
	l := e.login("frank", "yet-another-pass")
	if l.status != 200 {
		t.Fatalf("login = %d %s", l.status, l.raw)
	}
	cs = csess{"frank", l.cookie.Value, l.body["csrf"].(string)}
	if r := e.post(cs, "/console/api/token/reissue", map[string]any{"password": "yet-another-pass"}); r.status != 200 {
		t.Fatalf("지연 뒤 reissue = %d %s", r.status, r.raw)
	}

	// 가입 초대로 정한 비밀번호는 지연이 없다.
	code := e.newInvite("grace", store.InviteJoin)
	rd := e.c(creq{method: "POST", path: "/console/api/invite/redeem", body: map[string]any{"code": code, "id": "grace", "password": newPW}})
	if rd.status != 200 || rd.cookie == nil {
		t.Fatalf("redeem = %d %s", rd.status, rd.raw)
	}
	ms := csess{"grace", rd.cookie.Value, rd.body["csrf"].(string)}
	if r := e.post(ms, "/console/api/token/reissue", map[string]any{"password": newPW}); r.status != 200 {
		t.Fatalf("초대 가입 직후 reissue = %d %s", r.status, r.raw)
	}
}

// 감사 탐지: 존재하는 아이디의 로그인 실패는 detail 에 id 가 있고, 없는 아이디는 없다.
func TestLoginFailAuditCarriesExistingID(t *testing.T) {
	e, _, _ := adminEnv(t)
	e.login("ghostly", "wrong-password-x")
	if e.hasAudit(`"id":"ghostly"`) || !e.hasAudit("console.login_fail") {
		t.Fatalf("없는 아이디 감사 = %v", e.auditActions())
	}
	e.login("frank", "wrong-password-x")
	if !e.hasAudit(`console.login_fail {"id":"frank"}`) {
		t.Fatalf("존재하는 아이디 감사 = %v", e.auditActions())
	}
	// 다른 아이디의 실패는 1분 묶음에 가려지지 않는다.
	e.login("grace", "wrong-password-x")
	if !e.hasAudit(`console.login_fail {"id":"grace"}`) {
		t.Fatalf("아이디별 묶음 = %v", e.auditActions())
	}
	r := e.c(creq{method: "POST", path: "/console/api/admin/login", body: map[string]any{"id": "boss", "password": "wrong-password-x"}})
	if r.status != 401 || !e.hasAudit(`admin.login_fail {"id":"boss"}`) {
		t.Fatalf("admin.login_fail = %d %v", r.status, e.auditActions())
	}
}

// 초대 코드는 유효한데 아이디만 다르면 wrong_id, 코드는 소모되지 않고 같은 코드로 올바른 아이디가 가입한다.
func TestWrongIDKeepsCodeAndAllowsRetry(t *testing.T) {
	e, _, _ := adminEnv(t)
	code := e.newInvite("frank", store.InviteJoin)
	r := e.c(creq{method: "POST", path: "/console/api/invite/redeem", body: map[string]any{"code": code, "id": "grace", "password": newPW}})
	if r.status != 400 || r.body["error"] != "wrong_id" || !strings.Contains(string(r.raw), "초대받은 아이디와 다르다") {
		t.Fatalf("wrong_id = %d %s", r.status, r.raw)
	}
	if r := e.c(creq{method: "POST", path: "/console/api/invite/redeem", body: map[string]any{"code": "bti_" + strings.Repeat("N", 43), "id": "frank", "password": newPW}}); r.status != 400 || r.body["error"] != "invite_invalid" {
		t.Fatalf("없는 코드 = %d %s", r.status, r.raw)
	}
	if r := e.c(creq{method: "POST", path: "/console/api/invite/redeem", body: map[string]any{"code": code, "id": "frank", "password": newPW}}); r.status != 200 {
		t.Fatalf("올바른 아이디 재시도 = %d %s", r.status, r.raw)
	}
}
