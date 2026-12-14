package server_test

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"baton/internal/store"
)

// cget 은 콘솔 요청 한 건이다. cookie/csrf 가 비면 보내지 않는다. POST 는 기본 application/json.
type creq struct {
	method, path, cookie, csrf, ctype string
	rawCookie                         string // 비어 있지 않으면 Cookie 헤더를 이 값으로 직접 쓴다
	acookie, acsrf                    string // 관리 세션 쿠키와 X-Admin-CSRF
	body                              any
	hdr                               map[string]string
}

type cresp struct {
	status int
	raw    []byte
	body   map[string]any
	hdr    http.Header
	cookie *http.Cookie
}

func (e *env) c(r creq) cresp {
	e.t.Helper()
	var rd io.Reader
	if r.body != nil {
		b, _ := json.Marshal(r.body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(r.method, e.ts.URL+r.path, rd)
	if r.method == "POST" {
		ct := r.ctype
		if ct == "" {
			ct = "application/json"
		}
		req.Header.Set("Content-Type", ct)
	}
	if r.cookie != "" {
		req.AddCookie(&http.Cookie{Name: "__Host-baton_console", Value: r.cookie})
	}
	if r.acookie != "" {
		req.AddCookie(&http.Cookie{Name: "__Host-baton_admin", Value: r.acookie})
	}
	if r.acsrf != "" {
		req.Header.Set("X-Admin-CSRF", r.acsrf)
	}
	if r.rawCookie != "" {
		req.Header.Set("Cookie", r.rawCookie)
	}
	if r.csrf != "" {
		req.Header.Set("X-CSRF-Token", r.csrf)
	}
	for k, v := range r.hdr {
		req.Header.Set(k, v)
	}
	cl := *e.cl
	cl.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := cl.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer res.Body.Close()
	out := cresp{status: res.StatusCode, hdr: res.Header}
	out.raw, _ = io.ReadAll(res.Body)
	json.Unmarshal(out.raw, &out.body)
	for _, ck := range res.Cookies() {
		if ck.Name == "__Host-baton_console" || ck.Name == "__Host-baton_admin" {
			out.cookie = ck
		}
	}
	return out
}

type csess struct {
	person, cookie, csrf string
}

// testPassword 는 시험 사람들의 공통 비밀번호다(사람 id 를 포함하지 않는다).
const testPassword = "correct-horse-battery"

// setPW 는 사람의 비밀번호를 testPassword 로 직접 설정한다(HTTP 흐름을 거치지 않는 준비용).
func (e *env) setPW(person string) {
	e.t.Helper()
	h, err := store.HashPassword(testPassword)
	if err != nil {
		e.t.Fatal(err)
	}
	if err := e.db.Update(func(tx *store.Tx) error { return tx.SetPassword(person, h) }); err != nil {
		e.t.Fatal(err)
	}
}

// loginBody 는 사람의 비밀번호를 준비하고 login 요청 본문을 돌려준다.
func (e *env) loginBody(person string) map[string]any {
	e.t.Helper()
	e.setPW(person)
	return map[string]any{"id": person, "password": testPassword}
}

// consoleLogin 은 사람(활성 토큰이 있어야 한다)의 비밀번호를 준비하고 아이디·비밀번호로 로그인한다. tok 은 활성 토큰 확인용이다.
func (e *env) consoleLogin(tok, person string) csess {
	e.t.Helper()
	r := e.c(creq{method: "POST", path: "/console/api/login", body: e.loginBody(person)})
	if r.status != 200 || r.cookie == nil {
		e.t.Fatalf("login = %d %s", r.status, r.raw)
	}
	return csess{person, r.cookie.Value, r.body["csrf"].(string)}
}

// asess 는 관리 세션이다.
type asess struct{ id, cookie, csrf string }

// adminLogin 은 관리자 계정(없으면 만든다)의 비밀번호를 준비하고 관리 로그인을 한다. 관리자는 토큰이 없다.
func (e *env) adminLogin(id string) asess {
	e.t.Helper()
	err := e.db.Update(func(tx *store.Tx) error {
		if ok, err := tx.PersonExists(id); err != nil {
			return err
		} else if !ok {
			if err := tx.AddPerson(id); err != nil {
				return err
			}
		}
		return tx.SetPersonAdmin(id, true)
	})
	if err != nil {
		e.t.Fatal(err)
	}
	e.setPW(id)
	r := e.c(creq{method: "POST", path: "/console/api/admin/login", body: map[string]any{"id": id, "password": testPassword}})
	if r.status != 200 || r.cookie == nil || r.cookie.Name != "__Host-baton_admin" {
		e.t.Fatalf("admin login = %d %s", r.status, r.raw)
	}
	return asess{id, r.cookie.Value, r.body["csrf"].(string)}
}

func (e *env) aget(a asess, path string) cresp {
	e.t.Helper()
	return e.c(creq{method: "GET", path: path, acookie: a.cookie, acsrf: a.csrf})
}

func (e *env) apost(a asess, path string, body any) cresp {
	e.t.Helper()
	return e.c(creq{method: "POST", path: path, acookie: a.cookie, acsrf: a.csrf, body: body})
}

func (e *env) get(cs csess, path string) cresp {
	e.t.Helper()
	return e.c(creq{method: "GET", path: path, cookie: cs.cookie, csrf: cs.csrf})
}

func (e *env) post(cs csess, path string, body any) cresp {
	e.t.Helper()
	return e.c(creq{method: "POST", path: path, cookie: cs.cookie, csrf: cs.csrf, body: body})
}

func (e *env) auditActions() []string {
	e.t.Helper()
	var out []string
	e.db.View(func(tx *store.Tx) error {
		rows, _ := tx.ListAudit(500)
		for _, r := range rows {
			out = append(out, r.Action+" "+r.Detail)
		}
		return nil
	})
	return out
}

func (e *env) hasAudit(sub string) bool {
	for _, a := range e.auditActions() {
		if strings.Contains(a, sub) {
			return true
		}
	}
	return false
}

func (e *env) rawDB() *sql.DB {
	e.t.Helper()
	d, err := sql.Open("sqlite", e.path)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { d.Close() })
	return d
}

// noTextKey 는 JSON 값을 재귀로 훑어 "text" 키가 있는지 본다.
func hasTextKey(v any) bool {
	switch x := v.(type) {
	case map[string]any:
		for k, c := range x {
			if k == "text" || hasTextKey(c) {
				return true
			}
		}
	case []any:
		for _, c := range x {
			if hasTextKey(c) {
				return true
			}
		}
	}
	return false
}

func TestConsoleLoginCookieHeaders(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	tok := e.person("frank")
	r := e.c(creq{method: "POST", path: "/console/api/login", body: e.loginBody("frank")})
	if r.status != 200 || r.body["person"] != "frank" || r.body["csrf"] == "" || r.body["expires_at"] == "" {
		t.Fatalf("login = %d %s", r.status, r.raw)
	}
	ck := r.cookie
	if ck == nil || !ck.HttpOnly || !ck.Secure || ck.SameSite != http.SameSiteStrictMode || ck.Path != "/" || ck.MaxAge != 43200 || ck.Domain != "" {
		t.Fatalf("쿠키 속성 = %+v", ck)
	}
	if ck.Value == tok || strings.Contains(ck.Value, "btk_") {
		t.Fatal("쿠키 값이 토큰과 관련 있다")
	}
	want := map[string]string{
		"Content-Security-Policy":    "default-src 'self'; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'",
		"X-Content-Type-Options":     "nosniff",
		"Referrer-Policy":            "no-referrer",
		"X-Frame-Options":            "DENY",
		"Cross-Origin-Opener-Policy": "same-origin",
		"Cache-Control":              "no-store",
	}
	for k, v := range want {
		if got := r.hdr.Get(k); got != v {
			t.Fatalf("%s = %q", k, got)
		}
	}
	cs := csess{"frank", ck.Value, r.body["csrf"].(string)}
	if m := e.c(creq{method: "GET", path: "/console/api/me", cookie: cs.cookie}); m.status != 200 || m.body["person"] != "frank" || m.body["csrf"] != cs.csrf {
		t.Fatalf("me(CSRF 예외) = %d %s", m.status, m.raw)
	}
	if r := e.c(creq{method: "POST", path: "/console/api/login", body: map[string]any{"id": "frank", "password": "wrong-password-x"}}); r.status != 401 {
		t.Fatalf("잘못된 비밀번호 = %d", r.status)
	}
	lo := e.post(cs, "/console/api/logout", nil)
	if lo.status != 204 || lo.cookie == nil || lo.cookie.MaxAge >= 0 {
		t.Fatalf("logout = %d %+v", lo.status, lo.cookie)
	}
	if m := e.c(creq{method: "GET", path: "/console/api/me", cookie: cs.cookie}); m.status != 401 || m.body["error"] != "console_session_invalid" {
		t.Fatalf("로그아웃 뒤 me = %d %s", m.status, m.raw)
	}
}

func TestConsoleStaticAndNotFound(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	for _, p := range []string{"/console/", "/console/invite", "/console/reset", "/console/guide", "/console/releases", "/console/static/releases.json", "/console/static/app.js", "/console/static/app.css", "/console/static/icon.svg", "/console/static/icon-16.svg"} {
		r := e.c(creq{method: "GET", path: p})
		if r.status != 200 || r.hdr.Get("Content-Security-Policy") == "" || r.hdr.Get("Cache-Control") != "no-store" {
			t.Fatalf("%s = %d %v", p, r.status, r.hdr)
		}
	}
	for _, p := range []string{"/console/static/icon.svg", "/console/static/icon-16.svg"} {
		r := e.c(creq{method: "GET", path: p})
		if r.hdr.Get("Content-Type") != "image/svg+xml" || r.hdr.Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("%s 헤더 = %v", p, r.hdr)
		}
	}
	for p, ct := range map[string]string{"/console/releases": "text/html; charset=utf-8", "/console/static/releases.json": "application/json; charset=utf-8"} {
		if r := e.c(creq{method: "GET", path: p}); r.hdr.Get("Content-Type") != ct || r.hdr.Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("%s 헤더 = %v", p, r.hdr)
		}
	}
	if r := e.c(creq{method: "GET", path: "/console"}); r.status != 308 || r.hdr.Get("Location") != "/console/" {
		t.Fatalf("/console = %d %q", r.status, r.hdr.Get("Location"))
	}
	for _, p := range []string{"/console/static/", "/console/static/index.html", "/console/nope", "/console/static/app.js/x", "/console/api/nope"} {
		if r := e.c(creq{method: "GET", path: p}); r.status != 404 {
			t.Fatalf("%s = %d", p, r.status)
		}
	}
	if r := e.c(creq{method: "GET", path: "/console/nope"}); r.hdr.Get("X-Frame-Options") != "DENY" {
		t.Fatal("404 응답에 보안 헤더가 없다")
	}
}

// 글꼴(woff2)은 허용 목록의 5개만 서빙하고, 글꼴만 하루 캐시를 허용한다(나머지 콘솔 응답은 no-store).
func TestConsoleFontsServed(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	for _, n := range []string{"barlow-condensed-700", "barlow-condensed-800", "noto-sans-kr-400", "noto-sans-kr-500", "noto-sans-kr-700"} {
		p := "/console/static/fonts/" + n + ".woff2"
		r := e.c(creq{method: "GET", path: p})
		h := r.hdr
		if r.status != 200 || h.Get("Content-Type") != "font/woff2" || h.Get("Cache-Control") != "public, max-age=86400" ||
			h.Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(h.Get("Content-Security-Policy"), "default-src 'self'") ||
			len(r.raw) < 4 || string(r.raw[:4]) != "wOF2" {
			t.Fatalf("%s = %d %v", p, r.status, h)
		}
	}
	for _, p := range []string{"/console/static/fonts/x.woff2", "/console/static/fonts/", "/console/static/fonts/README.md", "/console/static/fonts/OFL-NotoSansKR.txt"} {
		if r := e.c(creq{method: "GET", path: p}); r.status != 404 {
			t.Fatalf("%s = %d", p, r.status)
		}
	}
	if r := e.c(creq{method: "GET", path: "/console/static/app.css"}); r.hdr.Get("Cache-Control") != "no-store" {
		t.Fatalf("글꼴이 아닌 정적 자산은 no-store 여야 한다: %v", r.hdr)
	}
}

func TestConsoleCSRFAndOrigin(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	jt, mt := e.person("frank"), e.person("grace")
	jbody := e.loginBody("frank")
	a := e.consoleLogin(jt, "frank")
	b := e.consoleLogin(mt, "grace")
	// GET 도 CSRF 필요
	if r := e.c(creq{method: "GET", path: "/console/api/team", cookie: a.cookie}); r.status != 403 || r.body["error"] != "csrf_invalid" {
		t.Fatalf("CSRF 없음 = %d %s", r.status, r.raw)
	}
	if r := e.c(creq{method: "GET", path: "/console/api/team", cookie: a.cookie, csrf: b.csrf}); r.status != 403 {
		t.Fatalf("다른 세션 CSRF = %d", r.status)
	}
	if r := e.get(a, "/console/api/team"); r.status != 200 {
		t.Fatalf("정상 team = %d", r.status)
	}
	// Origin / Sec-Fetch-Site / Content-Type
	post := func(h map[string]string, ctype string) cresp {
		return e.c(creq{method: "POST", path: "/console/api/logout", cookie: a.cookie, csrf: a.csrf, hdr: h, ctype: ctype})
	}
	if r := post(map[string]string{"Origin": "https://evil.example"}, ""); r.status != 403 || r.body["error"] != "cross_origin" {
		t.Fatalf("Origin = %d %s", r.status, r.raw)
	}
	if r := post(map[string]string{"Sec-Fetch-Site": "cross-site"}, ""); r.status != 403 {
		t.Fatalf("Sec-Fetch-Site = %d", r.status)
	}
	if r := post(nil, "text/plain"); r.status != 415 {
		t.Fatalf("text/plain = %d", r.status)
	}
	// login 도 같은 검사를 받는다.
	if r := e.c(creq{method: "POST", path: "/console/api/login", body: jbody, hdr: map[string]string{"Origin": "https://evil.example"}}); r.status != 403 {
		t.Fatalf("login Origin = %d", r.status)
	}
	if r := e.c(creq{method: "POST", path: "/console/api/login", body: jbody, ctype: "text/plain"}); r.status != 415 {
		t.Fatalf("login text/plain = %d", r.status)
	}
	// 같은 출처 Origin 은 통과
	host := strings.TrimPrefix(e.ts.URL, "https://")
	if r := e.c(creq{method: "POST", path: "/console/api/login", body: jbody, hdr: map[string]string{"Origin": "https://" + host, "Sec-Fetch-Site": "same-origin"}}); r.status != 200 {
		t.Fatalf("same-origin login = %d %s", r.status, r.raw)
	}
}

func TestConsoleSessionExpiryAndSweep(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	cs := e.consoleLogin(e.person("frank"), "frank")
	db := e.rawDB()
	count := func() int {
		var n int
		db.QueryRow(`SELECT COUNT(*) FROM console_sessions`).Scan(&n)
		return n
	}
	e.clock.Advance(12*time.Hour - time.Minute)
	if r := e.get(cs, "/console/api/me"); r.status != 200 {
		t.Fatalf("만료 전 = %d", r.status)
	}
	e.clock.Advance(time.Minute + time.Second)
	if r := e.get(cs, "/console/api/me"); r.status != 401 {
		t.Fatalf("만료 후 = %d", r.status)
	}
	if count() != 1 {
		t.Fatalf("Sweep 전 행 = %d", count())
	}
	if err := e.srv.Sweep(); err != nil {
		t.Fatal(err)
	}
	if count() != 0 {
		t.Fatalf("Sweep 뒤 행 = %d", count())
	}
}

func TestConsoleLoginRateLimit(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	tok := e.person("frank")
	good := e.loginBody("frank")
	bad := map[string]any{"id": "frank", "password": "wrong-password-x"}
	for i := 0; i < 10; i++ {
		if r := e.c(creq{method: "POST", path: "/console/api/login", body: bad}); r.status != 401 {
			t.Fatalf("%d번째 = %d", i, r.status)
		}
	}
	if r := e.c(creq{method: "POST", path: "/console/api/login", body: good}); r.status != 429 || r.body["error"] != "rate_limited" {
		t.Fatalf("차단 뒤 올바른 비밀번호 = %d", r.status)
	}
	_ = tok
	e.clock.Advance(15*time.Minute + time.Second)
	if r := e.c(creq{method: "POST", path: "/console/api/login", body: good}); r.status != 200 {
		t.Fatalf("15분 뒤 = %d", r.status)
	}
}

func TestConsoleRevokeInvalidatesSession(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	tok := e.person("frank")
	// 토큰을 증명으로 만든 세션(login/setup)은 그 토큰에 묶인다.
	r := e.c(creq{method: "POST", path: "/console/api/login/setup", body: map[string]any{"id": "frank", "token": tok, "password": testPassword}})
	if r.status != 200 || r.cookie == nil {
		t.Fatalf("setup = %d %s", r.status, r.raw)
	}
	cs := csess{"frank", r.cookie.Value, r.body["csrf"].(string)}
	// 비밀번호 로그인 세션은 토큰에 묶이지 않는다.
	pw := e.consoleLogin(tok, "frank")
	// admin 회수(다른 프로세스)를 흉내 낸다.
	if err := e.db.Update(func(tx *store.Tx) error { _, err := tx.RevokePrefix(tok[:len("btk_frank_")+6]); return err }); err != nil {
		t.Fatal(err)
	}
	if r := e.get(cs, "/console/api/me"); r.status != 401 || r.cookie == nil || r.cookie.MaxAge >= 0 {
		t.Fatalf("회수 뒤 = %d %+v", r.status, r.cookie)
	}
	if r := e.get(pw, "/console/api/me"); r.status != 200 {
		t.Fatalf("비밀번호 세션은 토큰 회수와 무관해야 한다: %d", r.status)
	}
	// 활성 토큰이 없어도 비밀번호로 다시 로그인된다(만료·회수로 잠기지 않는다).
	if r := e.c(creq{method: "POST", path: "/console/api/login", body: e.loginBody("frank")}); r.status != 200 {
		t.Fatalf("토큰 없이 로그인 = %d %s", r.status, r.raw)
	}
}

func TestConsoleInviteFlow(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	oldTok := e.person("frank")
	oldCS := e.consoleLogin(oldTok, "frank")
	s := e.register(oldTok, "c1", "mbp", "api")
	var code string
	if err := e.db.Update(func(tx *store.Tx) (err error) { code, err = tx.CreateInvite("frank", "cli"); return }); err != nil {
		t.Fatal(err)
	}
	// 평문 저장 없음
	var h string
	e.rawDB().QueryRow(`SELECT hash FROM invites`).Scan(&h)
	sum := sha256.Sum256([]byte(code))
	if h != hex.EncodeToString(sum[:]) {
		t.Fatalf("invites.hash = %q", h)
	}
	r := e.c(creq{method: "POST", path: "/console/api/invite/redeem", body: map[string]any{"code": code, "id": "frank", "password": testPassword}})
	if r.status != 200 || r.hdr.Get("Cache-Control") != "no-store" || r.cookie == nil {
		t.Fatalf("redeem = %d %s", r.status, r.raw)
	}
	newTok, _ := r.body["token"].(string)
	if !strings.HasPrefix(newTok, "btk_frank_") || r.body["csrf"] == "" || r.body["person"] != "frank" {
		t.Fatalf("redeem 응답 = %s", r.raw)
	}
	if _, ok := r.body["ca_sha256"]; !ok {
		t.Fatal("ca_sha256 없음")
	}
	// 옛 토큰·옛 콘솔 세션·옛 Claude 세션 무효
	if x := e.do("GET", "/v1/directory", oldTok, "", nil); x.status != 401 {
		t.Fatalf("옛 토큰 = %d", x.status)
	}
	if x := e.get(oldCS, "/console/api/me"); x.status != 401 {
		t.Fatalf("옛 콘솔 세션 = %d", x.status)
	}
	if x := e.do("GET", "/v1/inbox", newTok, s.key, nil); x.status != 410 {
		t.Fatalf("옛 Claude 세션 = %d (ended 여야 한다)", x.status)
	}
	if x := e.do("GET", "/v1/directory", newTok, "", nil); x.status != 200 {
		t.Fatalf("새 토큰 = %d", x.status)
	}
	if x := e.get(csess{"frank", r.cookie.Value, r.body["csrf"].(string)}, "/console/api/me"); x.status != 200 {
		t.Fatalf("새 콘솔 세션 = %d", x.status)
	}
	// 재사용
	if x := e.c(creq{method: "POST", path: "/console/api/invite/redeem", body: map[string]any{"code": code, "id": "frank", "password": testPassword}}); x.status != 400 || x.body["error"] != "invite_invalid" {
		t.Fatalf("재사용 = %d %s", x.status, x.raw)
	}
	if x := e.c(creq{method: "POST", path: "/console/api/login", body: map[string]any{"id": "frank", "password": testPassword}}); x.status != 200 {
		t.Fatalf("가입 때 정한 비밀번호로 로그인 = %d %s", x.status, x.raw)
	}
	if !e.hasAudit("invite.redeem_fail") || !e.hasAudit("invite.redeem") || !e.hasAudit(`"via":"invite"`) || !e.hasAudit("password.set") {
		t.Fatalf("감사: %v", e.auditActions())
	}
}

func TestConsoleInviteExpiryRevokeAndRateLimit(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	e.person("frank")
	issue := func() string {
		var code string
		if err := e.db.Update(func(tx *store.Tx) (err error) { code, err = tx.CreateInvite("frank", "cli"); return }); err != nil {
			t.Fatal(err)
		}
		return code
	}
	redeem := func(code string) int {
		return e.c(creq{method: "POST", path: "/console/api/invite/redeem", body: map[string]any{"code": code, "id": "frank", "password": testPassword}}).status
	}
	code := issue()
	e.clock.Advance(24*time.Hour + time.Second)
	if st := redeem(code); st != 400 {
		t.Fatalf("만료 = %d", st)
	}
	// 재발행하면 옛 코드 무효
	old := issue()
	fresh := issue()
	if st := redeem(old); st != 400 {
		t.Fatalf("재발행 뒤 옛 코드 = %d", st)
	}
	// admin 폐기
	if err := e.db.Update(func(tx *store.Tx) error { _, err := tx.RevokeInvites("frank"); return err }); err != nil {
		t.Fatal(err)
	}
	if st := redeem(fresh); st != 400 {
		t.Fatalf("폐기 뒤 = %d", st)
	}
	// IP 별 실패 10회 후 429(실제 유효 코드도 검증 없이 429)
	good := issue()
	for i := 0; i < 10; i++ {
		redeem(fmt.Sprintf("bti_%043d", i))
	}
	if st := redeem(good); st != 429 {
		t.Fatalf("한도 뒤 = %d", st)
	}
	e.clock.Advance(10*time.Minute + time.Second)
	good = issue()
	if st := redeem(good); st != 200 {
		t.Fatalf("창이 지난 뒤 = %d", st)
	}
}

func TestConsoleReissue(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	tok := e.person("frank")
	a := e.consoleLogin(tok, "frank")
	b := e.consoleLogin(tok, "frank") // 다른 브라우저
	if r := e.post(a, "/console/api/token/reissue", map[string]any{"password": "wrong-password-x"}); r.status != 401 || r.body["error"] != "invalid_credentials" {
		t.Fatalf("비밀번호 불일치 = %d %s", r.status, r.raw)
	}
	if r := e.post(a, "/console/api/token/reissue", map[string]any{"confirm": "frank"}); r.status != 400 {
		t.Fatalf("옛 confirm 방식 = %d", r.status)
	}
	if r := e.c(creq{method: "POST", path: "/console/api/token/reissue", cookie: a.cookie, body: map[string]any{"password": testPassword}}); r.status != 403 {
		t.Fatalf("CSRF 없음 = %d", r.status)
	}
	r := e.post(a, "/console/api/token/reissue", map[string]any{"password": testPassword})
	if r.status != 200 || r.cookie == nil || r.body["token"] == nil || r.body["csrf"] == nil {
		t.Fatalf("reissue = %d %s", r.status, r.raw)
	}
	newTok := r.body["token"].(string)
	if x := e.do("GET", "/v1/directory", tok, "", nil); x.status != 401 {
		t.Fatalf("옛 토큰 = %d", x.status)
	}
	if x := e.do("GET", "/v1/directory", newTok, "", nil); x.status != 200 {
		t.Fatalf("새 토큰 = %d", x.status)
	}
	if x := e.get(b, "/console/api/me"); x.status != 401 {
		t.Fatalf("다른 브라우저 = %d", x.status)
	}
	if x := e.get(a, "/console/api/me"); x.status != 401 {
		t.Fatalf("옛 쿠키 = %d", x.status)
	}
	if x := e.get(csess{"frank", r.cookie.Value, r.body["csrf"].(string)}, "/console/api/team"); x.status != 200 {
		t.Fatalf("새 쿠키 = %d", x.status)
	}
	// 사람당 3회/시간
	cur := csess{"frank", r.cookie.Value, r.body["csrf"].(string)}
	for i := 0; i < 2; i++ {
		x := e.post(cur, "/console/api/token/reissue", map[string]any{"password": testPassword})
		if x.status != 200 {
			t.Fatalf("%d번째 재발급 = %d %s", i+2, x.status, x.raw)
		}
		cur = csess{"frank", x.cookie.Value, x.body["csrf"].(string)}
	}
	if x := e.post(cur, "/console/api/token/reissue", map[string]any{"password": testPassword}); x.status != 429 {
		t.Fatalf("4번째 = %d", x.status)
	}
}

// 세 사람 환경: frank(a) -> grace(b) 메시지, carol 은 비당사자.
func consoleTrio(t *testing.T) (e *env, a, b sess, jc, mc, cc csess) {
	e = newEnv(t, 300*time.Millisecond, time.Millisecond)
	jt, mt, ct := e.person("frank"), e.person("grace"), e.person("carol")
	a = e.register(jt, "j1", "mbp", "api")
	b = e.register(mt, "m1", "ws01", "web")
	jc, mc, cc = e.consoleLogin(jt, "frank"), e.consoleLogin(mt, "grace"), e.consoleLogin(ct, "carol")
	return
}

// 본문 전원 공개: 비당사자도 단건·스레드에서 본문을 받는다(party=false). 목록(team·mine)에는 여전히 text 키가 없다.
func TestConsoleNonPartyReadsBody(t *testing.T) {
	e, a, b, jc, mc, cc := consoleTrio(t)
	r := e.send(a, map[string]any{"to": []string{b.name}, "text": "비밀 본문", "subject": "제목"})
	id, tid := r.body["id"].(string), r.body["thread_id"].(string)

	if x := e.get(cc, "/console/api/messages/"+id); x.status != 200 || x.body["text"] != "비밀 본문" || x.body["party"] != false {
		t.Fatalf("비당사자 = %d %s", x.status, x.raw)
	}
	if x := e.get(cc, "/console/api/messages/nope"); x.status != 404 {
		t.Fatalf("없는 메시지 = %d", x.status)
	}
	for _, c := range []csess{jc, mc} {
		x := e.get(c, "/console/api/messages/"+id)
		if x.status != 200 || x.body["text"] != "비밀 본문" || x.body["party"] != true {
			t.Fatalf("%s 당사자 = %d %s", c.person, x.status, x.raw)
		}
	}
	// team·mine 목록에는 text 키가 없다.
	for _, p := range []string{"/console/api/team", "/console/api/mine?box=in", "/console/api/mine?box=out", "/console/api/team?person=frank"} {
		for _, c := range []csess{jc, mc, cc} {
			x := e.get(c, p)
			if x.status != 200 || hasTextKey(x.body) || bytes.Contains(x.raw, []byte("비밀 본문")) {
				t.Fatalf("%s(%s) = %d, 본문 노출 %s", p, c.person, x.status, x.raw)
			}
		}
	}
	if x := e.get(cc, "/console/api/threads/"+tid); x.status != 200 || !bytes.Contains(x.raw, []byte("비밀 본문")) {
		t.Fatalf("비참여 thread = %d %s", x.status, x.raw)
	}
	// 3인 스레드: carol 이 참여한 뒤 frank<->grace 사이 메시지도 carol 에게 본문까지 나가되 party=false 다.
	e.send(a, map[string]any{"to": []string{"carol.x"}}) // 404 여도 무방(저장 안 됨)
	cs := e.register(e.mustToken("carol"), "k1", "pc", "x")
	e.send(a, map[string]any{"to": []string{b.name, cs.name}, "text": "셋이서", "subject": "3인"})
	r2 := e.send(a, map[string]any{"to": []string{b.name}, "text": "둘만", "kind": "reply", "reply_to": r.body["id"]})
	if r2.status != 201 {
		t.Fatalf("reply = %d", r2.status)
	}
	// carol 은 첫 스레드에 없으므로 별도 스레드를 만든다.
	r3 := e.send(a, map[string]any{"to": []string{b.name, cs.name}, "text": "셋이서2", "subject": "3인2"})
	r4 := e.send(a, map[string]any{"to": []string{b.name}, "kind": "reply", "reply_to": r3.body["id"], "text": "둘만 대화"})
	if r4.status != 201 {
		t.Fatalf("r4 = %d %v", r4.status, r4.body)
	}
	x := e.get(cc, "/console/api/threads/"+r3.body["thread_id"].(string))
	if x.status != 200 {
		t.Fatalf("carol thread = %d %s", x.status, x.raw)
	}
	msgs := x.body["messages"].([]any)
	if len(msgs) != 2 || msgs[0].(map[string]any)["text"] != "셋이서2" || msgs[1].(map[string]any)["party"] != false {
		t.Fatalf("thread 항목 = %s", x.raw)
	}
	if msgs[1].(map[string]any)["text"] != "둘만 대화" {
		t.Fatalf("비당사자 메시지 본문 = %s", x.raw)
	}
}

func TestConsoleXSSEscapedInResponses(t *testing.T) {
	e, _, _, jc, _, _ := consoleTrio(t)
	var id string
	err := e.db.Update(func(tx *store.Tx) error {
		sc, err := tx.EnsureConsoleSession("frank")
		if err != nil {
			return err
		}
		id = store.NewULID(tx.Now())
		_, err = tx.InsertMessage(store.Message{ID: id, ThreadID: id, FromPerson: "grace", FromSession: sc.Name, FromSID: sc.ID,
			To: []string{"frank.console"}, Kind: "info", Subject: "<script>alert(1)</script>", Text: "<script>alert(1)</script>",
			TTLSeconds: 60, ExpiresAt: tx.Now().Add(time.Hour), Origin: "human", CreatedAt: tx.Now()})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/console/api/messages/" + id, "/console/api/mine?box=in", "/console/api/team", "/console/api/threads/" + id} {
		x := e.get(jc, p)
		if x.status != 200 || bytes.Contains(x.raw, []byte("<script")) || !bytes.Contains(x.raw, []byte("\\u003cscript")) {
			t.Fatalf("%s = %d %s", p, x.status, x.raw)
		}
	}
}

func TestConsoleReplyHumanTurnResetsHop(t *testing.T) {
	e, a, b, _, mc, _ := consoleTrio(t)
	r := e.send(a, map[string]any{"to": []string{b.name}, "kind": "question"})
	root := r.body["id"].(string)
	tid := r.body["thread_id"].(string)
	// 메시지 턴으로 hop 3 까지: b->a(1), a->b(2), b->a(3)
	r1 := e.send(b, map[string]any{"to": []string{a.name}, "kind": "reply", "reply_to": root, "mail_turn": true})
	r2 := e.send(a, map[string]any{"to": []string{b.name}, "kind": "reply", "reply_to": r1.body["id"], "mail_turn": true})
	r3 := e.send(b, map[string]any{"to": []string{a.name}, "kind": "reply", "reply_to": r2.body["id"], "mail_turn": true})
	if r3.status != 201 || r3.body["ai_hop"].(float64) != 3 {
		t.Fatalf("hop 3 준비 실패: %v", r3.body)
	}
	// grace 가 콘솔에서 frank 의 메시지(r2)에 답장
	x := e.post(mc, "/console/api/messages/"+r2.body["id"].(string)+"/reply", map[string]any{"text": "사람 답장", "ack_required": true})
	if x.status != 201 || x.body["ai_hop"].(float64) != 0 {
		t.Fatalf("콘솔 답장 = %d %s", x.status, x.raw)
	}
	if to := x.body["to"].([]any); len(to) != 1 || to[0] != a.name {
		t.Fatalf("수신자 = %v", to)
	}
	replyID := x.body["id"].(string)
	th := e.get(mc, "/console/api/threads/"+tid)
	msgs := th.body["messages"].([]any)
	last := msgs[len(msgs)-1].(map[string]any)
	if last["id"] != replyID || last["thread_ai_hop"].(float64) != 0 || last["thread_frozen"] != false || last["ai_hop"].(float64) != 0 {
		t.Fatalf("스레드 상태 = %v", last)
	}
	if f := last["from"].(map[string]any); f["session"] != "grace.console" || f["person"] != "grace" {
		t.Fatalf("from = %v", f)
	}
	if last["subject"] != "Re: s" && !strings.HasPrefix(last["subject"].(string), "Re: ") {
		t.Fatalf("subject = %v", last["subject"])
	}
	// origin=human, 감사 via=console
	var origin string
	e.rawDB().QueryRow(`SELECT origin FROM messages WHERE id=?`, replyID).Scan(&origin)
	if origin != "human" || !e.hasAudit(`"via":"console"`) {
		t.Fatalf("origin=%s audit=%v", origin, e.auditActions())
	}
	// 상대 세션이 grace.console 앞으로 reply 하면 201, reply_to 없이는 400
	if y := e.send(a, map[string]any{"to": []string{"grace.console"}, "kind": "reply", "reply_to": replyID, "text": "다시"}); y.status != 201 {
		t.Fatalf("세션→콘솔 reply = %d %v", y.status, y.body)
	}
	if y := e.send(a, map[string]any{"to": []string{"grace.console"}, "text": "새 스레드"}); y.status != 400 {
		t.Fatalf("reply_to 없는 콘솔 수신 = %d %v", y.status, y.body)
	}
	// 콘솔 수신함에 쌓이고, 열면 delivered_at·read_at 이 찍힌다.
	in := e.get(mc, "/console/api/mine?box=in")
	var consoleMsg string
	for _, m := range in.body["messages"].([]any) {
		mm := m.(map[string]any)
		for _, rc := range mm["recipients"].([]any) {
			if rc.(map[string]any)["session"] == "grace.console" {
				consoleMsg = mm["id"].(string)
				if rc.(map[string]any)["state"] != "pending" {
					t.Fatalf("열기 전 상태 = %v", rc)
				}
			}
		}
	}
	if consoleMsg == "" {
		t.Fatalf("콘솔 수신함 비어 있음: %s", in.raw)
	}
	opened := e.get(mc, "/console/api/messages/"+consoleMsg)
	rc := opened.body["recipients"].([]any)[0].(map[string]any)
	if rc["state"] != "read" || rc["read_via"] != "console" || rc["delivered_at"] == "" || rc["read_at"] == "" {
		t.Fatalf("열린 뒤 = %v", rc)
	}
}

func TestConsoleReplyGuards(t *testing.T) {
	e, a, b, _, mc, cc := consoleTrio(t)
	r := e.send(a, map[string]any{"to": []string{b.name}})
	id := r.body["id"].(string)
	if x := e.post(cc, "/console/api/messages/"+id+"/reply", map[string]any{"text": "x"}); x.status != 403 {
		t.Fatalf("비참여 답장 = %d %s", x.status, x.raw)
	}
	if x := e.post(mc, "/console/api/messages/nope/reply", map[string]any{"text": "x"}); x.status != 404 {
		t.Fatalf("없는 부모 = %d", x.status)
	}
	// system 메시지에는 답장 불가: 만료 반송을 만든다.
	e.send(a, map[string]any{"to": []string{b.name}, "ttl_seconds": 60})
	e.clock.Advance(2 * time.Minute)
	e.srv.Sweep()
	var sysID string
	for _, m := range e.inbox(a) {
		mm := m.(map[string]any)
		if mm["kind"] == "system" {
			sysID = mm["id"].(string)
		}
	}
	if sysID == "" {
		t.Fatal("system 메시지 없음")
	}
	jt := e.mustToken("frank")
	jc := e.consoleLogin(jt, "frank")
	if x := e.post(jc, "/console/api/messages/"+sysID+"/reply", map[string]any{"text": "x"}); x.status != 400 || x.body["error"] != "cannot_reply_system" {
		t.Fatalf("system 답장 = %d %s", x.status, x.raw)
	}
}

func TestConsoleReplyDLPAndRate(t *testing.T) {
	e, a, b, _, mc, _ := consoleTrio(t)
	r := e.send(a, map[string]any{"to": []string{b.name}})
	id := r.body["id"].(string)
	fake := "btk_grace_" + strings.Repeat("Z", 43)
	if x := e.post(mc, "/console/api/messages/"+id+"/reply", map[string]any{"text": fake}); x.status != 422 || x.body["error"] != "dlp_blocked" {
		t.Fatalf("가짜 토큰 = %d %s", x.status, x.raw)
	}
	real := e.mustToken("grace") // 실제 활성 토큰(grace 는 이미 1개 보유, 상한 2)
	if x := e.post(mc, "/console/api/messages/"+id+"/reply", map[string]any{"text": "유출 " + real}); x.status != 422 {
		t.Fatalf("실제 토큰 = %d %s", x.status, x.raw)
	}
	if x := e.do("GET", "/v1/directory", real, "", nil); x.status != 401 {
		t.Fatalf("실제 토큰이 회수되지 않았다: %d", x.status)
	}
	// 게이트는 저장 성공 + DLP 거부를 세므로(세션 10분 20건) 저장은 20건보다 조금 적게 통과하고 곧 429 가 된다.
	stored, last := 0, 0
	for i := 0; i < 25; i++ {
		last = e.post(mc, "/console/api/messages/"+id+"/reply", map[string]any{"text": fmt.Sprintf("답 %d", i)}).status
		if last != 201 {
			break
		}
		stored++
	}
	if last != 429 || stored < 15 || stored > 20 {
		t.Fatalf("stored=%d last=%d", stored, last)
	}
}

func TestConsoleAck(t *testing.T) {
	e, a, b, jc, mc, _ := consoleTrio(t)
	b2 := e.register(e.mustToken("grace"), "m2", "ws02", "web")
	r := e.send(a, map[string]any{"to": []string{b.name, b2.name}, "ack_required": true})
	id := r.body["id"].(string)
	if x := e.post(jc, "/console/api/messages/"+id+"/ack", nil); x.status != 403 {
		t.Fatalf("발신자 ack = %d", x.status)
	}
	if x := e.post(mc, "/console/api/messages/nope/ack", nil); x.status != 404 {
		t.Fatalf("없는 메시지 ack = %d", x.status)
	}
	if x := e.post(mc, "/console/api/messages/"+id+"/ack", nil); x.status != 204 {
		t.Fatalf("ack = %d", x.status)
	}
	d := e.get(mc, "/console/api/messages/"+id)
	for _, rc := range d.body["recipients"].([]any) {
		if rc.(map[string]any)["state"] != "acked" || rc.(map[string]any)["person"] != "grace" {
			t.Fatalf("수신 행 = %v", rc)
		}
	}
	if !e.hasAudit(`"via":"console"`) {
		t.Fatal("ack 감사 없음")
	}
}

func TestConsoleWakeSuppressionByRead(t *testing.T) {
	e, a, b, _, mc, _ := consoleTrio(t)
	m1 := e.send(a, map[string]any{"to": []string{b.name}, "subject": "하나"}).body["id"].(string)
	m2 := e.send(a, map[string]any{"to": []string{b.name}, "subject": "둘"}).body["id"].(string)
	if x := e.get(mc, "/console/api/messages/"+m2); x.status != 200 {
		t.Fatalf("읽기 = %d", x.status)
	}
	// M2 만 읽었으니 M1 로 깨어난다(count=1).
	if w := e.wait(b); w.body["wake"] != true || w.body["count"].(float64) != 1 {
		t.Fatalf("부분 읽음 wake = %v", w.body)
	}
	// 전부 읽으면 새 메시지가 없다. 새 메시지 M3 를 보내고 읽은 뒤 wait.
	m3 := e.send(a, map[string]any{"to": []string{b.name}, "subject": "셋"}).body["id"].(string)
	e.get(mc, "/console/api/messages/"+m3)
	e.get(mc, "/console/api/messages/"+m1)
	if w := e.wait(b); w.body["wake"] != false {
		t.Fatalf("전부 읽음 wake = %v", w.body)
	}
	// unread 0, inbox 는 그대로 돌려주고 read_via 가 붙는다.
	if hb := e.do("POST", "/v1/sessions/heartbeat", b.tok, b.key, map[string]any{}); hb.body["unread"].(float64) != 0 {
		t.Fatalf("unread = %v", hb.body)
	}
	box := e.inbox(b)
	if len(box) != 3 {
		t.Fatalf("inbox %d건", len(box))
	}
	for _, m := range box {
		if m.(map[string]any)["read_via"] != "console" {
			t.Fatalf("read_via = %v", m)
		}
	}
	// 만료 스윕이 읽은 메시지를 반송하지 않는다.
	m4 := e.send(a, map[string]any{"to": []string{b.name}, "ttl_seconds": 60}).body["id"].(string)
	e.get(mc, "/console/api/messages/"+m4)
	e.clock.Advance(2 * time.Minute)
	e.srv.Sweep()
	for _, m := range e.inbox(a) {
		if m.(map[string]any)["kind"] == "system" {
			t.Fatalf("읽은 메시지가 만료 반송됨: %v", m)
		}
	}
}

func TestConsoleSessionRowDoesNotPolluteResolution(t *testing.T) {
	e, a, b, _, mc, _ := consoleTrio(t)
	_ = b
	r := e.send(a, map[string]any{"to": []string{b.name}})
	if x := e.post(mc, "/console/api/messages/"+r.body["id"].(string)+"/reply", map[string]any{"text": "x"}); x.status != 201 {
		t.Fatalf("reply = %d", x.status)
	}
	// grace 에게 살아 있는 Claude 세션은 b 하나뿐: 사람만 지정이 409 가 아니어야 한다.
	if x := e.send(a, map[string]any{"to": []string{"grace"}}); x.status != 201 || x.body["to"].([]any)[0] != b.name {
		t.Fatalf("사람만 지정 = %d %v", x.status, x.body)
	}
	dir := e.do("GET", "/v1/directory", a.tok, "", nil)
	for _, s := range dir.body["sessions"].([]any) {
		if strings.HasSuffix(s.(map[string]any)["name"].(string), ".console") {
			t.Fatalf("directory 에 콘솔 세션: %v", s)
		}
	}
	// 16개 상한: 콘솔 세션이 한 칸을 차지하지 않는다.
	mt := b.tok
	for i := 2; i <= 16; i++ { // b 가 1개
		e.register(mt, fmt.Sprintf("x%d", i), "h", fmt.Sprintf("p%d", i))
	}
	if x := e.do("POST", "/v1/sessions/register", mt, "", map[string]any{"claude_session_id": "x17", "host": "h", "project_name": "p17"}); x.status != 429 {
		t.Fatalf("17번째 = %d", x.status)
	}
}

func TestConsoleSummaryAndTeamPaging(t *testing.T) {
	e, a, b, jc, _, _ := consoleTrio(t)
	var ids []string
	for i := 0; i < 5; i++ {
		ids = append(ids, e.send(a, map[string]any{"to": []string{b.name}}).body["id"].(string))
	}
	p1 := e.get(jc, "/console/api/team?limit=2")
	if p1.status != 200 || len(p1.body["messages"].([]any)) != 2 || p1.body["next_before"].(float64) == 0 {
		t.Fatalf("1쪽 = %s", p1.raw)
	}
	if p1.body["messages"].([]any)[0].(map[string]any)["id"] != ids[4] {
		t.Fatalf("내림차순 아님: %s", p1.raw)
	}
	nb := int(p1.body["next_before"].(float64))
	p3 := e.get(jc, fmt.Sprintf("/console/api/team?limit=10&before=%d", nb))
	if len(p3.body["messages"].([]any)) != 3 || p3.body["next_before"].(float64) != 0 {
		t.Fatalf("다음 쪽 = %s", p3.raw)
	}
	sm := e.get(jc, "/console/api/team/summary?days=7")
	if sm.status != 200 {
		t.Fatalf("summary = %d %s", sm.status, sm.raw)
	}
	byPerson := map[string]map[string]any{}
	for _, p := range sm.body["people"].([]any) {
		byPerson[p.(map[string]any)["person"].(string)] = p.(map[string]any)
	}
	if byPerson["frank"]["sent"].(float64) != 5 || byPerson["grace"]["received"].(float64) != 5 ||
		byPerson["grace"]["pending"].(float64) != 5 || byPerson["grace"]["live_sessions"].(float64) != 1 {
		t.Fatalf("summary = %s", sm.raw)
	}
	if x := e.get(jc, "/console/api/team/summary?days=0"); x.status != 400 {
		t.Fatalf("days=0 = %d", x.status)
	}
	if x := e.get(jc, "/console/api/mine?box=zzz"); x.status != 400 {
		t.Fatalf("box = %d", x.status)
	}
}

func TestConsoleInfo(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	r := e.c(creq{method: "GET", path: "/console/api/info"})
	if r.status != 200 || r.hdr.Get("Cache-Control") != "no-store" || r.hdr.Get("X-Frame-Options") != "DENY" || r.hdr.Get("Content-Security-Policy") == "" {
		t.Fatalf("info = %d %v", r.status, r.hdr)
	}
	var d map[string]string
	if err := json.Unmarshal(r.raw, &d); err != nil {
		t.Fatal(err, string(r.raw))
	}
	for _, k := range []string{"server_url", "ca_sha256", "marketplace", "plugin", "version", "commit"} {
		if _, ok := d[k]; !ok {
			t.Fatalf("%s 필드 없음: %v", k, d)
		}
	}
	if !strings.HasPrefix(d["server_url"], "https://") || d["plugin"] != "baton@baton" || d["marketplace"] != "Kang-Jacob-GitLB/baton" || d["version"] == "" || d["commit"] != "unknown" {
		t.Fatalf("값 이상: %v", d)
	}
}
