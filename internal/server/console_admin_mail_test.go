package server_test

import (
	"testing"
	"time"
)

// system 메시지 봉투는 수신자만 볼 수 있다(team 목록이 system 을 빼는 정책과 일치).
func TestConsoleEnvelopeSystemPartyOnly(t *testing.T) {
	e, a, b, jc, mc, _ := consoleTrio(t)
	e.send(a, map[string]any{"to": []string{b.name}, "ttl_seconds": 60})
	e.clock.Advance(2 * time.Minute)
	e.srv.Sweep()
	var sysID string
	for _, m := range e.inbox(a) {
		if mm := m.(map[string]any); mm["kind"] == "system" {
			sysID = mm["id"].(string)
		}
	}
	if sysID == "" {
		t.Fatal("system 메시지 없음")
	}
	if r := e.get(jc, "/console/api/envelopes/"+sysID); r.status != 200 || r.body["party"] != true {
		t.Fatalf("수신자 = %d %s", r.status, r.raw)
	}
	if r := e.get(mc, "/console/api/envelopes/"+sysID); r.status != 404 || r.body["error"] != "not_found" {
		t.Fatalf("비수신자 = %d %s", r.status, r.raw)
	}
}

// 관리자는 콘솔에서 메시지 답장·ack 가 불가하다(403 admin_no_mail). 관리자를 회수하면 다시 된다.
func TestConsoleAdminNoMail(t *testing.T) {
	e := newEnv(t, 300*time.Millisecond, time.Millisecond)
	jt, mt := e.person("frank"), e.person("grace")
	a := e.register(jt, "j1", "mbp", "api")
	b := e.register(mt, "m1", "ws01", "web")
	jc := e.consoleLogin(jt, "frank")
	r := e.send(b, map[string]any{"to": []string{a.name}, "ack_required": true})
	id := r.body["id"].(string)
	e.setAdmin("frank", true)
	if x := e.post(jc, "/console/api/messages/"+id+"/reply", map[string]any{"text": "x"}); x.status != 403 || x.body["error"] != "admin_no_mail" {
		t.Fatalf("관리자 reply = %d %s", x.status, x.raw)
	}
	if x := e.post(jc, "/console/api/messages/"+id+"/ack", map[string]any{}); x.status != 403 || x.body["error"] != "admin_no_mail" {
		t.Fatalf("관리자 ack = %d %s", x.status, x.raw)
	}
	if e.hasAudit("ack") {
		t.Fatal("거부된 ack 가 감사에 남았다")
	}
	e.setAdmin("frank", false)
	if x := e.post(jc, "/console/api/messages/"+id+"/ack", map[string]any{}); x.status != 204 {
		t.Fatalf("회수 뒤 ack = %d %s", x.status, x.raw)
	}
}
