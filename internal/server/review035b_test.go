package server_test

import (
	"fmt"
	"testing"
	"time"

	"baton/internal/store"
)

// 비활성 사람에게는 정식 세션 이름으로도 보낼 수 없다(404 person_disabled). 콘솔 답장은 비활성 수신자를 빼고 skipped 로 알린다.
func TestDisabledRecipientCanonicalNameAndReplySkipped(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	ft, ct, dt := e.person("frank"), e.person("carol"), e.person("dana")
	fs := e.register(ft, "f1", "ws01", "web")
	cs := e.register(ct, "c1", "ws02", "web")
	ds := e.register(dt, "d1", "ws03", "web")
	m := e.send(fs, map[string]any{"to": []string{cs.name, ds.name}, "subject": "s", "text": "hi"})
	if m.status != 201 {
		t.Fatalf("발송 = %d %v", m.status, m.body)
	}
	id := m.body["id"].(string)
	if err := e.db.Update(func(tx *store.Tx) error { _, err := tx.DisablePerson("carol"); return err }); err != nil {
		t.Fatal(err)
	}
	if y := e.send(fs, map[string]any{"to": []string{cs.name}, "subject": "s", "text": "x"}); y.status != 404 || y.body["error"] != "person_disabled" {
		t.Fatalf("정식 이름 발송 = %d %v", y.status, y.body)
	}
	fc := e.consoleLogin(ft, "frank")
	y := e.post(fc, "/console/api/messages/"+id+"/reply", map[string]any{"text": "다시"})
	if y.status != 201 && y.status != 200 {
		t.Fatalf("부분 답장 = %d %s", y.status, y.raw)
	}
	if sk, _ := y.body["skipped"].([]any); len(sk) != 1 || fmt.Sprint(sk[0]) != cs.name {
		t.Fatalf("skipped = %v", y.body["skipped"])
	}
	if err := e.db.Update(func(tx *store.Tx) error { _, err := tx.DisablePerson("dana"); return err }); err != nil {
		t.Fatal(err)
	}
	if y := e.post(fc, "/console/api/messages/"+id+"/reply", map[string]any{"text": "또"}); y.status != 404 || y.body["error"] != "person_disabled" {
		t.Fatalf("전원 비활성 = %d %s", y.status, y.raw)
	}
}

// 발급하지 못한 토큰 추가(상한 409)는 시간당 발급 한도를 소모하지 않는다.
func TestTokenAddFailureDoesNotConsumeLimit(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	tok := e.person("frank")
	cs := e.consoleLogin(tok, "frank")
	var last map[string]any
	for i := 0; i < store.MaxActiveTokens-1; i++ {
		e.clock.Advance(time.Hour + time.Minute) // 한도 창(1시간)을 넘겨 가며 상한까지 채운다
		x := e.post(cs, "/console/api/tokens", map[string]any{"password": testPassword})
		if x.status != 201 {
			t.Fatalf("%d번째 추가 = %d %s", i, x.status, x.raw)
		}
		last = x.body
	}
	for i := 0; i < 5; i++ { // 상한 409 를 한도(3회)보다 많이 맞아도
		if x := e.post(cs, "/console/api/tokens", map[string]any{"password": testPassword}); x.status != 409 {
			t.Fatalf("상한 %d = %d %s", i, x.status, x.raw)
		}
	}
	if y := e.post(cs, "/console/api/tokens/revoke", map[string]any{"id": last["id"]}); y.status != 200 {
		t.Fatalf("회수 = %d", y.status)
	}
	if x := e.post(cs, "/console/api/tokens", map[string]any{"password": testPassword}); x.status != 201 {
		t.Fatalf("409 가 한도를 소모했다: %d %s", x.status, x.raw)
	}
}

// 관리자로 바뀐 사람의 옛 토큰은 401 이고, 그 요청이 토큰 만료를 연장하지 않는다.
func TestRejectedTokenIsNotTouched(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	tok := e.person("frank")
	exp := func() (x time.Time) {
		e.db.View(func(tx *store.Tx) error {
			l, _ := tx.ListTokens("frank")
			x = l[0].Expires
			return nil
		})
		return
	}
	before := exp()
	if err := e.db.Update(func(tx *store.Tx) error { return tx.SetPersonAdmin("frank", true) }); err != nil {
		t.Fatal(err)
	}
	e.clock.Advance(3 * 24 * time.Hour)
	if y := e.do("GET", "/v1/directory", tok, "", nil); y.status != 401 {
		t.Fatalf("관리자 옛 토큰 = %d", y.status)
	}
	if got := exp(); !got.Equal(before) {
		t.Fatalf("거부된 토큰의 만료가 연장됐다: %v -> %v", before, got)
	}
}

// disable 은 raw SQL 로 직접 켠다(DisablePerson 은 토큰·초대를 먼저 회수해, 스토어·핸들러의 마지막 방어선에는 닿지 못한다).
func (e *env) rawDisable(id string) {
	e.t.Helper()
	if _, err := e.rawDB().Exec(`UPDATE persons SET disabled=1 WHERE id=?`, id); err != nil {
		e.t.Fatal(err)
	}
}

// 비활성 사람이 활성 토큰으로 login/setup 을 해도 500 이 아니라 다른 실패와 같은 401 이다.
func TestSetupDisabledIs401(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	tok := e.person("frank")
	e.rawDisable("frank")
	x := e.c(creq{method: "POST", path: "/console/api/login/setup", body: map[string]any{"id": "frank", "token": tok, "password": "brand-new-passw0rd"}})
	if x.status != 401 || x.body["error"] != "invalid_credentials" {
		t.Fatalf("setup = %d %s", x.status, x.raw)
	}
}

// 비활성 사람의 초대는 peek·redeem·reset 모두 400 invite_invalid 이고 코드를 소모하지 않는다.
func TestInviteDisabledPersonRejected(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	e.person("frank")
	join, reset := e.newInvite("frank", store.InviteJoin), e.newInvite("frank", store.InviteReset)
	e.rawDisable("frank")
	for _, c := range []struct {
		path string
		body map[string]any
		code string
	}{
		{"/console/api/invite/peek", map[string]any{"code": join}, join},
		{"/console/api/invite/redeem", map[string]any{"code": join, "id": "frank", "password": "brand-new-passw0rd"}, join},
		{"/console/api/invite/reset", map[string]any{"code": reset, "id": "frank", "password": "brand-new-passw0rd"}, reset},
	} {
		x := e.c(creq{method: "POST", path: c.path, body: c.body})
		if x.status != 400 || x.body["error"] != "invite_invalid" {
			t.Errorf("%s = %d %s", c.path, x.status, x.raw)
		}
		if r := e.inviteState(c.code); r != "" {
			t.Errorf("%s 가 초대를 소모했다: %s", c.path, r)
		}
	}
}

// 관리자가 비활성이 되면 열린 관리 세션과 관리 로그인이 모두 막힌다.
func TestAdminDisabledBlocked(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	ac := e.adminLogin("boss")
	if x := e.aget(ac, "/console/api/admin/persons"); x.status != 200 {
		t.Fatalf("준비 = %d", x.status)
	}
	e.rawDisable("boss")
	if x := e.aget(ac, "/console/api/admin/persons"); x.status != 401 {
		t.Fatalf("비활성 관리자의 열린 세션 = %d", x.status)
	}
	x := e.c(creq{method: "POST", path: "/console/api/admin/login", body: map[string]any{"id": "boss", "password": testPassword}})
	if x.status != 401 {
		t.Fatalf("비활성 관리자 로그인 = %d %s", x.status, x.raw)
	}
}
