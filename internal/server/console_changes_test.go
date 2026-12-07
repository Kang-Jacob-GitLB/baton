package server_test

import (
	"strings"
	"testing"
)

func TestConsoleChangesCursor(t *testing.T) {
	e, a, b, jc, mc, cc := consoleTrio(t)
	cur := func(c csess) string {
		t.Helper()
		x := e.get(c, "/console/api/changes")
		if x.status != 200 {
			t.Fatalf("changes = %d %s", x.status, x.raw)
		}
		s, _ := x.body["cursor"].(string)
		if s == "" || len(x.body) != 1 {
			t.Fatalf("본문 = %s", x.raw)
		}
		return s
	}
	c0 := cur(cc)
	if cur(cc) != c0 {
		t.Fatal("변화 없는데 cursor 가 바뀜")
	}
	r := e.send(a, map[string]any{"to": []string{b.name}, "text": "비밀 본문", "subject": "제목", "ack_required": true})
	id := r.body["id"].(string)
	c1 := cur(cc)
	if c1 == c0 {
		t.Fatal("새 메시지에 cursor 가 그대로")
	}
	// 수신 상태가 바뀌면(콘솔에서 읽음) 바뀐다.
	if x := e.get(mc, "/console/api/messages/"+id); x.status != 200 {
		t.Fatalf("read = %d", x.status)
	}
	c2 := cur(cc)
	if c2 == c1 {
		t.Fatal("읽음에 cursor 가 그대로")
	}
	if x := e.post(mc, "/console/api/messages/"+id+"/ack", map[string]any{}); x.status != 204 {
		t.Fatalf("ack = %d %s", x.status, x.raw)
	}
	if cur(cc) == c2 {
		t.Fatal("확인에 cursor 가 그대로")
	}
	_ = jc
	// changes 는 감사를 남기지 않는다.
	for _, a := range e.auditActions() {
		if strings.Contains(a, "changes") {
			t.Fatalf("changes 감사: %s", a)
		}
	}
	// 인증·CSRF.
	if x := e.c(creq{method: "GET", path: "/console/api/changes"}); x.status != 401 {
		t.Fatalf("무인증 = %d", x.status)
	}
	if x := e.c(creq{method: "GET", path: "/console/api/changes", cookie: cc.cookie}); x.status != 403 {
		t.Fatalf("CSRF 없음 = %d", x.status)
	}
}
