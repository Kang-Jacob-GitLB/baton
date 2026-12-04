package server_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"baton/internal/store"
)

// pairStart 는 PC 쪽 /v1/pair/start 를 부른다(무인증).
func (e *env) pairStart(label string) (device, user string) {
	e.t.Helper()
	r := e.do("POST", "/v1/pair/start", "", "", map[string]any{"label": label})
	if r.status != 200 {
		e.t.Fatalf("start = %d %v", r.status, r.body)
	}
	return r.body["device_code"].(string), r.body["user_code"].(string)
}

func (e *env) pairPoll(device string) resp {
	e.t.Helper()
	return e.do("POST", "/v1/pair/poll", "", "", map[string]any{"device_code": device})
}

func TestPairFlowDeliversTokenOnce(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	tok := e.person("frank")
	cs := e.consoleLogin(tok, "frank")
	s := e.register(tok, "c1", "mbp", "api") // 다른 PC 의 살아 있는 세션: 토큰 발급 알림을 받는다

	r := e.do("POST", "/v1/pair/start", "", "", map[string]any{"label": "집 PC"})
	if r.status != 200 || r.body["expires_in"].(float64) != 600 || r.body["interval"].(float64) != 5 {
		t.Fatalf("start = %d %v", r.status, r.body)
	}
	dev, user := r.body["device_code"].(string), r.body["user_code"].(string)
	if len(dev) != 43 || len(user) != 9 || user[4] != '-' {
		t.Fatalf("코드 형식 dev=%q user=%q", dev, user)
	}
	if p := e.pairPoll(dev); p.status != 428 || p.body["error"] != "authorization_pending" {
		t.Fatalf("대기 poll = %d %v", p.status, p.body)
	}
	if p := e.pairPoll(dev); p.status != 429 || p.body["error"] != "slow_down" {
		t.Fatalf("잦은 poll = %d %v", p.status, p.body)
	}
	e.clock.Advance(6 * time.Second)

	// 소문자·하이픈 없는 입력도 같은 코드다.
	lk := e.post(cs, "/console/api/pair/lookup", map[string]any{"user_code": strings.ToLower(strings.ReplaceAll(user, "-", ""))})
	if lk.status != 200 || lk.body["label"] != "집 PC" || lk.body["ip"] != "127.0.0.1" || lk.body["expires_at"] == "" || lk.body["user_code"] != user {
		t.Fatalf("lookup = %d %s", lk.status, lk.raw)
	}
	ap := e.post(cs, "/console/api/pair/approve", map[string]any{"user_code": user, "password": testPassword})
	if ap.status != 200 || ap.body["approved"] != true || ap.body["label"] != "집 PC" || ap.body["token"] != nil {
		t.Fatalf("approve = %d %s", ap.status, ap.raw)
	}
	if strings.Contains(string(ap.raw), "btk_frank_") && !strings.Contains(string(ap.raw), `"id"`) {
		t.Fatalf("approve 응답: %s", ap.raw)
	}
	// 승인 뒤에는 lookup·재승인이 더 이상 pending 이 아니다.
	if x := e.post(cs, "/console/api/pair/approve", map[string]any{"user_code": user, "password": testPassword}); x.status != 409 || x.body["error"] != "pair_not_pending" {
		t.Fatalf("재승인 = %d %s", x.status, x.raw)
	}

	p := e.pairPoll(dev)
	got, _ := p.body["token"].(string)
	if p.status != 200 || !strings.HasPrefix(got, "btk_frank_") || p.body["id"] != got[:len("btk_frank_")+6] {
		t.Fatalf("수령 = %d %v", p.status, p.body)
	}
	if y := e.do("GET", "/v1/directory", got, "", nil); y.status != 200 {
		t.Fatalf("받은 토큰 = %d", y.status)
	}
	if y := e.do("GET", "/v1/directory", tok, "", nil); y.status != 200 {
		t.Fatalf("기존 토큰이 죽었다 = %d", y.status)
	}
	// 한 번만 준다.
	if q := e.pairPoll(dev); q.status != 410 || q.body["error"] != "pair_expired" || strings.Contains(mustJSONStr(q.body), "btk_") {
		t.Fatalf("두 번째 수령 = %d %v", q.status, q.body)
	}
	// 목록에는 라벨이 붙은 새 줄, 감사에는 평문·device_code 없이 via=pair.
	tl := e.get(cs, "/console/api/tokens")
	if tl.status != 200 || len(tl.body["tokens"].([]any)) != 2 || strings.Contains(string(tl.raw), got) {
		t.Fatalf("목록 = %s", tl.raw)
	}
	if !e.hasAudit(`"via":"pair"`) || !e.hasAudit(`"label":"집 PC"`) || !e.hasAudit(got[:len("btk_frank_")+6]) {
		t.Fatalf("감사 = %v", e.auditActions())
	}
	for _, a := range e.auditActions() {
		if strings.Contains(a, got) || strings.Contains(a, dev) {
			t.Fatalf("감사에 비밀이 있다: %s", a)
		}
	}
	// 다른 PC 의 살아 있는 세션에 알림이 간다.
	found := false
	for _, m := range e.inbox(s) {
		if strings.Contains(mustJSONStr(m), "토큰 발급") {
			found = true
		}
	}
	if !found {
		t.Fatalf("발급 알림이 없다: %v", e.inbox(s))
	}
}

func TestPairApproverOwnsToken(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	e.person("frank")
	gt := e.person("grace")
	cs := e.consoleLogin(gt, "grace")
	dev, user := e.pairStart("PC")
	if ap := e.post(cs, "/console/api/pair/approve", map[string]any{"user_code": user, "password": testPassword}); ap.status != 200 {
		t.Fatalf("approve = %d %s", ap.status, ap.raw)
	}
	p := e.pairPoll(dev)
	if tok, _ := p.body["token"].(string); !strings.HasPrefix(tok, "btk_grace_") {
		t.Fatalf("승인한 사람의 토큰이어야 한다: %v", p.body)
	}
}

func TestPairDeny(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	cs := e.consoleLogin(e.person("frank"), "frank")
	dev, user := e.pairStart("PC")
	if d := e.post(cs, "/console/api/pair/deny", map[string]any{"user_code": user}); d.status != 200 || d.body["denied"] != true {
		t.Fatalf("deny = %d %s", d.status, d.raw)
	}
	if x := e.post(cs, "/console/api/pair/approve", map[string]any{"user_code": user, "password": testPassword}); x.status != 409 {
		t.Fatalf("거절 뒤 승인 = %d %s", x.status, x.raw)
	}
	if p := e.pairPoll(dev); p.status != 410 || p.body["error"] != "pair_denied" {
		t.Fatalf("poll = %d %v", p.status, p.body)
	}
	if p := e.pairPoll(dev); p.status != 410 || p.body["error"] != "pair_expired" {
		t.Fatalf("거절 안내 뒤 poll = %d %v", p.status, p.body)
	}
	if !e.hasAudit("pair.deny") {
		t.Fatalf("감사 = %v", e.auditActions())
	}
}

func TestPairExpiry(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	cs := e.consoleLogin(e.person("frank"), "frank")
	dev, user := e.pairStart("PC")
	e.clock.Advance(10*time.Minute + time.Second)
	if p := e.pairPoll(dev); p.status != 410 || p.body["error"] != "pair_expired" {
		t.Fatalf("만료 poll = %d %v", p.status, p.body)
	}
	if x := e.post(cs, "/console/api/pair/lookup", map[string]any{"user_code": user}); x.status != 404 || x.body["error"] != "pair_not_found" {
		t.Fatalf("만료 lookup = %d %s", x.status, x.raw)
	}
	if x := e.post(cs, "/console/api/pair/approve", map[string]any{"user_code": user, "password": testPassword}); x.status != 404 {
		t.Fatalf("만료 approve = %d %s", x.status, x.raw)
	}
	// 없는 device_code 와 형식이 틀린 것.
	if p := e.pairPoll(strings.Repeat("A", 43)); p.status != 410 {
		t.Fatalf("모르는 device_code = %d", p.status)
	}
	if p := e.pairPoll("short"); p.status != 400 {
		t.Fatalf("형식 오류 = %d", p.status)
	}
}

// 승인했지만 PC 가 가져가지 않고 말미가 지나면 발급한 토큰을 회수한다(Sweep 이 대신해도 된다).
func TestPairUnclaimedTokenRevoked(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	cs := e.consoleLogin(e.person("frank"), "frank")
	_, user := e.pairStart("PC")
	if ap := e.post(cs, "/console/api/pair/approve", map[string]any{"user_code": user, "password": testPassword}); ap.status != 200 {
		t.Fatalf("approve = %d %s", ap.status, ap.raw)
	}
	if n := len(e.get(cs, "/console/api/tokens").body["tokens"].([]any)); n != 2 {
		t.Fatalf("승인 직후 토큰 %d개", n)
	}
	e.clock.Advance(10*time.Minute + time.Second) // 원래 만료까지 가져가지 않으면 회수한다
	if err := e.srv.Sweep(); err != nil {
		t.Fatal(err)
	}
	if n := len(e.get(cs, "/console/api/tokens").body["tokens"].([]any)); n != 1 {
		t.Fatalf("회수 뒤 토큰 %d개", n)
	}
	if !e.hasAudit(`"via":"pair_expired"`) {
		t.Fatalf("감사 = %v", e.auditActions())
	}
}

func TestPairWrongCodeAttemptLimit(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	cs := e.consoleLogin(e.person("frank"), "frank")
	_, user := e.pairStart("PC")
	if x := e.post(cs, "/console/api/pair/lookup", map[string]any{"user_code": "bad"}); x.status != 400 {
		t.Fatalf("형식 오류 = %d %s", x.status, x.raw)
	}
	for i := 0; i < 9; i++ {
		if x := e.post(cs, "/console/api/pair/lookup", map[string]any{"user_code": "ABCD-2345"}); x.status != 404 {
			t.Fatalf("%d번째 오답 = %d %s", i, x.status, x.raw)
		}
	}
	// 10회 실패 뒤에는 맞는 코드도 막는다.
	for _, path := range []string{"lookup", "approve", "deny"} {
		if x := e.post(cs, "/console/api/pair/"+path, map[string]any{"user_code": user, "password": testPassword}); x.status != 429 || x.body["error"] != "rate_limited" {
			t.Fatalf("%s 한도 = %d %s", path, x.status, x.raw)
		}
	}
	e.clock.Advance(11 * time.Minute) // 한도 창이 지난다(앞 요청은 만료됐으니 새로 만든다)
	_, user = e.pairStart("PC")
	if x := e.post(cs, "/console/api/pair/lookup", map[string]any{"user_code": user}); x.status != 200 {
		t.Fatalf("창이 지난 뒤 = %d %s", x.status, x.raw)
	}
}

func TestPairStartLimits(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	for i := 0; i < 5; i++ {
		e.pairStart("PC")
	}
	if r := e.do("POST", "/v1/pair/start", "", "", map[string]any{"label": "PC"}); r.status != 429 || r.body["error"] != "rate_limited" {
		t.Fatalf("동시 대기 상한 = %d %v", r.status, r.body)
	}
	if r := e.do("POST", "/v1/pair/start", "", "", map[string]any{"label": strings.Repeat("가", 41)}); r.status != 400 {
		t.Fatalf("긴 라벨 = %d %v", r.status, r.body)
	}
	e.clock.Advance(11 * time.Minute) // 대기가 만료되면 다시 시작할 수 있다
	e.pairStart("PC")
}

func TestPairStartRateLimit(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	for i := 0; i < 10; i++ {
		e.do("POST", "/v1/pair/start", "", "", map[string]any{"label": "PC"})
		e.clock.Advance(time.Second)
	}
	if r := e.do("POST", "/v1/pair/start", "", "", map[string]any{"label": "PC"}); r.status != 429 {
		t.Fatalf("IP 시도 한도 = %d %v", r.status, r.body)
	}
}

func TestPairTooManyTokensKeepsRequest(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	tok := e.person("frank")
	for i := 0; i < store.MaxActiveTokens-1; i++ {
		e.mustToken("frank")
	}
	cs := e.consoleLogin(tok, "frank")
	dev, user := e.pairStart("PC")
	if x := e.post(cs, "/console/api/pair/approve", map[string]any{"user_code": user, "password": testPassword}); x.status != 409 || x.body["error"] != "too_many_tokens" {
		t.Fatalf("상한 = %d %s", x.status, x.raw)
	}
	if p := e.pairPoll(dev); p.status != 428 {
		t.Fatalf("상한 뒤에도 대기 상태여야 한다 = %d %v", p.status, p.body)
	}
	if x := e.post(cs, "/console/api/pair/lookup", map[string]any{"user_code": user}); x.status != 200 {
		t.Fatalf("lookup = %d %s", x.status, x.raw)
	}
	// 발급하지 못한 시도는 시간당 발급 한도를 쓰지 않는다: 4번 시도해도 429(rate_limited)가 아니라 계속 409 다.
	for i := 0; i < 4; i++ {
		if x := e.post(cs, "/console/api/pair/approve", map[string]any{"user_code": user, "password": testPassword}); x.status != 409 || x.body["error"] != "too_many_tokens" {
			t.Fatalf("%d번째 = %d %s", i, x.status, x.raw)
		}
	}
}

func TestPairIssueRateLimitShared(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	tok := e.person("frank")
	cs := e.consoleLogin(tok, "frank")
	for i := 0; i < 3; i++ {
		_, user := e.pairStart("PC")
		if x := e.post(cs, "/console/api/pair/approve", map[string]any{"user_code": user, "password": testPassword}); x.status != 200 {
			t.Fatalf("%d번째 승인 = %d %s", i, x.status, x.raw)
		}
		e.clock.Advance(11 * time.Minute) // 승인분은 말미가 지나 회수되고 대기도 사라진다
	}
	_, user := e.pairStart("PC")
	if x := e.post(cs, "/console/api/pair/approve", map[string]any{"user_code": user, "password": testPassword}); x.status != 429 || x.body["error"] != "rate_limited" {
		t.Fatalf("시간당 한도 = %d %s", x.status, x.raw)
	}
}

func TestPairDisabledPersonCannotApprove(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	tok := e.person("frank")
	cs := e.consoleLogin(tok, "frank")
	_, user := e.pairStart("PC")
	if err := e.db.Update(func(tx *store.Tx) error { _, err := tx.DisablePerson("frank"); return err }); err != nil {
		t.Fatal(err)
	}
	if x := e.post(cs, "/console/api/pair/approve", map[string]any{"user_code": user, "password": testPassword}); x.status != 401 {
		t.Fatalf("비활성 승인 = %d %s", x.status, x.raw)
	}
}

func TestPairCooldownAfterSetup(t *testing.T) {
	e, _, _ := adminEnv(t)
	tok := e.mustToken("frank")
	x := e.c(creq{method: "POST", path: "/console/api/login/setup", body: map[string]any{"id": "frank", "token": tok, "password": newPW}})
	if x.status != 200 || x.cookie == nil {
		t.Fatalf("setup = %d %s", x.status, x.raw)
	}
	cs := csess{"frank", x.cookie.Value, x.body["csrf"].(string)}
	dev, user := e.pairStart("PC")
	if r := e.post(cs, "/console/api/pair/approve", map[string]any{"user_code": user, "password": newPW}); r.status != 403 || r.body["error"] != "reissue_cooldown" {
		t.Fatalf("setup 직후 = %d %s", r.status, r.raw)
	}
	if p := e.pairPoll(dev); p.status != 428 {
		t.Fatalf("지연 거절 뒤에도 대기 = %d", p.status)
	}
}

func TestPairNeedsConsoleLoginAndCSRF(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	cs := e.consoleLogin(e.person("frank"), "frank")
	_, user := e.pairStart("PC")
	for _, path := range []string{"lookup", "approve", "deny"} {
		if r := e.c(creq{method: "POST", path: "/console/api/pair/" + path, body: map[string]any{"user_code": user}}); r.status != 401 {
			t.Fatalf("%s 무로그인 = %d", path, r.status)
		}
		if r := e.c(creq{method: "POST", path: "/console/api/pair/" + path, cookie: cs.cookie, csrf: "x", body: map[string]any{"user_code": user}}); r.status != 403 {
			t.Fatalf("%s CSRF 없음 = %d", path, r.status)
		}
	}
}

func mustJSONStr(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestPairApproveRequiresPassword(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	cs := e.consoleLogin(e.person("frank"), "frank")
	dev, user := e.pairStart("PC")
	if x := e.post(cs, "/console/api/pair/approve", map[string]any{"user_code": user}); x.status != 400 {
		t.Fatalf("비밀번호 없음 = %d %s", x.status, x.raw)
	}
	if x := e.post(cs, "/console/api/pair/approve", map[string]any{"user_code": user, "password": "wrong-wrong-wrong"}); x.status != 401 || x.body["error"] != "invalid_credentials" {
		t.Fatalf("틀린 비밀번호 = %d %s", x.status, x.raw)
	}
	if p := e.pairPoll(dev); p.status != 428 {
		t.Fatalf("틀린 비밀번호 뒤에도 대기 = %d", p.status)
	}
	if x := e.post(cs, "/console/api/pair/approve", map[string]any{"user_code": user, "password": testPassword}); x.status != 200 {
		t.Fatalf("맞는 비밀번호 = %d %s", x.status, x.raw)
	}
}

// 0.3.6 보안 리뷰 반영: 요청 IP 표시·사람 바인딩·수령 말미·감사.

func TestPairShowsRequestAndApproverIP(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	tok := e.person("frank")
	cs := e.consoleLogin(tok, "frank")
	s := e.register(tok, "c1", "mbp", "api")
	r := e.do("POST", "/v1/pair/start", "", "", map[string]any{"label": "PC"})
	if r.status != 200 || r.body["ip"] != "127.0.0.1" {
		t.Fatalf("start 응답에 서버가 본 ip 가 있어야 한다: %v", r.body)
	}
	user := r.body["user_code"].(string)
	if lk := e.post(cs, "/console/api/pair/lookup", map[string]any{"user_code": user}); lk.body["approver_ip"] != "127.0.0.1" {
		t.Fatalf("lookup 에 approver_ip: %s", lk.raw)
	}
	e.post(cs, "/console/api/pair/approve", map[string]any{"user_code": user, "password": testPassword})
	ok := false
	for _, m := range e.inbox(s) {
		if j := mustJSONStr(m); strings.Contains(j, "PC 연결 승인") && strings.Contains(j, "요청 IP 127.0.0.1") {
			ok = true
		}
	}
	if !ok {
		t.Fatalf("알림 문구: %v", e.inbox(s))
	}
}

func TestPairPersonHintBinding(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	ft := e.person("frank")
	gt := e.person("grace")
	fs, gs := e.consoleLogin(ft, "frank"), e.consoleLogin(gt, "grace")
	if r := e.do("POST", "/v1/pair/start", "", "", map[string]any{"label": "PC", "person": "Bad Id!"}); r.status != 400 {
		t.Fatalf("잘못된 person 힌트 = %d", r.status)
	}
	r := e.do("POST", "/v1/pair/start", "", "", map[string]any{"label": "PC", "person": "frank"})
	dev, user := r.body["device_code"].(string), r.body["user_code"].(string)
	for _, path := range []string{"lookup", "approve"} {
		x := e.post(gs, "/console/api/pair/"+path, map[string]any{"user_code": user, "password": testPassword})
		if x.status != 403 || x.body["error"] != "pair_person_mismatch" {
			t.Fatalf("다른 사람 %s = %d %s", path, x.status, x.raw)
		}
		if strings.Contains(string(x.raw), "frank") {
			t.Fatalf("메시지에 소유자 id 가 샌다: %s", x.raw)
		}
	}
	if p := e.pairPoll(dev); p.status != 428 {
		t.Fatalf("거부 뒤에도 대기 = %d", p.status)
	}
	if x := e.post(fs, "/console/api/pair/approve", map[string]any{"user_code": user, "password": testPassword}); x.status != 200 {
		t.Fatalf("본인 승인 = %d %s", x.status, x.raw)
	}
	e.clock.Advance(6 * time.Second)
	if p := e.pairPoll(dev); p.status != 200 || p.body["person"] != "frank" {
		t.Fatalf("poll 에 person: %v", p.body)
	}
	// 힌트가 없어도 poll 은 person 을 알려 준다.
	dev2, user2 := e.pairStart("PC2")
	e.post(gs, "/console/api/pair/approve", map[string]any{"user_code": user2, "password": testPassword})
	if p := e.pairPoll(dev2); p.status != 200 || p.body["person"] != "grace" {
		t.Fatalf("힌트 없는 poll: %v", p.body)
	}
}

func TestPairGraceLastsUntilOriginalExpiry(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	cs := e.consoleLogin(e.person("frank"), "frank")
	dev, user := e.pairStart("PC")
	e.post(cs, "/console/api/pair/approve", map[string]any{"user_code": user, "password": testPassword})
	e.clock.Advance(5 * time.Minute) // 원래 만료(10분) 전이면 가져갈 수 있다
	if p := e.pairPoll(dev); p.status != 200 {
		t.Fatalf("5분 뒤 수령 = %d %v", p.status, p.body)
	}
	// 만료 직전에 승인해도 2분은 보장한다.
	dev, user = e.pairStart("PC")
	e.clock.Advance(9*time.Minute + 30*time.Second)
	e.post(cs, "/console/api/pair/approve", map[string]any{"user_code": user, "password": testPassword})
	e.clock.Advance(100 * time.Second)
	if p := e.pairPoll(dev); p.status != 200 {
		t.Fatalf("최소 말미 안 수령 = %d %v", p.status, p.body)
	}
}

func TestPairAuditRateLimitAndCodeFail(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	cs := e.consoleLogin(e.person("frank"), "frank")
	e.post(cs, "/console/api/pair/lookup", map[string]any{"user_code": "ABCD-2345"})
	if !e.hasAudit("pair.code_fail") {
		t.Fatalf("pair.code_fail 감사 없음: %v", e.auditActions())
	}
	for i := 0; i < 5; i++ {
		e.pairStart("PC")
	}
	r := e.do("POST", "/v1/pair/start", "", "", map[string]any{"label": "PC"})
	if r.status != 429 || !strings.Contains(r.body["message"].(string), "baton token") {
		t.Fatalf("429 안내 = %d %v", r.status, r.body)
	}
	for i := 0; i < 12; i++ {
		e.do("POST", "/v1/pair/start", "", "", map[string]any{"label": "PC"})
	}
	if !e.hasAudit("pair.rate_limited") {
		t.Fatalf("pair.rate_limited 감사 없음: %v", e.auditActions())
	}
	_ = e.srv.Sweep()
}

func TestPairLabelRejectsFormatChars(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	for _, l := range []string{"a\u202Eb", "a\u200Bb"} {
		if r := e.do("POST", "/v1/pair/start", "", "", map[string]any{"label": l}); r.status != 400 || r.body["error"] != "invalid_label" {
			t.Fatalf("%q = %d %v", l, r.status, r.body)
		}
	}
}

// 링크로 들어온 lookup(from_link)의 틀린 코드는 일반 실패 카운터를 쓰지 않고 별도 상한(20회)으로 센다.
func TestPairFromLinkUsesSeparateLimit(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	cs := e.consoleLogin(e.person("frank"), "frank")
	_, user := e.pairStart("PC")
	for i := 0; i < 15; i++ {
		if x := e.post(cs, "/console/api/pair/lookup", map[string]any{"user_code": "ABCD-2345", "from_link": true}); x.status != 404 {
			t.Fatalf("%d번째 = %d %s", i, x.status, x.raw)
		}
	}
	// 일반 카운터는 그대로라 일반 조회·승인은 막히지 않는다.
	if x := e.post(cs, "/console/api/pair/lookup", map[string]any{"user_code": user}); x.status != 200 {
		t.Fatalf("일반 lookup = %d %s", x.status, x.raw)
	}
	for i := 0; i < 5; i++ {
		e.post(cs, "/console/api/pair/lookup", map[string]any{"user_code": "ABCD-2345", "from_link": true})
	}
	if x := e.post(cs, "/console/api/pair/lookup", map[string]any{"user_code": user, "from_link": true}); x.status != 429 {
		t.Fatalf("링크 한도 = %d %s", x.status, x.raw)
	}
}

// 승인 중·승인됨·거절된 요청은 lookup 이 404 가 아니라 409 pair_not_pending 이고 틀린 코드로 세지 않는다.
func TestPairNonPendingLookupIs409AndNotCounted(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	cs := e.consoleLogin(e.person("frank"), "frank")
	_, approved := e.pairStart("A")
	_, denied := e.pairStart("B")
	e.post(cs, "/console/api/pair/approve", map[string]any{"user_code": approved, "password": testPassword})
	e.post(cs, "/console/api/pair/deny", map[string]any{"user_code": denied})
	for i := 0; i < 12; i++ {
		for _, code := range []string{approved, denied} {
			if x := e.post(cs, "/console/api/pair/lookup", map[string]any{"user_code": code}); x.status != 409 || x.body["error"] != "pair_not_pending" {
				t.Fatalf("lookup %s = %d %s", code, x.status, x.raw)
			}
		}
	}
	_, user := e.pairStart("C")
	if x := e.post(cs, "/console/api/pair/lookup", map[string]any{"user_code": user}); x.status != 200 {
		t.Fatalf("틀린 코드로 세어졌다: %d %s", x.status, x.raw)
	}
}

// 존재하지 않는 device_code 의 쓰레기 poll 이 같은 IP 의 정상 PC poll 을 막지 못한다.
func TestPairGarbagePollDoesNotBlockValidPoll(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	dev, _ := e.pairStart("PC")
	for i := 0; i < 200; i++ {
		e.pairPoll(strings.Repeat("A", 42) + string(rune('A'+i%26)))
	}
	if x := e.pairPoll(strings.Repeat("B", 43)); x.status != 429 || x.body["error"] != "rate_limited" {
		t.Fatalf("쓰레기 poll 은 실패 버킷에서 막혀야 한다 = %d %v", x.status, x.body)
	}
	if p := e.pairPoll(dev); p.status != 428 {
		t.Fatalf("정상 poll = %d %v", p.status, p.body)
	}
	for i := 0; i < 3; i++ { // 유효 poll 은 요청 단위 slow_down 만 받는다
		e.clock.Advance(6 * time.Second)
		if p := e.pairPoll(dev); p.status != 428 {
			t.Fatalf("%d번째 정상 poll = %d %v", i, p.status, p.body)
		}
	}
}

// 거절된 요청은 IP 당 동시 대기 슬롯을 점유하지 않는다(poll 이 410 을 받을 상태만 남는다).
func TestPairDeniedReleasesSlot(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	cs := e.consoleLogin(e.person("frank"), "frank")
	var devs []string
	for i := 0; i < 5; i++ {
		dev, user := e.pairStart("PC")
		devs = append(devs, dev)
		if d := e.post(cs, "/console/api/pair/deny", map[string]any{"user_code": user}); d.status != 200 {
			t.Fatalf("deny = %d %s", d.status, d.raw)
		}
	}
	dev, _ := e.pairStart("PC") // 6번째: 거절된 5개가 슬롯을 잡고 있으면 429
	if p := e.pairPoll(devs[0]); p.status != 410 || p.body["error"] != "pair_denied" {
		t.Fatalf("거절 poll = %d %v", p.status, p.body)
	}
	_ = dev
}

// 승인하는 사이 요청이 만료돼 토큰을 회수할 때 시간당 발급 카운터를 되돌린다.
func TestPairOrphanRefundsIssueCounter(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	cs := e.consoleLogin(e.person("frank"), "frank")
	e.srv.SetHashHook(func() { e.clock.Advance(11 * time.Minute) })
	for i := 0; i < 3; i++ {
		_, user := e.pairStart("PC")
		if x := e.post(cs, "/console/api/pair/approve", map[string]any{"user_code": user, "password": testPassword}); x.status != 404 {
			t.Fatalf("%d번째 만료 중 승인 = %d %s", i, x.status, x.raw)
		}
	}
	e.srv.SetHashHook(nil)
	_, user := e.pairStart("PC")
	if x := e.post(cs, "/console/api/pair/approve", map[string]any{"user_code": user, "password": testPassword}); x.status != 200 {
		t.Fatalf("카운터가 돌아오지 않았다 = %d %s", x.status, x.raw)
	}
}
