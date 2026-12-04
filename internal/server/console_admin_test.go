package server_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"baton/internal/store"
)

// hashOf 는 사람의 저장된 비밀번호 해시를 읽는다.
func (e *env) hashOf(person string) (string, bool) {
	e.t.Helper()
	var h string
	var ok bool
	if err := e.db.View(func(tx *store.Tx) (err error) { h, ok, err = tx.PasswordHash(person); return }); err != nil {
		e.t.Fatal(err)
	}
	return h, ok
}

func (e *env) setAdmin(person string, on bool) {
	e.t.Helper()
	if err := e.db.Update(func(tx *store.Tx) error { return tx.SetPersonAdmin(person, on) }); err != nil {
		e.t.Fatal(err)
	}
}

// adminEnv 는 관리자 boss(토큰 없음, 관리 세션)와 일반 사람 frank·grace 를 만들고 grace 의 개인 콘솔 세션을 돌려준다.
func adminEnv(t *testing.T) (e *env, ac asess, mc csess) {
	e = newEnv(t, 300*time.Millisecond, time.Millisecond)
	e.person("frank")
	mt := e.person("grace")
	return e, e.adminLogin("boss"), e.consoleLogin(mt, "grace")
}

// 관리 세션은 개인 로그인과 별개다: 쿠키·헤더가 다르고, 서로의 세션으로는 상대 API 를 쓸 수 없다.
func TestConsoleAdminSessionIndependent(t *testing.T) {
	e, ac, mc := adminEnv(t)
	// 개인 로그인 없이도 관리 세션만으로 관리 API 를 쓴다.
	r := e.c(creq{method: "POST", path: "/console/api/admin/login", body: map[string]any{"id": "boss", "password": testPassword}})
	ck := r.cookie
	if r.status != 200 || r.body["admin_id"] != "boss" || r.body["csrf"] == "" || r.body["expires_at"] == "" ||
		ck == nil || ck.Name != "__Host-baton_admin" || !ck.HttpOnly || !ck.Secure || ck.SameSite != http.SameSiteStrictMode || ck.Path != "/" || ck.Domain != "" || ck.MaxAge != 7200 {
		t.Fatalf("admin login = %d %s %+v", r.status, r.raw, ck)
	}
	if x := e.aget(ac, "/console/api/admin/me"); x.status != 200 || x.body["admin_id"] != "boss" || x.body["csrf"] != ac.csrf {
		t.Fatalf("admin/me = %d %s", x.status, x.raw)
	}
	if x := e.aget(ac, "/console/api/admin/persons"); x.status != 200 {
		t.Fatalf("관리 목록 = %d", x.status)
	}
	// 개인 세션(grace)으로는 관리 API 불가, 관리 세션으로는 개인 API 불가.
	if x := e.c(creq{method: "GET", path: "/console/api/admin/persons", cookie: mc.cookie, csrf: mc.csrf}); x.status != 401 || x.body["error"] != "admin_session_invalid" {
		t.Fatalf("개인 세션으로 관리 = %d %s", x.status, x.raw)
	}
	if x := e.c(creq{method: "GET", path: "/console/api/team", cookie: ac.cookie, csrf: ac.csrf}); x.status != 401 {
		t.Fatalf("관리 쿠키로 개인 API = %d", x.status)
	}
	if x := e.c(creq{method: "GET", path: "/console/api/me", acookie: ac.cookie, acsrf: ac.csrf}); x.status != 401 {
		t.Fatalf("관리 쿠키로 me = %d", x.status)
	}
	// 개인 me 에는 admin 필드가 없다.
	if x := e.get(mc, "/console/api/me"); x.status != 200 {
		t.Fatalf("개인 me = %d", x.status)
	} else if _, has := x.body["admin"]; has {
		t.Fatalf("me 에 admin 필드: %s", x.raw)
	}
	// 헤더: X-Admin-CSRF 없음·개인 CSRF 는 403.
	if x := e.c(creq{method: "GET", path: "/console/api/admin/persons", acookie: ac.cookie}); x.status != 403 || x.body["error"] != "csrf_invalid" {
		t.Fatalf("CSRF 없음 = %d %s", x.status, x.raw)
	}
	if x := e.c(creq{method: "GET", path: "/console/api/admin/persons", acookie: ac.cookie, acsrf: mc.csrf}); x.status != 403 {
		t.Fatalf("개인 CSRF = %d", x.status)
	}
	if x := e.c(creq{method: "GET", path: "/console/api/admin/persons", acookie: ac.cookie, csrf: ac.csrf}); x.status != 403 {
		t.Fatalf("X-CSRF-Token 으로는 안 된다 = %d", x.status)
	}
	// 로그아웃은 관리 세션만 끊고 개인 세션은 그대로다.
	if x := e.apost(ac, "/console/api/admin/logout", nil); x.status != 204 || x.cookie == nil || x.cookie.MaxAge >= 0 {
		t.Fatalf("admin logout = %d %+v", x.status, x.cookie)
	}
	if x := e.aget(ac, "/console/api/admin/me"); x.status != 401 || x.body["error"] != "admin_session_invalid" {
		t.Fatalf("로그아웃 뒤 = %d %s", x.status, x.raw)
	}
	if x := e.get(mc, "/console/api/me"); x.status != 200 {
		t.Fatalf("관리 로그아웃이 개인 세션을 끊었다 = %d", x.status)
	}
	// 2시간 뒤 만료(연장 없음).
	ac2 := e.adminLogin("boss")
	e.clock.Advance(2*time.Hour - time.Minute)
	if x := e.aget(ac2, "/console/api/admin/me"); x.status != 200 {
		t.Fatalf("만료 전 = %d", x.status)
	}
	e.clock.Advance(2 * time.Minute)
	if x := e.aget(ac2, "/console/api/admin/me"); x.status != 401 {
		t.Fatalf("만료 후 = %d", x.status)
	}
	if !e.hasAudit("admin.login") || !e.hasAudit("admin.logout") {
		t.Fatalf("감사: %v", e.auditActions())
	}
}

// 관리 로그인 실패: 비밀번호 틀림·비관리자 id·없는 id 가 모두 같은 401 이고, 관리자 id 는 개인 로그인·setup·redeem·reset 이 안 된다.
func TestConsoleAdminLoginFailuresAndAdminIDBlocked(t *testing.T) {
	e, ac, _ := adminEnv(t)
	login := func(path string, body map[string]any) cresp {
		return e.c(creq{method: "POST", path: path, body: body})
	}
	var first []byte
	for _, b := range []map[string]any{
		{"id": "boss", "password": "wrong-password-x"},
		{"id": "grace", "password": testPassword}, // 비밀번호가 맞아도 관리자가 아니다
		{"id": "nobody", "password": testPassword},
	} {
		x := login("/console/api/admin/login", b)
		if x.status != 401 || x.body["error"] != "invalid_credentials" {
			t.Fatalf("%v = %d %s", b, x.status, x.raw)
		}
		if first == nil {
			first = x.raw
		} else if string(first) != string(x.raw) {
			t.Fatalf("실패 응답이 다르다: %s / %s", first, x.raw)
		}
	}
	// 관리자 id 로 개인 로그인(비밀번호가 맞아도)은 막힌다.
	if x := login("/console/api/login", map[string]any{"id": "boss", "password": testPassword}); x.status != 401 || x.body["error"] != "invalid_credentials" {
		t.Fatalf("관리자 개인 로그인 = %d %s", x.status, x.raw)
	}
	// 관리자 id 로 setup·redeem·reset 도 막힌다(토큰·초대를 임의로 만들어 둔 경우에도).
	var tok, join, reset string
	if err := e.db.Update(func(tx *store.Tx) (err error) {
		if tok, err = tx.IssueToken("boss"); err != nil {
			return
		}
		if join, err = tx.CreateInvite("boss", "cli"); err != nil {
			return
		}
		reset, err = tx.CreateInviteKind("boss", "cli", store.InviteReset)
		return
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.db.Update(func(tx *store.Tx) error { return tx.SetPassword("boss", "") }); err != nil {
		t.Fatal(err)
	}
	if x := login("/console/api/login/setup", map[string]any{"id": "boss", "token": tok, "password": "another-good-pass"}); x.status != 401 {
		t.Fatalf("관리자 setup = %d %s", x.status, x.raw)
	}
	if x := login("/console/api/invite/redeem", map[string]any{"code": join, "id": "boss", "password": "another-good-pass"}); x.status != 400 {
		t.Fatalf("관리자 redeem = %d %s", x.status, x.raw)
	}
	if x := login("/console/api/invite/reset", map[string]any{"code": reset, "id": "boss", "token": tok, "password": "another-good-pass"}); x.status != 401 { // 개인 로그인 계열에 관리자 id 는 401(세지 않는다)
		t.Fatalf("관리자 reset = %d %s", x.status, x.raw)
	}
	if h, _ := e.hashOf("boss"); h != "" {
		t.Fatal("관리자에게 웹으로 비밀번호가 설정됐다")
	}
	_ = ac
}

// 관리 세션이 없으면 모든 관리 엔드포인트가 401 admin_session_invalid 다. CLI 로 권한을 회수하면 바로 401 이다.
func TestConsoleAdminRequiresAdminSession(t *testing.T) {
	e, ac, mc := adminEnv(t)
	type call struct {
		method, path string
		body         any
	}
	calls := []call{
		{"GET", "/console/api/admin/persons", nil},
		{"POST", "/console/api/admin/persons", map[string]any{"id": "carol"}},
		{"POST", "/console/api/admin/persons/frank/invite", map[string]any{}},
		{"POST", "/console/api/admin/persons/frank/reset", map[string]any{}},
		{"POST", "/console/api/admin/persons/frank/invite/revoke", map[string]any{}},
		{"POST", "/console/api/admin/persons/frank/tokens/revoke", map[string]any{"confirm": "frank"}},
		{"GET", "/console/api/admin/audit", nil},
	}
	for _, c := range calls {
		if r := e.c(creq{method: c.method, path: c.path, cookie: mc.cookie, csrf: mc.csrf, body: c.body}); r.status != 401 || r.body["error"] != "admin_session_invalid" {
			t.Fatalf("관리 세션 없음 %s %s = %d %s", c.method, c.path, r.status, r.raw)
		}
	}
	if r := e.aget(ac, "/console/api/admin/persons"); r.status != 200 {
		t.Fatalf("관리자 = %d %s", r.status, r.raw)
	}
	e.setAdmin("boss", false) // CLI 회수와 같은 DB 쓰기
	for _, c := range calls {
		if r := e.c(creq{method: c.method, path: c.path, acookie: ac.cookie, acsrf: ac.csrf, body: c.body}); r.status != 401 || r.body["error"] != "admin_session_invalid" {
			t.Fatalf("회수 직후 %s %s = %d %s", c.method, c.path, r.status, r.raw)
		}
	}
	if e.hasAudit("person.add") {
		t.Fatal("거부된 요청이 사람을 추가했다")
	}
	// CSRF 없음 403(관리자 복구 뒤 같은 세션은 이미 지워져 401).
	e.setAdmin("boss", true)
	ac = e.adminLogin("boss")
	if r := e.c(creq{method: "POST", path: "/console/api/admin/persons", acookie: ac.cookie, body: map[string]any{"id": "carol"}}); r.status != 403 || r.body["error"] != "csrf_invalid" {
		t.Fatalf("CSRF 없음(관리자) = %d %s", r.status, r.raw)
	}
}

func TestConsoleAdminAddPersonInviteRedeem(t *testing.T) {
	e, ac, _ := adminEnv(t)
	r := e.apost(ac, "/console/api/admin/persons", map[string]any{"id": "carol"})
	if r.status != 201 || r.hdr.Get("Cache-Control") != "no-store" {
		t.Fatalf("add = %d %s", r.status, r.raw)
	}
	url, _ := r.body["invite_url"].(string)
	host := strings.TrimPrefix(e.ts.URL, "https://")
	prefix := "https://" + host + "/console/invite#bti_"
	if !strings.HasPrefix(url, prefix) || r.body["id"] != "carol" || r.body["expires_at"] == "" {
		t.Fatalf("add 응답 = %s", r.raw)
	}
	if _, ok := r.body["ca_sha256"]; !ok {
		t.Fatal("ca_sha256 없음")
	}
	code := strings.TrimPrefix(url, "https://"+host+"/console/invite#")
	// 코드는 평문으로 저장되지 않고 해시만 저장된다.
	var n int
	if err := e.rawDB().QueryRow(`SELECT COUNT(*) FROM invites WHERE hash=? AND person='carol'`, store.HashToken(code)).Scan(&n); err != nil || n != 1 {
		t.Fatalf("해시 행 = %d %v", n, err)
	}
	if err := e.rawDB().QueryRow(`SELECT COUNT(*) FROM invites WHERE hash=?`, code).Scan(&n); err != nil || n != 0 {
		t.Fatalf("평문 저장 = %d %v", n, err)
	}
	// 목록: 대기 초대.
	l := e.aget(ac, "/console/api/admin/persons")
	var carol map[string]any
	for _, p := range l.body["people"].([]any) {
		if m := p.(map[string]any); m["id"] == "carol" {
			carol = m
		}
	}
	inv, _ := carol["invite"].(map[string]any)
	if carol == nil || carol["admin"] != false || carol["active_tokens"].(float64) != 0 || carol["password_set"] != false || inv["state"] != "pending" || inv["expires_at"] == "" || inv["used_at"] != "" {
		t.Fatalf("목록 carol = %v", carol)
	}
	// redeem 성공.
	rd := e.c(creq{method: "POST", path: "/console/api/invite/redeem", body: map[string]any{"code": code, "id": "carol", "password": testPassword}})
	if rd.status != 200 || !strings.HasPrefix(rd.body["token"].(string), "btk_carol_") {
		t.Fatalf("redeem = %d %s", rd.status, rd.raw)
	}
	l = e.aget(ac, "/console/api/admin/persons")
	for _, p := range l.body["people"].([]any) {
		if m := p.(map[string]any); m["id"] == "carol" {
			if m["invite"].(map[string]any)["state"] != "used" || m["active_tokens"].(float64) != 1 || m["password_set"] != true {
				t.Fatalf("사용 후 carol = %v", m)
			}
		}
	}
	// 중복 409, 잘못된 id 400.
	if x := e.apost(ac, "/console/api/admin/persons", map[string]any{"id": "carol"}); x.status != 409 || x.body["error"] != "person_exists" {
		t.Fatalf("중복 = %d %s", x.status, x.raw)
	}
	for _, id := range []string{"", "A", "x", "has space", "1abc", "waytoolongidentifier"} {
		if x := e.apost(ac, "/console/api/admin/persons", map[string]any{"id": id}); x.status != 400 {
			t.Fatalf("id %q = %d", id, x.status)
		}
	}
	// admin 필드는 값과 무관하게 거부하고 사람도 만들지 않는다. 정상 추가는 항상 admin=0.
	for _, v := range []bool{true, false} {
		if x := e.apost(ac, "/console/api/admin/persons", map[string]any{"id": "dave", "admin": v}); x.status != 400 || x.body["error"] != "invalid_request" {
			t.Fatalf("admin=%v = %d %s", v, x.status, x.raw)
		}
	}
	var adm, exists bool
	e.db.View(func(tx *store.Tx) (err error) { exists, err = tx.PersonExists("dave"); return })
	if exists {
		t.Fatal("거부된 요청이 dave 를 만들었다")
	}
	if x := e.apost(ac, "/console/api/admin/persons", map[string]any{"id": "dave"}); x.status != 201 {
		t.Fatalf("dave 추가 = %d %s", x.status, x.raw)
	}
	e.db.View(func(tx *store.Tx) (err error) { adm, err = tx.PersonAdmin("dave"); return })
	if adm {
		t.Fatal("dave 가 admin 이다")
	}
	// 감사: actor=관리자, via=console, 코드 평문 없음.
	var found bool
	e.db.View(func(tx *store.Tx) error {
		rows, _ := tx.ListAudit(100)
		for _, a := range rows {
			if strings.Contains(a.Detail+a.Target, code) {
				t.Fatal("감사에 코드 평문")
			}
			if a.Action == "person.add" && a.Target == "carol" && a.Actor == "boss" && strings.Contains(a.Detail, `"via":"console"`) {
				found = true
			}
		}
		return nil
	})
	if !found || !e.hasAudit("invite.create") {
		t.Fatalf("감사 없음: %v", e.auditActions())
	}
}

func TestConsoleAdminInviteReissueRevoke(t *testing.T) {
	e, ac, _ := adminEnv(t)
	first := e.apost(ac, "/console/api/admin/persons", map[string]any{"id": "carol"}).body["invite_url"].(string)
	second := e.apost(ac, "/console/api/admin/persons/carol/invite", map[string]any{})
	if second.status != 200 || second.hdr.Get("Cache-Control") != "no-store" || second.body["invite_url"] == first {
		t.Fatalf("재발행 = %d %s", second.status, second.raw)
	}
	codeOf := func(u string) string { return u[strings.Index(u, "#")+1:] }
	if x := e.c(creq{method: "POST", path: "/console/api/invite/redeem", body: map[string]any{"code": codeOf(first), "id": "carol", "password": testPassword}}); x.status != 400 || x.body["error"] != "invite_invalid" {
		t.Fatalf("이전 코드 = %d %s", x.status, x.raw)
	}
	if x := e.apost(ac, "/console/api/admin/persons/carol/invite/revoke", map[string]any{}); x.status != 200 || x.body["revoked"].(float64) != 1 {
		t.Fatalf("revoke = %d %s", x.status, x.raw)
	}
	if x := e.apost(ac, "/console/api/admin/persons/carol/invite/revoke", map[string]any{}); x.body["revoked"].(float64) != 0 {
		t.Fatalf("두 번째 revoke = %s", x.raw)
	}
	if x := e.c(creq{method: "POST", path: "/console/api/invite/redeem", body: map[string]any{"code": codeOf(second.body["invite_url"].(string)), "id": "carol", "password": testPassword}}); x.status != 400 {
		t.Fatalf("폐기된 코드 = %d", x.status)
	}
	l := e.aget(ac, "/console/api/admin/persons")
	for _, p := range l.body["people"].([]any) {
		if m := p.(map[string]any); m["id"] == "carol" && m["invite"].(map[string]any)["state"] != "revoked" {
			t.Fatalf("carol = %v", m)
		}
	}
	if x := e.apost(ac, "/console/api/admin/persons/ghost/invite", map[string]any{}); x.status != 404 {
		t.Fatalf("없는 사람 = %d", x.status)
	}
}

func TestConsoleAdminRevokeTokens(t *testing.T) {
	e, ac, _ := adminEnv(t)
	ct := e.person("carol")
	s := e.register(ct, "c1", "ws", "web")
	cc := e.consoleLogin(ct, "carol")
	if x := e.apost(ac, "/console/api/admin/persons/carol/tokens/revoke", map[string]any{"confirm": "nope"}); x.status != 400 || x.body["error"] != "confirm_mismatch" {
		t.Fatalf("confirm = %d %s", x.status, x.raw)
	}
	if x := e.apost(ac, "/console/api/admin/persons/boss/tokens/revoke", map[string]any{"confirm": "boss"}); x.status != 400 || x.body["error"] != "cannot_target_self" {
		t.Fatalf("자기 자신 = %d %s", x.status, x.raw)
	}
	if x := e.aget(ac, "/console/api/admin/me"); x.status != 200 {
		t.Fatalf("관리 세션 유지 = %d", x.status)
	}
	inv := e.apost(ac, "/console/api/admin/persons/carol/invite", map[string]any{}).body["invite_url"].(string)
	x := e.apost(ac, "/console/api/admin/persons/carol/tokens/revoke", map[string]any{"confirm": "carol"})
	if x.status != 200 || x.body["revoked"].(float64) != 1 || x.body["invites_revoked"].(float64) != 1 {
		t.Fatalf("revoke = %d %s", x.status, x.raw)
	}
	if r := e.c(creq{method: "POST", path: "/console/api/invite/redeem", body: map[string]any{"code": inv[strings.Index(inv, "#")+1:], "id": "carol", "password": testPassword}}); r.status != 400 {
		t.Fatalf("회수 뒤 남은 초대 redeem = %d", r.status)
	}
	if r := e.do("GET", "/v1/directory", ct, "", nil); r.status != 401 {
		t.Fatalf("/v1 = %d", r.status)
	}
	if r := e.get(cc, "/console/api/me"); r.status != 401 {
		t.Fatalf("콘솔 = %d", r.status)
	}
	// 전부 회수는 비밀번호도 지운다: 옛 비밀번호로는 로그인되지 않는다(복구는 새 가입 초대).
	if r := e.c(creq{method: "POST", path: "/console/api/login", body: map[string]any{"id": "carol", "password": testPassword}}); r.status != 401 {
		t.Fatalf("회수 뒤 로그인 = %d", r.status)
	}
	if r := e.do("POST", "/v1/sessions/heartbeat", ct, s.key, nil); r.status == 200 {
		t.Fatalf("세션 하트비트 = %d", r.status)
	}
	var live int
	e.db.View(func(tx *store.Tx) error {
		l, _ := tx.LiveSessions("carol", "", "")
		live = len(l)
		return nil
	})
	if live != 0 {
		t.Fatalf("살아 있는 세션 = %d", live)
	}
	var ok bool
	e.db.View(func(tx *store.Tx) error {
		rows, _ := tx.ListAudit(50)
		for _, a := range rows {
			if a.Action == "token.revoke" && a.Actor == "boss" && a.Target == "carol" && strings.Contains(a.Detail, `"via":"console"`) {
				ok = true
			}
		}
		return nil
	})
	if !ok {
		t.Fatalf("감사 없음: %v", e.auditActions())
	}
}

func TestConsoleAdminAudit(t *testing.T) {
	e, ac, _ := adminEnv(t)
	e.apost(ac, "/console/api/admin/persons", map[string]any{"id": "carol"})
	r := e.aget(ac, "/console/api/admin/audit?limit=2")
	es, _ := r.body["entries"].([]any)
	if r.status != 200 || len(es) != 2 || r.body["next_before"].(float64) == 0 {
		t.Fatalf("audit 1쪽 = %d %s", r.status, r.raw)
	}
	first := es[0].(map[string]any)
	for _, k := range []string{"at", "actor", "action", "target", "ip", "detail"} {
		if _, ok := first[k]; !ok {
			t.Fatalf("키 %s 없음: %v", k, first)
		}
	}
	if first["action"] != "invite.create" || first["actor"] != "boss" {
		t.Fatalf("최신 항목 = %v", first)
	}
	nb := int(r.body["next_before"].(float64))
	r2 := e.aget(ac, fmt.Sprintf("/console/api/admin/audit?limit=200&before=%d", nb))
	if r2.status != 200 || r2.body["next_before"].(float64) != 0 || len(r2.body["entries"].([]any)) == 0 {
		t.Fatalf("audit 2쪽 = %s", r2.raw)
	}
	if x := e.aget(ac, "/console/api/admin/audit?limit=0"); x.status != 400 {
		t.Fatalf("limit=0 = %d", x.status)
	}
}

func TestConsoleTeamStateAndQueryFilter(t *testing.T) {
	e, a, b, jc, mc, _ := consoleTrio(t)
	ids := map[string]string{}
	send := func(label string, body map[string]any) {
		body["to"] = []string{b.name}
		ids[label] = e.send(a, body).body["id"].(string)
	}
	send("pending", map[string]any{})
	send("read", map[string]any{})
	send("acked", map[string]any{"ack_required": true})
	send("expired", map[string]any{"ttl_seconds": 1})
	send("awaiting", map[string]any{"ack_required": true})
	if x := e.get(mc, "/console/api/messages/"+ids["read"]); x.status != 200 {
		t.Fatalf("read = %d", x.status)
	}
	if x := e.post(mc, "/console/api/messages/"+ids["acked"]+"/ack", nil); x.status != 204 {
		t.Fatalf("ack = %d", x.status)
	}
	e.clock.Advance(time.Minute)

	want := map[string][]string{
		"pending": {"pending", "awaiting"}, "read": {"read"}, "acked": {"acked"}, "expired": {"expired"},
		"delivered": {}, "rejected": {},
	}
	for st, labels := range want {
		r := e.get(jc, "/console/api/team?state="+st)
		ms, _ := r.body["messages"].([]any)
		if r.status != 200 || len(ms) != len(labels) {
			t.Fatalf("state=%s = %d %s", st, r.status, r.raw)
		}
		for _, m := range ms {
			if m.(map[string]any)["state"] != st {
				t.Fatalf("state=%s 에 %v", st, m)
			}
		}
	}
	// pending 필터 + 페이지: limit=1 이면 next_before 로 나머지 한 건이 나온다.
	p1 := e.get(jc, "/console/api/team?state=pending&limit=1")
	if len(p1.body["messages"].([]any)) != 1 || p1.body["messages"].([]any)[0].(map[string]any)["id"] != ids["awaiting"] || p1.body["next_before"].(float64) == 0 {
		t.Fatalf("pending 1쪽 = %s", p1.raw)
	}
	p2 := e.get(jc, fmt.Sprintf("/console/api/team?state=pending&limit=1&before=%d", int(p1.body["next_before"].(float64))))
	if len(p2.body["messages"].([]any)) != 1 || p2.body["messages"].([]any)[0].(map[string]any)["id"] != ids["pending"] || p2.body["next_before"].(float64) != 0 {
		t.Fatalf("pending 2쪽 = %s", p2.raw)
	}
	if x := e.get(jc, "/console/api/team?state=bogus"); x.status != 400 {
		t.Fatalf("잘못된 state = %d", x.status)
	}
	// q: 보낸 세션 또는 받는 세션 이름, 대소문자 무시.
	for q, n := range map[string]int{"MBP": 5, "ws01.web": 5, "zzz": 0, "": 5} {
		r := e.get(jc, "/console/api/team?q="+q)
		if len(r.body["messages"].([]any)) != n {
			t.Fatalf("q=%q = %s", q, r.raw)
		}
	}
	if r := e.get(jc, "/console/api/team?state=pending&q=web"); len(r.body["messages"].([]any)) != 2 {
		t.Fatalf("state+q = %s", r.raw)
	}
	if x := e.get(jc, "/console/api/team?q="+strings.Repeat("a", 65)); x.status != 400 {
		t.Fatalf("q 65자 = %d", x.status)
	}
	if x := e.get(jc, "/console/api/team?q="+strings.Repeat("a", 64)); x.status != 200 {
		t.Fatalf("q 64자 = %d", x.status)
	}

	k := e.get(jc, "/console/api/team/kpi")
	got := map[string]float64{}
	for _, f := range []string{"sent_today", "pending", "awaiting_ack", "expired", "rejected"} {
		v, ok := k.body[f].(float64)
		if !ok {
			t.Fatalf("kpi %s 없음: %s", f, k.raw)
		}
		got[f] = v
	}
	if k.status != 200 || got["sent_today"] != 5 || got["pending"] != 2 || got["awaiting_ack"] != 1 || got["expired"] != 1 || got["rejected"] != 0 {
		t.Fatalf("kpi = %s", k.raw)
	}
	if x := e.get(jc, "/console/api/team/kpi?days=0"); x.status != 400 {
		t.Fatalf("kpi days=0 = %d", x.status)
	}
}

// 상세 타임라인용 recipients 시각 필드와 created_at 이 봉투에 있다.
func TestConsoleMessageTimelineFields(t *testing.T) {
	e, a, b, jc, mc, _ := consoleTrio(t)
	id := e.send(a, map[string]any{"to": []string{b.name}, "ack_required": true}).body["id"].(string)
	e.get(mc, "/console/api/messages/"+id)
	e.post(mc, "/console/api/messages/"+id+"/ack", nil)
	r := e.get(jc, "/console/api/messages/"+id)
	rc := r.body["recipients"].([]any)[0].(map[string]any)
	if r.body["created_at"] == "" || rc["read_at"] == "" || rc["acked_at"] == "" {
		t.Fatalf("타임라인 필드 = %s", r.raw)
	}
	if _, ok := rc["delivered_at"]; !ok {
		t.Fatalf("delivered_at 없음: %s", r.raw)
	}
}
