package server_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"baton/internal/store"
)

// PC별 토큰: 목록(평문·해시 없음)·추가(상한 5, 라벨, 비밀번호 확인)·개별 회수(다른 토큰은 유지).
func TestConsoleTokensAddListRevoke(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	tok := e.person("frank")
	cs := e.consoleLogin(tok, "frank")

	r := e.get(cs, "/console/api/tokens")
	list := r.body["tokens"].([]any)
	if r.status != 200 || len(list) != 1 || r.body["max"].(float64) != 5 {
		t.Fatalf("목록 = %d %s", r.status, r.raw)
	}
	if strings.Contains(string(r.raw), tok) || strings.Contains(string(r.raw), store.HashToken(tok)) {
		t.Fatalf("목록에 평문·해시가 있다: %s", r.raw)
	}
	// 비밀번호가 틀리면 401, 라벨 규칙 위반은 400.
	if x := e.post(cs, "/console/api/tokens", map[string]any{"password": "wrong-wrong-wrong", "label": "a"}); x.status != 401 {
		t.Fatalf("틀린 비밀번호 = %d %s", x.status, x.raw)
	}
	if x := e.post(cs, "/console/api/tokens", map[string]any{"password": testPassword, "label": strings.Repeat("가", 41)}); x.status != 400 || x.body["error"] != "invalid_label" {
		t.Fatalf("긴 라벨 = %d %s", x.status, x.raw)
	}
	// 추가 발급: 기존 토큰은 그대로 유효하다.
	x := e.post(cs, "/console/api/tokens", map[string]any{"password": testPassword, "label": "집 PC"})
	if x.status != 201 || x.body["label"] != "집 PC" {
		t.Fatalf("추가 = %d %s", x.status, x.raw)
	}
	t2 := x.body["token"].(string)
	if y := e.do("GET", "/v1/directory", tok, "", nil); y.status != 200 {
		t.Fatalf("기존 토큰 = %d", y.status)
	}
	if y := e.do("GET", "/v1/directory", t2, "", nil); y.status != 200 {
		t.Fatalf("새 토큰 = %d", y.status)
	}
	r = e.get(cs, "/console/api/tokens")
	list = r.body["tokens"].([]any)
	if len(list) != 2 || list[0].(map[string]any)["label"] != "집 PC" {
		t.Fatalf("목록 = %s", r.raw)
	}
	if strings.Contains(string(r.raw), t2) {
		t.Fatalf("목록에 평문이 있다: %s", r.raw)
	}
	// 재발급 3회/시간 한도와 합산되므로 상한 시험은 시계를 밀어 가며 채운다.
	for i := 0; i < 3; i++ {
		e.clock.Advance(time.Hour + time.Minute)
		if y := e.post(cs, "/console/api/tokens", map[string]any{"password": testPassword}); y.status != 201 {
			t.Fatalf("%d번째 추가 = %d %s", i+3, y.status, y.raw)
		}
	}
	e.clock.Advance(time.Hour + time.Minute)
	if y := e.post(cs, "/console/api/tokens", map[string]any{"password": testPassword}); y.status != 409 || y.body["error"] != "too_many_tokens" {
		t.Fatalf("상한 = %d %s", y.status, y.raw)
	}
	// 개별 회수: 그 토큰만 죽는다. 남의 id·없는 id 는 404.
	id := x.body["id"].(string)
	if y := e.post(cs, "/console/api/tokens/revoke", map[string]any{"id": "btk_grace_abcdef"}); y.status != 404 || y.body["error"] != "token_not_found" {
		t.Fatalf("없는 id = %d %s", y.status, y.raw)
	}
	if y := e.post(cs, "/console/api/tokens/revoke", map[string]any{"id": id}); y.status != 200 || y.body["revoked"].(float64) != 1 {
		t.Fatalf("회수 = %d %s", y.status, y.raw)
	}
	if y := e.do("GET", "/v1/directory", t2, "", nil); y.status != 401 {
		t.Fatalf("회수한 토큰 = %d", y.status)
	}
	if y := e.do("GET", "/v1/directory", tok, "", nil); y.status != 200 {
		t.Fatalf("다른 토큰이 죽었다 = %d", y.status)
	}
	if y := e.post(cs, "/console/api/tokens/revoke", map[string]any{"id": id}); y.status != 404 {
		t.Fatalf("이미 회수 = %d", y.status)
	}
	if !e.hasAudit(`"scope":"one"`) || !e.hasAudit(`"label":"집 PC"`) {
		t.Fatalf("감사: %v", e.auditActions())
	}
}

// 쓰는 동안은 만료되지 않고(마지막 사용 후 180일), 안 쓰면 만료돼도 비밀번호 로그인은 된다.
func TestTokenSlidingExpiryAndPasswordLoginWithoutToken(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	tok := e.person("frank")
	e.setPW("frank")
	for i := 0; i < 3; i++ { // 100일 간격으로 3번 쓰면 300일이 지나도 유효하다(180일 슬라이딩)
		e.clock.Advance(100 * 24 * time.Hour)
		if y := e.do("GET", "/v1/directory", tok, "", nil); y.status != 200 {
			t.Fatalf("%d번째 사용 = %d", i, y.status)
		}
	}
	e.clock.Advance(100 * 24 * time.Hour) // 발급 400일: 계속 써도 절대 수명(365일)을 넘기지 못한다
	if y := e.do("GET", "/v1/directory", tok, "", nil); y.status != 401 {
		t.Fatalf("발급 365일 초과 = %d", y.status)
	}
	r := e.c(creq{method: "POST", path: "/console/api/login", body: map[string]any{"id": "frank", "password": testPassword}})
	if r.status != 200 {
		t.Fatalf("토큰 없이 로그인 = %d %s", r.status, r.raw)
	}
	cs := csess{"frank", r.cookie.Value, r.body["csrf"].(string)}
	if x := e.post(cs, "/console/api/tokens", map[string]any{"password": testPassword, "label": "새 PC"}); x.status != 201 {
		t.Fatalf("만료 뒤 새 토큰 = %d %s", x.status, x.raw)
	}
}

// 활성 토큰이 없는 사람은 재설정 링크만으로 비밀번호를 바꿀 수 있고, 있는 사람이 토큰을 생략하면 401 이다.
func TestResetLinkOnlyWhenNoActiveToken(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	tok := e.person("frank")
	rs := func(code, token string) cresp {
		return e.c(creq{method: "POST", path: "/console/api/invite/reset", body: map[string]any{"code": code, "id": "frank", "token": token, "password": "another-long-pass"}})
	}
	code := e.newInvite("frank", store.InviteReset)
	if x := rs(code, ""); x.status != 401 || e.inviteState(code) != "" {
		t.Fatalf("토큰 있는 사람이 생략 = %d %s", x.status, x.raw)
	}
	e.clock.Advance(181 * 24 * time.Hour) // 토큰 만료
	code = e.newInvite("frank", store.InviteReset)
	x := rs(code, "")
	if x.status != 200 || x.cookie == nil {
		t.Fatalf("링크만 = %d %s", x.status, x.raw)
	}
	_ = tok
	if !e.hasAudit(`"link_only":true`) {
		t.Fatalf("감사: %v", e.auditActions())
	}
}

// 비활성화(퇴사): 토큰·콘솔 세션·초대·비밀번호가 사라지고, 발송 대상·로그인·초대가 막히며, 팀 목록에서 빠진다. enable 은 토큰을 되살리지 않는다.
func TestAdminDisableEnable(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	ac := e.adminLogin("boss")
	ct, gt := e.person("carol"), e.person("grace")
	cc := e.consoleLogin(ct, "carol")
	s := e.register(ct, "c1", "ws01", "web")
	g := e.register(gt, "g1", "ws02", "web")
	inv := e.apost(ac, "/console/api/admin/persons/carol/invite", map[string]any{})
	if inv.status != 200 || inv.body["active_tokens"].(float64) != 1 || inv.body["password_set"] != true {
		t.Fatalf("재초대 경고 필드 = %d %s", inv.status, inv.raw)
	}
	if x := e.apost(ac, "/console/api/admin/persons/carol/disable", map[string]any{"confirm": "nope"}); x.status != 400 || x.body["error"] != "confirm_mismatch" {
		t.Fatalf("confirm = %d %s", x.status, x.raw)
	}
	x := e.apost(ac, "/console/api/admin/persons/carol/disable", map[string]any{"confirm": "carol"})
	if x.status != 200 || x.body["revoked"].(float64) != 1 || x.body["invites_revoked"].(float64) != 1 || x.body["ended_sessions"].(float64) < 1 {
		t.Fatalf("disable = %d %s", x.status, x.raw)
	}
	if y := e.do("GET", "/v1/directory", ct, "", nil); y.status != 401 {
		t.Fatalf("/v1 = %d", y.status)
	}
	if y := e.get(cc, "/console/api/me"); y.status != 401 {
		t.Fatalf("콘솔 = %d", y.status)
	}
	if y := e.c(creq{method: "POST", path: "/console/api/login", body: map[string]any{"id": "carol", "password": testPassword}}); y.status != 401 {
		t.Fatalf("로그인 = %d", y.status)
	}
	if y := e.send(g, map[string]any{"to": []string{"carol"}}); y.status != 404 {
		t.Fatalf("사람 앞 발송 = %d %v", y.status, y.body)
	}
	if y := e.send(g, map[string]any{"to": []string{"carol.console"}}); y.status != 404 {
		t.Fatalf("콘솔 수신함 발송 = %d %v", y.status, y.body)
	}
	_ = s
	if y := e.apost(ac, "/console/api/admin/persons/carol/invite", map[string]any{}); y.status != 409 || y.body["error"] != "person_disabled" {
		t.Fatalf("비활성에 초대 = %d %s", y.status, y.raw)
	}
	if y := e.aget(ac, "/console/api/admin/persons"); !strings.Contains(string(y.raw), `"disabled":true`) {
		t.Fatalf("목록에 disabled 가 없다: %s", y.raw)
	}
	cg := e.consoleLogin(gt, "grace")
	if y := e.get(cg, "/console/api/team/summary"); strings.Contains(string(y.raw), `"carol"`) {
		t.Fatalf("팀 현황에 퇴사자: %s", y.raw)
	}
	if y := e.do("GET", "/v1/directory", gt, "", nil); y.status == 200 && strings.Contains(fmt.Sprint(y.body), "carol") {
		t.Fatalf("디렉터리에 퇴사자")
	}
	// 멱등, 관리자·자기 자신 불가.
	if y := e.apost(ac, "/console/api/admin/persons/carol/disable", map[string]any{"confirm": "carol"}); y.status != 200 {
		t.Fatalf("재실행 = %d", y.status)
	}
	if y := e.apost(ac, "/console/api/admin/persons/boss/disable", map[string]any{"confirm": "boss"}); y.status != 400 && y.status != 403 {
		t.Fatalf("자기 자신 = %d", y.status)
	}
	// enable: 토큰은 되살아나지 않는다.
	if y := e.apost(ac, "/console/api/admin/persons/carol/enable", map[string]any{}); y.status != 200 || y.body["enabled"] != true {
		t.Fatalf("enable = %d %s", y.status, y.raw)
	}
	if y := e.do("GET", "/v1/directory", ct, "", nil); y.status != 401 {
		t.Fatalf("enable 뒤 옛 토큰 = %d", y.status)
	}
	if y := e.apost(ac, "/console/api/admin/persons/carol/invite", map[string]any{}); y.status != 200 || y.body["active_tokens"].(float64) != 0 {
		t.Fatalf("enable 뒤 초대 = %d %s", y.status, y.raw)
	}
	if !e.hasAudit("person.disable") || !e.hasAudit("person.enable") {
		t.Fatalf("감사: %v", e.auditActions())
	}
}

// 비밀번호 변경의 revoke_tokens: 기본은 토큰 전부 회수, false 면 유지. 토큰 추가 발급은 살아 있는 세션에 알린다. 목록에 last_ip.
func TestPasswordChangeRevokeTokensAndIssueNotice(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	tok := e.person("frank")
	cs := e.consoleLogin(tok, "frank")
	s := e.register(tok, "f1", "ws01", "web")
	x := e.post(cs, "/console/api/tokens", map[string]any{"password": testPassword, "label": "몰래"})
	if x.status != 201 {
		t.Fatalf("추가 = %d %s", x.status, x.raw)
	}
	found := false
	for _, m := range e.inbox(s) {
		if strings.Contains(fmt.Sprint(m), "토큰 발급") {
			found = true
		}
	}
	if !found {
		t.Fatal("토큰 추가 발급 알림 메시지가 세션에 없다")
	}
	e.do("GET", "/v1/directory", tok, "", nil) // last_ip 기록
	if l := e.get(cs, "/console/api/tokens"); !strings.Contains(string(l.raw), `"last_ip":"127.0.0.1"`) {
		t.Fatalf("last_ip 없음: %s", l.raw)
	}
	keep := false
	if c := e.post(cs, "/console/api/password/change", map[string]any{"current": testPassword, "new": "brand-new-passw0rd", "revoke_tokens": keep}); c.status != 200 || c.body["tokens_revoked"].(float64) != 0 {
		t.Fatalf("revoke_tokens=false = %d %s", c.status, c.raw)
	}
	if y := e.do("GET", "/v1/directory", tok, "", nil); y.status != 200 {
		t.Fatalf("유지돼야 한다: %d", y.status)
	}
	if c := e.post(cs, "/console/api/password/change", map[string]any{"current": "brand-new-passw0rd", "new": "another-new-passw0rd"}); c.status != 200 || c.body["tokens_revoked"].(float64) != 2 {
		t.Fatalf("기본 = %d %s", c.status, c.raw)
	}
	if y := e.do("GET", "/v1/directory", x.body["token"].(string), "", nil); y.status != 401 {
		t.Fatalf("추가 토큰이 남았다: %d", y.status)
	}
}

// 링크만으로 재설정하면 setup 과 같은 24시간 토큰 발급 지연이 걸린다.
func TestResetLinkOnlyAppliesIssueCooldown(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	e.person("frank")
	e.clock.Advance(181 * 24 * time.Hour)
	code := e.newInvite("frank", store.InviteReset)
	r := e.c(creq{method: "POST", path: "/console/api/invite/reset", body: map[string]any{"code": code, "id": "frank", "password": "another-long-pass"}})
	if r.status != 200 {
		t.Fatalf("reset = %d %s", r.status, r.raw)
	}
	cs := csess{"frank", r.cookie.Value, r.body["csrf"].(string)}
	if x := e.post(cs, "/console/api/tokens", map[string]any{"password": "another-long-pass"}); x.status != 403 || x.body["error"] != "reissue_cooldown" {
		t.Fatalf("토큰 발급 지연 = %d %s", x.status, x.raw)
	}
}

// 비활성화된 사람에게는 스토어 단에서 토큰·초대·비밀번호를 만들 수 없다.
func TestDisabledPersonStoreGuards(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	e.person("frank")
	err := e.db.Update(func(tx *store.Tx) error {
		if _, err := tx.DisablePerson("frank"); err != nil {
			return err
		}
		if _, err := tx.IssueToken("frank"); !errors.Is(err, store.ErrPersonDisabled) {
			t.Errorf("IssueToken = %v", err)
		}
		if _, err := tx.CreateInvite("frank", "cli"); !errors.Is(err, store.ErrPersonDisabled) {
			t.Errorf("CreateInvite = %v", err)
		}
		if err := tx.SetPassword("frank", "x"); !errors.Is(err, store.ErrPersonDisabled) {
			t.Errorf("SetPassword = %v", err)
		}
		return tx.SetPassword("frank", "") // 지우는 것은 된다
	})
	if err != nil {
		t.Fatal(err)
	}
}
