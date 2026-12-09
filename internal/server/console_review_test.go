package server_test

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"baton/internal/store"
)

// S1: __Host- 접두 쿠키(Path=/)이고, 같은 이름 쿠키가 둘 이상이거나 값이 비면 세션 무효다.
func TestConsoleCookieHostPrefixAndDuplicates(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	tok := e.person("frank")
	_ = tok
	r := e.c(creq{method: "POST", path: "/console/api/login", body: e.loginBody("frank")})
	if r.cookie == nil || r.cookie.Name != "__Host-baton_console" || r.cookie.Path != "/" || r.cookie.Domain != "" || !r.cookie.Secure {
		t.Fatalf("쿠키 = %+v", r.cookie)
	}
	good := r.cookie.Value
	const name = "__Host-baton_console"
	for label, raw := range map[string]string{
		"중복(진짜 먼저)":   name + "=" + good + "; " + name + "=planted",
		"중복(심은 것 먼저)": name + "=planted; " + name + "=" + good,
		"빈 값":         name + "=",
		"옛 이름":        "baton_console=" + good,
	} {
		x := e.c(creq{method: "GET", path: "/console/api/me", rawCookie: raw})
		if x.status != 401 || x.body["error"] != "console_session_invalid" {
			t.Fatalf("%s = %d %s", label, x.status, x.raw)
		}
		if x.cookie == nil || x.cookie.MaxAge >= 0 || x.cookie.Path != "/" {
			t.Fatalf("%s 삭제 쿠키 = %+v", label, x.cookie)
		}
	}
	if x := e.c(creq{method: "GET", path: "/console/api/me", rawCookie: name + "=" + good}); x.status != 200 {
		t.Fatalf("단일 쿠키 = %d", x.status)
	}
}

// S5: 같은 쿠키로 동시에 재발급해도 성공은 한 번뿐이다(나머지는 세션이 이미 지워져 401).
func TestConsoleReissueConcurrentSingleWinner(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	cs := e.consoleLogin(e.person("frank"), "frank")
	var wg sync.WaitGroup
	codes := make([]int, 3)
	for i := range codes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes[i] = e.post(cs, "/console/api/token/reissue", map[string]any{"password": testPassword}).status
		}()
	}
	wg.Wait()
	ok := 0
	for _, c := range codes {
		if c == 200 {
			ok++
		} else if c != 401 {
			t.Fatalf("코드 = %v", codes)
		}
	}
	if ok != 1 {
		t.Fatalf("성공 %d회: %v", ok, codes)
	}
}

// S4: 본문·제목의 초대 코드 패턴은 발송 거부, 실재하는 대기 초대는 폐기·감사한다.
func TestSendDLPInviteCode(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	jt, mt := e.person("frank"), e.person("grace")
	a := e.register(jt, "j1", "mbp", "api")
	b := e.register(mt, "m1", "ws01", "web")
	fake := "bti_" + strings.Repeat("Q", 43)
	if r := e.send(a, map[string]any{"to": []string{b.name}, "text": "코드 " + fake}); r.status != 422 || r.body["error"] != "dlp_blocked" {
		t.Fatalf("가짜 초대 코드 = %d %v", r.status, r.body)
	}
	if e.hasAudit("invite.dlp_revoked") {
		t.Fatal("가짜 코드에 폐기 감사")
	}
	var code string
	if err := e.db.Update(func(tx *store.Tx) (err error) { code, err = tx.CreateInvite("grace", "cli"); return }); err != nil {
		t.Fatal(err)
	}
	if r := e.send(a, map[string]any{"to": []string{b.name}, "subject": "x " + code}); r.status != 422 || r.body["error"] != "dlp_blocked" ||
		!strings.Contains(fmt.Sprint(r.body["message"]), "초대") {
		t.Fatalf("실제 초대 코드 = %d %v", r.status, r.body)
	}
	if !e.hasAudit("invite.dlp_revoked") {
		t.Fatal("폐기 감사 없음")
	}
	if st := e.c(creq{method: "POST", path: "/console/api/invite/redeem", body: map[string]any{"code": code, "id": "grace", "password": testPassword}}).status; st != 400 {
		t.Fatalf("폐기된 초대 사용 = %d", st)
	}
	if got := e.inbox(b); len(got) != 0 {
		t.Fatalf("거부된 메시지가 배달됨: %v", got)
	}
}

// S6: /v1/threads 는 남끼리 주고받은 메시지의 본문도 참여자에게 준다(본문 전원 공개).
func TestV1ThreadShowsTextOfOthersMessages(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	jt, mt, ct := e.person("frank"), e.person("grace"), e.person("carol")
	a := e.register(jt, "j1", "mbp", "api")
	b := e.register(mt, "m1", "ws01", "web")
	c := e.register(ct, "c1", "pc", "x")
	r1 := e.send(a, map[string]any{"to": []string{b.name, c.name}, "text": "셋이서", "subject": "3인"})
	r2 := e.send(a, map[string]any{"to": []string{b.name}, "kind": "reply", "reply_to": r1.body["id"], "text": "둘만 대화"})
	if r2.status != 201 {
		t.Fatalf("reply = %d %v", r2.status, r2.body)
	}
	tid := r1.body["thread_id"].(string)
	texts := func(s sess) []string {
		x := e.do("GET", "/v1/threads/"+tid, s.tok, s.key, nil)
		if x.status != 200 {
			t.Fatalf("thread = %d %v", x.status, x.body)
		}
		var out []string
		for _, m := range x.body["messages"].([]any) {
			out = append(out, m.(map[string]any)["text"].(string))
		}
		return out
	}
	if got := texts(c); len(got) != 2 || got[0] != "셋이서" || got[1] != "둘만 대화" {
		t.Fatalf("carol = %q", got)
	}
	if got := texts(a); len(got) != 2 || got[1] != "둘만 대화" {
		t.Fatalf("발신자 = %q", got)
	}
	if got := texts(b); len(got) != 2 || got[1] != "둘만 대화" {
		t.Fatalf("수신자 = %q", got)
	}
}

// C2: 콘솔 ack 는 Claude 세션 행의 delivered_at 을 찍지 않아 세션이 본문을 inbox 로 받는다.
func TestConsoleAckKeepsSessionInboxDelivery(t *testing.T) {
	e, a, b, _, mc, _ := consoleTrio(t)
	r := e.send(a, map[string]any{"to": []string{b.name}, "ack_required": true, "text": "본문 전달"})
	id := r.body["id"].(string)
	if x := e.post(mc, "/console/api/messages/"+id+"/ack", nil); x.status != 204 {
		t.Fatalf("ack = %d", x.status)
	}
	box := e.inbox(b)
	if len(box) != 1 || box[0].(map[string]any)["text"] != "본문 전달" {
		t.Fatalf("ack 된 메시지 본문을 세션이 받지 못했다: %v", box)
	}
}

// C5: 내가 보낸 메시지(수신자이기도 하다)를 콘솔에서 열어도 내 수신 행은 읽음이 아니다. 상대가 열면 읽음이다.
func TestConsoleSenderOpenDoesNotMarkRead(t *testing.T) {
	e, a, b, jc, mc, _ := consoleTrio(t)
	a2 := e.register(e.mustToken("frank"), "j2", "mbp2", "api")
	r := e.send(a, map[string]any{"to": []string{b.name, a2.name}, "text": "나에게도"})
	id := r.body["id"].(string)
	state := func(person string) string {
		x := e.get(jc, "/console/api/messages/"+id)
		for _, rc := range x.body["recipients"].([]any) {
			if m := rc.(map[string]any); m["person"] == person {
				return m["state"].(string)
			}
		}
		t.Fatalf("%s 수신 행 없음: %s", person, x.raw)
		return ""
	}
	if st := state("frank"); st == "read" {
		t.Fatalf("발신자 본인이 연 것이 읽음 처리됨: %s", st)
	}
	if st := state("grace"); st == "read" {
		t.Fatalf("grace 는 아직 안 열었다: %s", st)
	}
	if x := e.get(mc, "/console/api/messages/"+id); x.status != 200 {
		t.Fatalf("grace 열기 = %d", x.status)
	}
	if st := state("grace"); st != "read" {
		t.Fatalf("grace 열람 뒤 = %s", st)
	}
	if st := state("frank"); st == "read" {
		t.Fatalf("발신자 행이 읽음으로 바뀜: %s", st)
	}
}

// C6: 무해화돼 120자에 닿은 제목에 답장해도 재무해화 표지(‹‹‹) 때문에 400 이 나지 않는다.
func TestConsoleReplyToNearLimitNeutralizedSubject(t *testing.T) {
	e, a, b, _, mc, _ := consoleTrio(t)
	for n := 110; n <= 117; n++ { // 입력 n자 + 표지 3자 = 저장 113~120자
		subj := "TEAMMAIL" + strings.Repeat("가", n-8)
		r := e.send(a, map[string]any{"to": []string{b.name}, "subject": subj})
		if r.status != 201 {
			t.Fatalf("n=%d 발송 = %d %v", n, r.status, r.body)
		}
		x := e.post(mc, "/console/api/messages/"+r.body["id"].(string)+"/reply", map[string]any{"text": "답"})
		if x.status != 201 {
			t.Fatalf("n=%d 답장 = %d %s", n, x.status, x.raw)
		}
	}
	replies := 0
	for _, m := range e.inbox(a) {
		s := m.(map[string]any)["subject"].(string)
		if utf8.RuneCountInString(s) > 120 {
			t.Fatalf("답장 제목 %d자", utf8.RuneCountInString(s))
		}
		replies++
	}
	if replies != 8 {
		t.Fatalf("답장 %d건", replies)
	}
}
