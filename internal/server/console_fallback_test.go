package server_test

import (
	"testing"
	"time"
)

// 사람 이름만 적었는데 살아 있는 세션이 없으면 그 사람의 콘솔 수신함(<사람>.console)으로 보낸다.
func TestSendFallsBackToConsoleInbox(t *testing.T) {
	e := newEnv(t, 300*time.Millisecond, time.Millisecond)
	jt, mt := e.person("frank"), e.person("grace")
	a := e.register(jt, "j1", "mbp", "api")
	e.setPW("grace")
	// grace 는 세션이 없고 콘솔에도 아직 들어온 적이 없다

	r := e.send(a, map[string]any{"to": []string{"grace"}, "subject": "알림", "text": "세션 없는 사람에게"})
	if r.status != 201 {
		t.Fatalf("폴백 발송 = %d %v", r.status, r.body)
	}
	if to := r.body["to"].([]any); len(to) != 1 || to[0] != "grace.console" {
		t.Fatalf("to = %v", to)
	}
	if fb, _ := r.body["console_fallback"].([]any); len(fb) != 1 || fb[0] != "grace.console" {
		t.Fatalf("console_fallback = %v", r.body["console_fallback"])
	}
	id := r.body["id"].(string)
	mc := e.consoleLogin(mt, "grace")

	// 콘솔 받은 목록·상세·읽음
	in := e.get(mc, "/console/api/mine?box=in")
	found := false
	for _, m := range in.body["messages"].([]any) {
		if m.(map[string]any)["id"] == id {
			found = true
		}
	}
	if in.status != 200 || !found {
		t.Fatalf("받은 목록에 없음 = %d %s", in.status, in.raw)
	}
	opened := e.get(mc, "/console/api/messages/"+id)
	if opened.status != 200 || opened.body["text"] != "세션 없는 사람에게" {
		t.Fatalf("상세 = %d %s", opened.status, opened.raw)
	}
	rc := opened.body["recipients"].([]any)[0].(map[string]any)
	if rc["state"] != "read" || rc["read_via"] != "console" {
		t.Fatalf("열린 뒤 = %v", rc)
	}

	// 답장은 원래 발신 세션으로 간다.
	x := e.post(mc, "/console/api/messages/"+id+"/reply", map[string]any{"text": "확인했다"})
	if x.status != 201 {
		t.Fatalf("콘솔 답장 = %d %s", x.status, x.raw)
	}
	if to := x.body["to"].([]any); len(to) != 1 || to[0] != a.name {
		t.Fatalf("답장 수신자 = %v", to)
	}
	got := false
	for _, m := range e.inbox(a) {
		if m.(map[string]any)["id"] == x.body["id"] {
			got = true
		}
	}
	if !got {
		t.Fatal("발신 세션 inbox 에 답장이 없다")
	}
}

// 폴백이 안 되는 경우: 직접 적은 .console(reply_to 없음), 정식 이름·person.host.project, 관리자, 없는 사람.
func TestSendFallbackLimits(t *testing.T) {
	e := newEnv(t, 300*time.Millisecond, time.Millisecond)
	jt := e.person("frank")
	e.person("grace")
	e.person("boss")
	e.setAdmin("boss", true)
	e.person("carol") // 콘솔 비밀번호가 없다
	e.setPW("grace")
	a := e.register(jt, "j1", "mbp", "api")

	for _, c := range []struct {
		to     string
		status int
		code   string
	}{
		{"grace.console", 400, "invalid_recipient"},
		{"grace.ws01.web", 404, "recipient_not_found"},
		{"grace.ws01.web#1", 404, "recipient_not_found"},
		{"boss", 404, "recipient_admin"},
		{"carol", 404, "recipient_not_found"},
		{"nobody", 404, "recipient_not_found"},
	} {
		r := e.send(a, map[string]any{"to": []string{c.to}})
		if r.status != c.status || r.body["error"] != c.code {
			t.Errorf("%s = %d %v", c.to, r.status, r.body)
		}
	}
}

// 폴백이 아닌 원래 답장 경로(.console 에 reply_to)는 console_fallback 을 내지 않는다.
func TestReplyToConsoleHasNoFallbackField(t *testing.T) {
	e := newEnv(t, 300*time.Millisecond, time.Millisecond)
	jt, mt := e.person("frank"), e.person("grace")
	a := e.register(jt, "j1", "mbp", "api")
	b := e.register(mt, "m1", "ws01", "web")
	mc := e.consoleLogin(mt, "grace")
	r := e.send(a, map[string]any{"to": []string{b.name}})
	x := e.post(mc, "/console/api/messages/"+r.body["id"].(string)+"/reply", map[string]any{"text": "답"})
	if x.status != 201 {
		t.Fatalf("콘솔 답장 = %d %s", x.status, x.raw)
	}
	y := e.send(a, map[string]any{"to": []string{"grace.console"}, "kind": "reply", "reply_to": x.body["id"]})
	if y.status != 201 || y.body["console_fallback"] != nil {
		t.Fatalf("원래 답장 경로 = %d %v", y.status, y.body)
	}
}

// dedup 으로 다시 보내도 응답에 console_fallback 이 유지되고, 같은 사람을 두 번 적어도 한 번만 담긴다.
func TestSendFallbackDedupAndDuplicates(t *testing.T) {
	e := newEnv(t, 300*time.Millisecond, time.Millisecond)
	jt := e.person("frank")
	e.person("grace")
	e.setPW("grace")
	a := e.register(jt, "j1", "mbp", "api")

	r1 := e.send(a, map[string]any{"to": []string{"grace", "grace"}, "dedup_key": "k1"})
	if r1.status != 201 {
		t.Fatalf("첫 발송 = %d %v", r1.status, r1.body)
	}
	if fb, _ := r1.body["console_fallback"].([]any); len(fb) != 1 || fb[0] != "grace.console" {
		t.Fatalf("중복 입력 console_fallback = %v", r1.body["console_fallback"])
	}
	r2 := e.send(a, map[string]any{"to": []string{"grace"}, "dedup_key": "k1"})
	if r2.status != 200 || r2.body["id"] != r1.body["id"] {
		t.Fatalf("dedup = %d %v", r2.status, r2.body)
	}
	if fb, _ := r2.body["console_fallback"].([]any); len(fb) != 1 || fb[0] != "grace.console" {
		t.Fatalf("dedup 응답 console_fallback = %v", r2.body["console_fallback"])
	}
}
