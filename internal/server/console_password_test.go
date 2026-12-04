package server_test

import (
	"strings"
	"testing"
	"time"

	"baton/internal/store"
)

const newPW = "another-good-pass"

func (e *env) login(id, pw string) cresp {
	e.t.Helper()
	return e.c(creq{method: "POST", path: "/console/api/login", body: map[string]any{"id": id, "password": pw}})
}

func (e *env) newInvite(person, kind string) string {
	e.t.Helper()
	var code string
	if err := e.db.Update(func(tx *store.Tx) (err error) { code, err = tx.CreateInviteKind(person, "cli", kind); return }); err != nil {
		e.t.Fatal(err)
	}
	return code
}

func (e *env) inviteState(code string) string {
	e.t.Helper()
	var reason string
	e.db.View(func(tx *store.Tx) (err error) { _, _, reason, err = tx.InviteState(code); return })
	return reason
}

func (e *env) alive(cs csess) bool { return e.get(cs, "/console/api/me").status == 200 }

// 비밀번호는 PBKDF2 해시로만 저장되고 평문·해시가 관리자 API·감사 어디에도 나오지 않는다.
func TestPasswordHashedAndNeverExposed(t *testing.T) {
	e, ac, _ := adminEnv(t)
	code := e.newInvite("frank", store.InviteJoin)
	if r := e.c(creq{method: "POST", path: "/console/api/invite/redeem", body: map[string]any{"code": code, "id": "frank", "password": newPW}}); r.status != 200 {
		t.Fatalf("redeem = %d %s", r.status, r.raw)
	}
	var h string
	var setAt int64
	if err := e.rawDB().QueryRow(`SELECT pw_hash, pw_set_at FROM persons WHERE id='frank'`).Scan(&h, &setAt); err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(h, "$")
	if len(parts) != 4 || parts[0] != "pbkdf2-sha256" || parts[1] != "1000" || setAt == 0 || strings.Contains(h, newPW) {
		t.Fatalf("저장 형식 = %q (시험은 반복 횟수를 낮춘다)", h)
	}
	if !store.VerifyPassword(h, newPW) {
		t.Fatal("저장 해시가 비밀번호와 맞지 않는다")
	}
	list := e.aget(ac, "/console/api/admin/persons")
	aud := e.aget(ac, "/console/api/admin/audit?limit=200")
	for name, raw := range map[string][]byte{"persons": list.raw, "audit": aud.raw} {
		if strings.Contains(string(raw), newPW) || strings.Contains(string(raw), "pbkdf2") || strings.Contains(string(raw), parts[3]) {
			t.Fatalf("%s 에 비밀번호·해시: %s", name, raw)
		}
	}
	for _, a := range e.auditActions() {
		if strings.Contains(a, newPW) || strings.Contains(a, "pbkdf2") {
			t.Fatalf("감사에 비밀번호·해시: %s", a)
		}
	}
	// 같은 비밀번호도 salt 가 달라 해시가 다르다.
	e.setPW("grace")
	var h2 string
	e.rawDB().QueryRow(`SELECT pw_hash FROM persons WHERE id='grace'`).Scan(&h2)
	if h2 == h {
		t.Fatal("서로 다른 사람의 해시가 같다")
	}
}

// 로그인: 성공, 틀린 비밀번호, 없는 id, 비밀번호 미설정은 실패 응답이 모두 같다. 옛 {token} 본문은 400 이다.
func TestPasswordLogin(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	e.person("frank")
	e.person("grace") // 비밀번호 미설정
	e.setPW("frank")
	ok := e.login("frank", testPassword)
	if ok.status != 200 || ok.cookie == nil || ok.body["person"] != "frank" || ok.body["csrf"] == "" {
		t.Fatalf("성공 = %d %s", ok.status, ok.raw)
	}
	if _, has := ok.body["admin"]; has {
		t.Fatalf("개인 로그인 응답에 admin: %s", ok.raw)
	}
	var raws []string
	for _, c := range [][2]string{{"frank", "wrong-password-x"}, {"ghost", testPassword}, {"grace", testPassword}, {"FRANK ", "wrong-password-x"}} {
		x := e.login(c[0], c[1])
		if x.status != 401 || x.body["error"] != "invalid_credentials" || x.cookie != nil {
			t.Fatalf("%v = %d %s", c, x.status, x.raw)
		}
		raws = append(raws, string(x.raw))
	}
	for _, r := range raws[1:] {
		if r != raws[0] {
			t.Fatalf("실패 응답이 구분된다: %q / %q", raws[0], r)
		}
	}
	if x := e.login(" Frank", testPassword); x.status != 200 {
		t.Fatalf("아이디 공백·대소문자 정규화 = %d", x.status)
	}
	if x := e.c(creq{method: "POST", path: "/console/api/login", body: map[string]any{"token": e.mustToken("frank")}}); x.status != 400 || x.body["error"] != "invalid_request" {
		t.Fatalf("옛 token 로그인 = %d %s", x.status, x.raw)
	}
	if !e.hasAudit(`"via":"password"`) || !e.hasAudit("console.login_fail") {
		t.Fatalf("감사: %v", e.auditActions())
	}
}

// login/setup: 토큰이 그 id 의 것이어야 하고, 비밀번호가 없을 때만 한 번 된다.
func TestPasswordSetup(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	jt, mt := e.person("frank"), e.person("grace")
	old := e.consoleLogin(e.mustToken("frank"), "frank") // 비밀번호는 아래에서 지운다
	e.db.Update(func(tx *store.Tx) error { return tx.SetPassword("frank", "") })
	setup := func(id, tok, pw string) cresp {
		return e.c(creq{method: "POST", path: "/console/api/login/setup", body: map[string]any{"id": id, "token": tok, "password": pw}})
	}
	// 토큰-다른 id 401, 가짜 토큰 401(비밀번호가 이미 있는 id 여도 409 로 새지 않는다)
	if x := setup("frank", mt, newPW); x.status != 401 || x.body["error"] != "invalid_credentials" {
		t.Fatalf("다른 id 의 토큰 = %d %s", x.status, x.raw)
	}
	e.setPW("grace")
	if x := setup("grace", "btk_grace_"+strings.Repeat("Z", 43), newPW); x.status != 401 {
		t.Fatalf("가짜 토큰 + 비밀번호 있음 = %d %s", x.status, x.raw)
	}
	if x := setup("frank", jt, "short"); x.status != 400 || x.body["error"] != "weak_password" {
		t.Fatalf("약한 비밀번호 = %d %s", x.status, x.raw)
	}
	if x := setup("frank", jt, "xx-frank-xxxxx"); x.status != 400 || x.body["error"] != "weak_password" {
		t.Fatalf("id 포함 = %d %s", x.status, x.raw)
	}
	if h, _ := e.hashOf("frank"); h != "" {
		t.Fatal("거부된 setup 이 비밀번호를 정했다")
	}
	x := setup("frank", jt, newPW)
	if x.status != 200 || x.cookie == nil || x.body["person"] != "frank" {
		t.Fatalf("setup = %d %s", x.status, x.raw)
	}
	if e.alive(old) {
		t.Fatal("setup 이 다른 콘솔 세션을 지우지 않았다")
	}
	if !e.alive(csess{"frank", x.cookie.Value, x.body["csrf"].(string)}) {
		t.Fatal("setup 세션이 동작하지 않는다")
	}
	if y := setup("frank", jt, "yet-another-pw1"); y.status != 409 || y.body["error"] != "password_exists" {
		t.Fatalf("두 번째 = %d %s", y.status, y.raw)
	}
	if y := e.login("frank", newPW); y.status != 200 {
		t.Fatalf("setup 비밀번호로 로그인 = %d", y.status)
	}
	// 토큰은 그대로 쓸 수 있다.
	if y := e.do("GET", "/v1/directory", jt, "", nil); y.status != 200 {
		t.Fatalf("토큰 = %d", y.status)
	}
	if !e.hasAudit(`"via":"setup"`) {
		t.Fatalf("감사: %v", e.auditActions())
	}
}

// 가입 초대 redeem: id 불일치·약한 비밀번호·종류 불일치는 코드를 소모하지 않고, 성공하면 토큰·비밀번호·세션이 한꺼번에 바뀐다.
func TestPasswordRedeem(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	oldTok := e.person("frank")
	e.person("grace")
	oldCS := e.consoleLogin(oldTok, "frank")
	code := e.newInvite("frank", store.InviteJoin)
	rd := func(code, id, pw string) cresp {
		return e.c(creq{method: "POST", path: "/console/api/invite/redeem", body: map[string]any{"code": code, "id": id, "password": pw}})
	}
	if x := rd(code, "grace", newPW); x.status != 400 || x.body["error"] != "wrong_id" {
		t.Fatalf("id 불일치 = %d %s", x.status, x.raw)
	}
	if e.inviteState(code) != "" {
		t.Fatal("id 불일치가 코드를 소모했다")
	}
	if x := rd(code, "frank", "short"); x.status != 400 || x.body["error"] != "weak_password" {
		t.Fatalf("약함 = %d %s", x.status, x.raw)
	}
	if e.inviteState(code) != "" {
		t.Fatal("약한 비밀번호가 코드를 소모했다")
	}
	resetCode := e.newInvite("frank", store.InviteReset)
	if x := rd(resetCode, "frank", newPW); x.status != 400 || x.body["error"] != "invite_invalid" || e.inviteState(resetCode) != "" {
		t.Fatalf("재설정 코드로 가입 = %d %s", x.status, x.raw)
	}
	x := rd(code, "frank", newPW)
	newTok, _ := x.body["token"].(string)
	if x.status != 200 || x.cookie == nil || !strings.HasPrefix(newTok, "btk_frank_") || x.body["ca_sha256"] == nil {
		t.Fatalf("redeem = %d %s", x.status, x.raw)
	}
	if y := e.do("GET", "/v1/directory", oldTok, "", nil); y.status != 401 {
		t.Fatalf("옛 토큰 = %d", y.status)
	}
	if y := e.do("GET", "/v1/directory", newTok, "", nil); y.status != 200 {
		t.Fatalf("새 토큰 = %d", y.status)
	}
	if e.alive(oldCS) {
		t.Fatal("옛 콘솔 세션이 살아 있다")
	}
	if !e.alive(csess{"frank", x.cookie.Value, x.body["csrf"].(string)}) {
		t.Fatal("새 세션 무효")
	}
	if y := e.login("frank", newPW); y.status != 200 {
		t.Fatalf("새 비밀번호 로그인 = %d", y.status)
	}
	if y := e.login("frank", testPassword); y.status != 401 {
		t.Fatalf("옛 비밀번호 = %d", y.status)
	}
	if y := rd(code, "frank", newPW); y.status != 400 {
		t.Fatalf("재사용 = %d", y.status)
	}
	if !e.hasAudit("password.set") || !e.hasAudit("token.issue") {
		t.Fatalf("감사: %v", e.auditActions())
	}
}

// 재설정 초대: 토큰이 틀리면 401 이고 코드는 남는다. 맞으면 비밀번호만 바뀌고 토큰은 유지, 다른 세션은 끊긴다.
func TestPasswordResetInvite(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	jt, mt := e.person("frank"), e.person("grace")
	other := e.consoleLogin(jt, "frank")
	code := e.newInvite("frank", store.InviteReset)
	if !strings.HasPrefix(code, "btr_") {
		t.Fatalf("접두 %q", code)
	}
	rs := func(code, id, tok, pw string) cresp {
		return e.c(creq{method: "POST", path: "/console/api/invite/reset", body: map[string]any{"code": code, "id": id, "token": tok, "password": pw}})
	}
	if x := rs(code, "frank", mt, newPW); x.status != 401 || x.body["error"] != "invalid_credentials" { // 남의 토큰
		t.Fatalf("토큰 틀림 = %d %s", x.status, x.raw)
	}
	if x := rs(code, "frank", "btk_frank_"+strings.Repeat("Q", 43), newPW); x.status != 401 {
		t.Fatalf("가짜 토큰 = %d", x.status)
	}
	if e.inviteState(code) != "" {
		t.Fatal("토큰이 틀렸는데 코드가 소모됐다")
	}
	if x := rs(code, "grace", mt, newPW); x.status != 400 || x.body["error"] != "wrong_id" { // id 불일치
		t.Fatalf("id 불일치 = %d %s", x.status, x.raw)
	}
	if x := rs(code, "frank", jt, "short"); x.status != 400 || x.body["error"] != "weak_password" || e.inviteState(code) != "" {
		t.Fatalf("약함 = %d %s", x.status, x.raw)
	}
	if x := rs("btr_"+strings.Repeat("N", 43), "frank", jt, newPW); x.status != 400 {
		t.Fatalf("없는 코드 = %d", x.status)
	}
	joinCode := e.newInvite("frank", store.InviteJoin)
	if x := rs(joinCode, "frank", jt, newPW); x.status != 400 || e.inviteState(joinCode) != "" {
		t.Fatalf("가입 코드로 재설정 = %d", x.status)
	}
	x := rs(code, "frank", jt, newPW)
	if x.status != 200 || x.cookie == nil || x.body["person"] != "frank" {
		t.Fatalf("reset = %d %s", x.status, x.raw)
	}
	if _, has := x.body["token"]; has {
		t.Fatalf("재설정 응답에 토큰: %s", x.raw)
	}
	if y := e.do("GET", "/v1/directory", jt, "", nil); y.status != 200 {
		t.Fatalf("토큰이 유지돼야 한다 = %d", y.status)
	}
	if e.alive(other) {
		t.Fatal("다른 콘솔 세션이 남았다")
	}
	if !e.alive(csess{"frank", x.cookie.Value, x.body["csrf"].(string)}) {
		t.Fatal("새 세션 무효")
	}
	if y := e.login("frank", newPW); y.status != 200 {
		t.Fatalf("새 비밀번호 = %d", y.status)
	}
	if y := e.login("frank", testPassword); y.status != 401 {
		t.Fatalf("옛 비밀번호 = %d", y.status)
	}
	if y := rs(code, "frank", jt, "third-good-pass"); y.status != 400 {
		t.Fatalf("재사용 = %d", y.status)
	}
	if !e.hasAudit(`"kind":"reset"`) || !e.hasAudit(`"via":"reset"`) {
		t.Fatalf("감사: %v", e.auditActions())
	}
}

func TestPasswordChange(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	tok := e.person("frank")
	a := e.consoleLogin(tok, "frank")
	b := e.consoleLogin(tok, "frank")
	ch := func(cs csess, cur, nw string) cresp {
		return e.post(cs, "/console/api/password/change", map[string]any{"current": cur, "new": nw})
	}
	if x := ch(a, "wrong-password-x", newPW); x.status != 401 || x.body["error"] != "invalid_credentials" {
		t.Fatalf("현재 틀림 = %d %s", x.status, x.raw)
	}
	if x := ch(a, testPassword, "short"); x.status != 400 || x.body["error"] != "weak_password" {
		t.Fatalf("약함 = %d %s", x.status, x.raw)
	}
	if x := e.c(creq{method: "POST", path: "/console/api/password/change", cookie: a.cookie, body: map[string]any{"current": testPassword, "new": newPW}}); x.status != 403 {
		t.Fatalf("CSRF 없음 = %d", x.status)
	}
	if x := ch(a, testPassword, newPW); x.status != 200 || x.body["tokens_revoked"].(float64) != 1 {
		t.Fatalf("변경 = %d %s", x.status, x.raw)
	}
	if x := e.do("GET", "/v1/directory", tok, "", nil); x.status != 401 {
		t.Fatalf("기본(revoke_tokens)이면 이 세션에 묶이지 않은 토큰이 회수돼야 한다: %d", x.status)
	}
	if !e.alive(a) || e.alive(b) {
		t.Fatalf("현재 세션 유지=%v 다른 세션 삭제=%v", e.alive(a), !e.alive(b))
	}
	if e.login("frank", testPassword).status != 401 || e.login("frank", newPW).status != 200 {
		t.Fatal("비밀번호가 바뀌지 않았다")
	}
	if !e.hasAudit("password.change") {
		t.Fatalf("감사: %v", e.auditActions())
	}
}

// 토큰 재발급은 현재 비밀번호를 확인한다. 틀린 비밀번호는 실패 한도(아이디 10회)에 세어진다.
func TestPasswordReissueConfirm(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	tok := e.person("frank")
	a := e.consoleLogin(tok, "frank")
	for i := 0; i < 10; i++ {
		if x := e.post(a, "/console/api/token/reissue", map[string]any{"password": "wrong-password-x"}); x.status != 401 {
			t.Fatalf("%d번째 = %d", i, x.status)
		}
	}
	if x := e.post(a, "/console/api/token/reissue", map[string]any{"password": testPassword}); x.status != 429 {
		t.Fatalf("한도 뒤 = %d", x.status)
	}
	if x := e.do("GET", "/v1/directory", tok, "", nil); x.status != 200 {
		t.Fatal("거부된 재발급이 토큰을 바꿨다")
	}
}

// 본문·제목의 재설정 초대 코드(btr_)도 DLP 로 거부하고 실재하는 대기 초대는 폐기한다.
func TestDLPBlocksResetInviteCode(t *testing.T) {
	e, a, b, _, _, _ := consoleTrio(t)
	fake := "btr_" + strings.Repeat("Q", 43)
	if r := e.send(a, map[string]any{"to": []string{b.name}, "text": "코드 " + fake}); r.status != 422 || r.body["error"] != "dlp_blocked" {
		t.Fatalf("가짜 btr = %d %v", r.status, r.body)
	}
	if e.hasAudit("invite.dlp_revoked") {
		t.Fatal("가짜 코드에 폐기 감사")
	}
	code := e.newInvite("grace", store.InviteReset)
	if r := e.send(a, map[string]any{"to": []string{b.name}, "subject": "x " + code}); r.status != 422 || r.body["error"] != "dlp_blocked" {
		t.Fatalf("실제 btr = %d %v", r.status, r.body)
	}
	if !e.hasAudit("invite.dlp_revoked") || e.inviteState(code) != store.InviteRevoked {
		t.Fatal("실제 재설정 초대가 폐기되지 않았다")
	}
}

// 관리자 재설정 링크: btr_ 링크 발급, 감사 kind=reset, 가입 초대와 종류별로 공존한다.
func TestAdminResetLink(t *testing.T) {
	e, ac, _ := adminEnv(t)
	join := e.apost(ac, "/console/api/admin/persons/frank/invite", map[string]any{}).body["invite_url"].(string)
	r := e.apost(ac, "/console/api/admin/persons/frank/reset", map[string]any{})
	url, _ := r.body["reset_url"].(string)
	host := strings.TrimPrefix(e.ts.URL, "https://")
	if r.status != 200 || r.hdr.Get("Cache-Control") != "no-store" || !strings.HasPrefix(url, "https://"+host+"/console/reset#btr_") || r.body["expires_at"] == "" {
		t.Fatalf("reset = %d %s", r.status, r.raw)
	}
	code := url[strings.Index(url, "#")+1:]
	if e.inviteState(code) != "" || e.inviteState(join[strings.Index(join, "#")+1:]) != "" {
		t.Fatal("재설정 링크가 가입 초대를 폐기했거나 코드가 대기 상태가 아니다")
	}
	var by string
	e.rawDB().QueryRow(`SELECT created_by FROM invites WHERE hash=?`, store.HashToken(code)).Scan(&by)
	if by != "boss" {
		t.Fatalf("created_by = %q", by)
	}
	r2 := e.apost(ac, "/console/api/admin/persons/frank/reset", map[string]any{})
	if e.inviteState(code) != store.InviteRevoked || r2.body["reset_url"] == url { // 같은 종류는 재발급하면 이전 것이 폐기
		t.Fatal("이전 재설정 링크가 남았다")
	}
	if x := e.apost(ac, "/console/api/admin/persons/ghost/reset", map[string]any{}); x.status != 404 {
		t.Fatalf("없는 사람 = %d", x.status)
	}
	if !e.hasAudit(`"kind":"reset"`) {
		t.Fatalf("감사: %v", e.auditActions())
	}
	// 가입 초대 목록 표시는 재설정 링크에 덮이지 않는다.
	for _, p := range e.aget(ac, "/console/api/admin/persons").body["people"].([]any) {
		if m := p.(map[string]any); m["id"] == "frank" && m["invite"].(map[string]any)["state"] != "pending" {
			t.Fatalf("frank = %v", m)
		}
	}
}
