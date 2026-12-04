package server_test

import (
	"strings"
	"testing"
)

func TestConsoleSessionsList(t *testing.T) {
	e, a, b, _, _, cc := consoleTrio(t)
	if x := e.c(creq{method: "GET", path: "/console/api/team/sessions"}); x.status != 401 {
		t.Fatalf("무인증 = %d", x.status)
	}
	if x := e.c(creq{method: "GET", path: "/console/api/team/sessions", cookie: cc.cookie}); x.status != 403 {
		t.Fatalf("CSRF 없음 = %d", x.status)
	}
	list := func() []any {
		t.Helper()
		x := e.get(cc, "/console/api/team/sessions")
		if x.status != 200 {
			t.Fatalf("sessions = %d %s", x.status, x.raw)
		}
		l, _ := x.body["sessions"].([]any)
		return l
	}
	l := list()
	if len(l) != 2 {
		t.Fatalf("세션 %d개, 2개여야 함", len(l))
	}
	allowed := map[string]bool{"name": true, "person": true, "status": true, "state": true, "created": true, "last_seen": true}
	for _, it := range l {
		m := it.(map[string]any)
		for k := range m {
			if !allowed[k] {
				t.Errorf("허용되지 않은 필드 %q", k)
			}
		}
		for k := range allowed {
			if s, _ := m[k].(string); s == "" {
				t.Errorf("필드 %q 가 비었다: %v", k, m)
			}
		}
		if m["status"] != "working" {
			t.Errorf("방금 등록한 세션 status = %v", m["status"])
		}
	}
	if l[0].(map[string]any)["name"] != a.name || l[1].(map[string]any)["name"] != b.name {
		t.Fatalf("이름순 아님: %v", l)
	}
	// 세션 키·claude 세션 id·토큰은 어디에도 없다.
	x := e.get(cc, "/console/api/team/sessions")
	for _, secret := range []string{a.key, b.key, a.tok, "j1", "m1", "key_hash", "cwd"} {
		if strings.Contains(string(x.raw), secret) {
			t.Fatalf("응답에 %q 가 있다", secret)
		}
	}
	// 등록·종료가 changes cursor 에 반영되고, 끝난 세션은 목록에서 빠진다.
	cur := func() string { return e.get(cc, "/console/api/changes").body["cursor"].(string) }
	c0 := cur()
	c := e.register(e.mustToken("carol"), "c1", "ws02", "app")
	if cur() == c0 {
		t.Fatal("세션 등록에 cursor 가 그대로")
	}
	if len(list()) != 3 {
		t.Fatal("등록한 세션이 목록에 없다")
	}
	c1 := cur()
	if r := e.do("POST", "/v1/sessions/end", c.tok, c.key, nil); r.status != 204 {
		t.Fatalf("end = %d", r.status)
	}
	if cur() == c1 {
		t.Fatal("세션 종료에 cursor 가 그대로")
	}
	if l = list(); len(l) != 2 {
		t.Fatalf("끝난 세션이 남았다: %d개", len(l))
	}
	for _, a := range e.auditActions() {
		if strings.Contains(a, "sessions") {
			t.Fatalf("sessions 감사: %s", a)
		}
	}
}
