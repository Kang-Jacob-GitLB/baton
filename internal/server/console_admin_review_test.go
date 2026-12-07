package server_test

import (
	"encoding/json"
	"strings"
	"testing"

	"baton/internal/store"
)

// 관리자 id 는 Claude 세션을 등록할 수 없다(옛 토큰이 남아 있어도 /v1 인증에서 401, 세션 없음).
func TestAdminCannotRegisterAgent(t *testing.T) {
	e, _, _ := adminEnv(t)
	e.setAdmin("frank", true) // 토큰이 남은 옛 관리자 상태(방어 경로)
	jt, mt := e.mustToken("frank"), e.mustToken("grace")
	for i := 0; i < 3; i++ {
		r := e.do("POST", "/v1/sessions/register", jt, "", map[string]any{"claude_session_id": "c1", "host": "h", "project_name": "p"})
		if r.status != 401 || r.body["error"] != "unauthorized" { // 남은 관리자 토큰은 /v1 에서 거부된다
			t.Fatalf("관리자 register = %d %v", r.status, r.body)
		}
	}
	var live int
	e.db.View(func(tx *store.Tx) error { l, _ := tx.LiveSessions("frank", "", ""); live = len(l); return nil })
	if live != 0 {
		t.Fatalf("관리자 세션 = %d", live)
	}
	if e.hasAudit("session.register {") {
		t.Fatalf("감사 = %v", e.auditActions())
	}
	// 일반 사람은 그대로 등록되고, 관리자에게는 메시지를 보낼 수 없다(받을 세션이 없다).
	m := e.register(mt, "m1", "h", "p")
	if r := e.send(m, map[string]any{"to": []string{"frank.h.p"}}); r.status == 200 {
		t.Fatalf("관리자에게 발송 = %d %v", r.status, r.body)
	}
}

// 관리자 계정 관리는 CLI 전용이다: 웹 관리자가 다른 관리자를 대상으로 하면 초대·재설정·폐기·tokens/revoke 모두 403 target_admin.
func TestConsoleAdminTargetAdminForbidden(t *testing.T) {
	e, ac, _ := adminEnv(t)
	e.person("carol")
	e.setAdmin("carol", true)
	for _, c := range []struct {
		path string
		body any
	}{
		{"/console/api/admin/persons/carol/invite", map[string]any{}},
		{"/console/api/admin/persons/carol/reset", map[string]any{}},
		{"/console/api/admin/persons/carol/invite/revoke", map[string]any{}},
		{"/console/api/admin/persons/carol/tokens/revoke", map[string]any{"confirm": "carol"}},
		{"/console/api/admin/persons/boss/invite", map[string]any{}}, // 자기 자신도 관리자
		{"/console/api/admin/persons/boss/reset", map[string]any{}},
	} {
		if r := e.apost(ac, c.path, c.body); r.status != 403 || r.body["error"] != "target_admin" {
			t.Fatalf("%s = %d %s", c.path, r.status, r.raw)
		}
	}
	var tokens int
	e.rawDB().QueryRow(`SELECT COUNT(*) FROM tokens WHERE person='carol' AND revoked=0`).Scan(&tokens)
	if tokens != 1 {
		t.Fatalf("carol 토큰 = %d", tokens)
	}
	if e.hasAudit("token.revoke") || e.hasAudit("invite.revoke") || e.hasAudit("invite.create") {
		t.Fatal("거부된 요청이 실행됐다")
	}
	if r := e.aget(ac, "/console/api/admin/persons"); r.status != 200 { // 읽기는 된다
		t.Fatalf("목록 = %d", r.status)
	}
}

// 웹은 cli·system·anonymous 를 400 으로 거부하고 admin 은 id 로 쓸 수 있다.
func TestConsoleAdminReservedIDs(t *testing.T) {
	e, ac, _ := adminEnv(t)
	for _, id := range []string{"cli", "system", "anonymous"} {
		if r := e.apost(ac, "/console/api/admin/persons", map[string]any{"id": id}); r.status != 400 || r.body["error"] != "invalid_request" {
			t.Fatalf("%s = %d %s", id, r.status, r.raw)
		}
	}
	if r := e.apost(ac, "/console/api/admin/persons", map[string]any{"id": "admin"}); r.status != 201 {
		t.Fatalf("admin id = %d %s", r.status, r.raw)
	}
}

// 알 수 없는 필드는 admin(null 포함)·is_admin 모두 400 이고 사람을 만들지 않는다.
func TestConsoleAdminAddPersonUnknownFields(t *testing.T) {
	e, ac, _ := adminEnv(t)
	for _, body := range []string{
		`{"id":"dave","admin":true}`, `{"id":"dave","admin":false}`, `{"id":"dave","admin":null}`,
		`{"id":"dave","is_admin":true}`, `{"id":"dave","is_admin":null}`, `{"id":"dave","x":1}`,
	} {
		r := e.c(creq{method: "POST", path: "/console/api/admin/persons", acookie: ac.cookie, acsrf: ac.csrf, body: json.RawMessage(body)})
		if r.status != 400 || r.body["error"] != "invalid_request" {
			t.Fatalf("%s = %d %s", body, r.status, r.raw)
		}
	}
	var exists bool
	e.db.View(func(tx *store.Tx) (err error) { exists, err = tx.PersonExists("dave"); return })
	if exists {
		t.Fatal("dave 가 만들어졌다")
	}
}

// 관리 세션이 없는 관리 API 시도는 401 이고 사람 id 로 admin.denied 감사를 만들지 않는다(관리 세션이 있는데 권한이 회수된 경우만 세션이 지워진다).
func TestConsoleAdminDemotedSessionDropped(t *testing.T) {
	e, ac, _ := adminEnv(t)
	e.setAdmin("boss", false)
	if r := e.aget(ac, "/console/api/admin/persons"); r.status != 401 {
		t.Fatalf("강등 직후 = %d", r.status)
	}
	var n int
	e.rawDB().QueryRow(`SELECT COUNT(*) FROM admin_sessions WHERE person='boss'`).Scan(&n)
	if n != 0 {
		t.Fatalf("관리 세션 행 %d", n)
	}
}

// redeem 감사 detail 에 초대 발급 주체와 발급 시각이 남는다.
func TestConsoleRedeemAuditHasInviteOrigin(t *testing.T) {
	e, ac, _ := adminEnv(t)
	r := e.apost(ac, "/console/api/admin/persons", map[string]any{"id": "carol"})
	code := r.body["invite_url"].(string)
	code = code[strings.Index(code, "#")+1:]
	if x := e.c(creq{method: "POST", path: "/console/api/invite/redeem", body: map[string]any{"code": code, "id": "carol", "password": testPassword}}); x.status != 200 {
		t.Fatalf("redeem = %d %s", x.status, x.raw)
	}
	var detail string
	e.db.View(func(tx *store.Tx) error {
		rows, _ := tx.ListAudit(50)
		for _, a := range rows {
			if a.Action == "invite.redeem" {
				detail = a.Detail
			}
		}
		return nil
	})
	if !strings.Contains(detail, `"invite_created_by":"boss"`) || !strings.Contains(detail, `"invite_created_at":"20`) {
		t.Fatalf("redeem 감사 = %s", detail)
	}
}

// 비당사자도 봉투(본문 text 없음)를 볼 수 있다. 읽음 표시도 감사도 없다.
func TestConsoleEnvelopeNonParty(t *testing.T) {
	e, a, b, _, _, cc := consoleTrio(t)
	r := e.send(a, map[string]any{"to": []string{b.name}, "text": "비밀 본문", "subject": "제목"})
	id := r.body["id"].(string)
	before := len(e.auditActions())
	x := e.get(cc, "/console/api/envelopes/"+id)
	if x.status != 200 || x.body["id"] != id || x.body["subject"] != "제목" || x.body["party"] != false {
		t.Fatalf("envelope = %d %s", x.status, x.raw)
	}
	if _, ok := x.body["text"]; ok || strings.Contains(string(x.raw), "비밀 본문") {
		t.Fatalf("본문 노출: %s", x.raw)
	}
	if rc, _ := x.body["recipients"].([]any); len(rc) != 1 {
		t.Fatalf("recipients = %s", x.raw)
	}
	if len(e.auditActions()) != before {
		t.Fatal("감사가 남았다")
	}
	var read int64
	e.rawDB().QueryRow(`SELECT COUNT(*) FROM recipients WHERE read_at<>0`).Scan(&read)
	if read != 0 {
		t.Fatal("읽음이 표시됐다")
	}
	if x := e.get(cc, "/console/api/envelopes/nope"); x.status != 404 {
		t.Fatalf("없는 id = %d", x.status)
	}
}
